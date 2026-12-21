// internal/commands/web_bridge.go
//
// Exported bridge functions so the Web Admin Panel (/api/admin/cmd/*) can invoke
// every Telegram admin command directly without needing Telegram.
package commands

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/token"
	"EverythingSuckz/fsb/internal/utils"
	"EverythingSuckz/fsb/internal/wmqueue"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

func primaryAdminID() int64 {
	if len(config.ValueOf.AllowedUsers) > 0 {
		return config.ValueOf.AllowedUsers[0]
	}
	return 0
}

// ── 1. Bot Settings & Toggles ─────────────────────────────────────────────────

type WebBotSettings struct {
	RegistrationOpen    bool   `json:"registration_open"`
	OfflineWatermark    bool   `json:"offline_watermark"`
	ColabOnline         bool   `json:"colab_online"`
	ColabStopRequested  bool   `json:"colab_stop_requested"`
	ColabLastPollAgo    string `json:"colab_last_poll_ago"`
	ColabDisableUBDL    bool   `json:"colab_disable_ubdl"`
	ColabDisableNonWM   bool   `json:"colab_disable_nonwm"`
	WatermarkText       string `json:"watermark_text"`
	SendChannelID       int64  `json:"send_channel_id"`
	UserbotLogGroupID   int64  `json:"userbot_log_group_id"`
	HasThumbnail        bool   `json:"has_thumbnail"`
	ActiveUserbotDLJobs int    `json:"active_userbotdl_jobs"`
	BackfillRunning     bool   `json:"backfill_running"`
}

func WebGetBotSettings() WebBotSettings {
	adminID := primaryAdminID()
	wm, _ := getWatermarkTextForUser(adminID)
	sendCh, _ := getSendChannelIDForUser(adminID)
	if sendCh == 0 {
		sendCh = db.GetSettingInt64("send_channel_id", 0)
	}
	ubLog := db.GetSettingInt64("userbot_log_group_id", 0)
	if ubLog > 0 {
		ubLog = -(ubLog + 1000000000000)
	}

	activeJobs := 0
	activeProcessStore.Range(func(_, _ any) bool {
		activeJobs++
		return true
	})

	bfMu.Lock()
	bfRun := bfCancel != nil
	bfMu.Unlock()

	return WebBotSettings{
		RegistrationOpen:    db.GetSettingBool(db.SettingRegistrationOpen, true),
		OfflineWatermark:    db.GetSettingBool(db.SettingOfflineWatermarkEnabled, true),
		ColabOnline:         wmqueue.IsColabOnline(),
		ColabStopRequested:  wmqueue.IsColabStopRequested(),
		ColabLastPollAgo:    wmqueue.LastPollAgo(),
		ColabDisableUBDL:    db.GetSettingBool(db.SettingColabDisableUserbotDL, false),
		ColabDisableNonWM:   db.GetSettingBool(db.SettingColabDisableNonWM, false),
		WatermarkText:       wm,
		SendChannelID:       sendCh,
		UserbotLogGroupID:   ubLog,
		HasThumbnail:        hasThumbnailStored(),
		ActiveUserbotDLJobs: activeJobs,
		BackfillRunning:     bfRun,
	}
}

func WebSetWatermark(text string) {
	text = strings.TrimSpace(text)
	adminID := primaryAdminID()
	if text == "" {
		clearWatermarkForUser(adminID, true)
		watermarkStore.Delete("text")
		return
	}
	watermarkStore.Store("text", text)
	if adminID != 0 {
		setWatermarkTextForUser(adminID, text)
	}
}

func WebSetSendChannel(chatID int64) {
	adminID := primaryAdminID()
	if chatID == 0 {
		sendChannelStore.Delete("id")
		_ = db.SetSettingInt64("send_channel_id", 0)
		if adminID != 0 {
			clearSendChannelForUser(adminID)
		}
		return
	}
	sendChannelStore.Store("id", chatID)
	_ = db.SetSettingInt64("send_channel_id", chatID)
	if adminID != 0 {
		setSendChannelIDForUser(adminID, chatID)
	}
}

func WebSetUserbotLogGroup(chatID int64) {
	if chatID == 0 {
		_ = db.SetSettingInt64("userbot_log_group_id", 0)
		return
	}
	raw := chatID
	if raw < -1000000000000 {
		raw = -(raw + 1000000000000)
	} else if raw < 0 {
		raw = -raw
	}
	_ = db.SetSettingInt64("userbot_log_group_id", raw)
}

func WebSetThumbnail(data []byte) {
	if len(data) == 0 {
		thumbnailStore.Delete("thumb")
		return
	}
	thumbnailStore.Store("thumb", data)
}

func WebGetThumbnail() ([]byte, bool) {
	return getStoredThumbnailBytes()
}

// ── 2. Replace Rules ──────────────────────────────────────────────────────────

func WebListReplaceRules() []db.ReplaceRule {
	return loadRulesFor(primaryAdminID())
}

func WebAddReplaceRule(oldStr, newStr string, lineMode bool) (bool, int, error) {
	oldStr = strings.TrimSpace(oldStr)
	if oldStr == "" {
		return false, 0, errors.New("old text empty asu shakat nahi")
	}
	return addReplaceRuleFor(primaryAdminID(), db.ReplaceRule{
		Old:  oldStr,
		New:  newStr,
		Line: lineMode,
	})
}

func WebDeleteReplaceRule(idx int) (db.ReplaceRule, error) {
	return deleteReplaceRuleAt(primaryAdminID(), idx)
}

func WebClearReplaceRules() error {
	return saveRulesFor(primaryAdminID(), []db.ReplaceRule{})
}

// ── 3. AutoSync & Replace Backfill ────────────────────────────────────────────

type WebAutoSyncItem struct {
	ID            string           `json:"id"`
	Name          string           `json:"name"`
	SourceID      int64            `json:"source_id"`
	SourceTitle   string           `json:"source_title"`
	DestID        int64            `json:"dest_id"`
	DestTitle     string           `json:"dest_title"`
	SessionKey     string           `json:"session_key"`
	DestSessionKey string           `json:"dest_session_key,omitempty"`
	Mode          string           `json:"mode"`
	MirrorTopics  bool             `json:"mirror_topics"`
	TopicField    string           `json:"topic_field"`
	TopicMaxWords int              `json:"topic_max_words"`
	TopicRules    []db.TopicRule   `json:"topic_rules"`
	ScheduleTimes []string         `json:"schedule_times"`
	Replaces      []db.ReplaceRule `json:"replaces"`
	Enabled       bool             `json:"enabled"`
	LastMsgID     int              `json:"last_msg_id"`
	LastRunAt     string           `json:"last_run_at"`
	TotalCopied   int64            `json:"total_copied"`
	LastError     string           `json:"last_error"`
	Resume        bool             `json:"resume"`
	Running       bool                 `json:"running"`
	Progress      string               `json:"progress"`
	ProgressInfo  *WebAutoSyncProgress `json:"progress_info,omitempty"`
}

type WebUserbotInfo struct {
	Key       string `json:"key"`
	Phone     string `json:"phone"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
	UserID    int64  `json:"user_id"`
}

func WebListUserbotSessions() []WebUserbotInfo {
	docs, err := liveUserbotSessions()
	if err != nil {
		return []WebUserbotInfo{}
	}
	out := make([]WebUserbotInfo, 0, len(docs))
	for _, d := range docs {
		if d.Session == "" {
			continue
		}
		out = append(out, WebUserbotInfo{
			Key:       d.Key,
			Phone:     d.Phone,
			FirstName: d.FirstName,
			Username:  d.Username,
			UserID:    d.UserID,
		})
	}
	return out
}

func WebListAutoSync() ([]WebAutoSyncItem, error) {
	tasks, err := db.ListAutoSyncTasks()
	if err != nil {
		return nil, err
	}
	out := make([]WebAutoSyncItem, 0, len(tasks))
	for _, t := range tasks {
		hex := t.ID.Hex()
		_, running := asRunning.Load(hex)
		prog := ""
		var progInfo *WebAutoSyncProgress
		if running {
			prog = asRenderProgress(hex, false)
			progInfo = asBuildProgressInfo(hex)
		}
		lastRun := ""
		if !t.LastRunAt.IsZero() {
			lastRun = t.LastRunAt.Format("02 Jan 15:04")
		}
		reps := t.Replaces
		if reps == nil {
			reps = []db.ReplaceRule{}
		}
		out = append(out, WebAutoSyncItem{
			ID:            hex,
			Name:          t.Name,
			SourceID:      t.SourceChat,
			SourceTitle:   t.SourceTitle,
			DestID:        t.DestChat,
			DestTitle:     t.DestTitle,
			SessionKey:     t.SessionKey,
			DestSessionKey: t.DestSessionKey,
			Mode:          t.Mode,
			MirrorTopics:  t.MirrorTopics,
			TopicField:    t.TopicField,
			TopicMaxWords: t.TopicMaxWords,
			TopicRules:    t.TopicRules,
			ScheduleTimes: t.Times,
			Replaces:      reps,
			Enabled:       t.Enabled,
			LastMsgID:     t.LastMsgID,
			LastRunAt:     lastRun,
			TotalCopied:   t.TotalCopied,
			LastError:     t.LastStatus,
			Resume:        t.Resume,
			Running:       running,
			Progress:      prog,
			ProgressInfo:  progInfo,
		})
	}
	return out, nil
}

func WebGetAutoSyncProgress(taskIDHex string) string {
	return asRenderProgress(taskIDHex, false)
}

func WebCreateAutoSync(name string, srcID, destID int64, timesCSV, sessionKey, destSessionKey, mode, topicField string, topicMaxWords int, mirror bool, rules []db.TopicRule) (*db.AutoSyncTask, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = fmt.Sprintf("Sync %d", srcID)
	}
	if srcID == 0 || destID == 0 {
		return nil, "", errors.New("source_id aani dest_id donhi have")
	}
	if srcID > 0 {
		srcID = -1000000000000 - srcID
	}
	if destID > 0 {
		destID = -1000000000000 - destID
	}
	times := parseScheduleTimesCSV(timesCSV)
	if len(times) == 0 {
		times = []string{"09:00", "21:00"}
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		sessionKey = "main"
	}
	destSessionKey = strings.TrimSpace(destSessionKey)
	t := &db.AutoSyncTask{
		Name:           name,
		SourceChat:     srcID,
		SourceTitle:    fmt.Sprintf("Chat %d", srcID),
		DestChat:       destID,
		DestTitle:      fmt.Sprintf("Chat %d", destID),
		SessionKey:     sessionKey,
		DestSessionKey: destSessionKey,
		Times:          times,
		Enabled:        true,
		OwnerID:        primaryAdminID(),
		Mode:           asNormCopyMode(mode),
		MirrorTopics:   mirror,
		TopicField:     strings.TrimSpace(topicField),
		TopicMaxWords:  topicMaxWords,
		TopicRules:     cleanTopicRules(rules),
		CreatedAt:      time.Now(),
	}
	// Best-effort: Source title (source userbot) + Destination title/admin/forum (Main Bot + dest userbot fallback).
	warn := ""
	func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if cl, err := asWebClientForKey(ctx, t.SessionKey); err == nil && cl != nil {
			if sc, e := asResolveChat(ctx, cl, srcID); e == nil && sc != nil {
				t.SourceTitle = sc.Title
			}
		}
		wantsTopics := t.TopicField != "" || len(t.TopicRules) > 0 || t.MirrorTopics
		// Destination actual posting Main Bot kadun hote, mhanun pahile Main Bot var check kara.
		if botC, berr := asDstClient(); berr == nil && botC != nil {
			if dc, e := asResolveChat(ctx, botC, destID); e == nil && dc != nil {
				t.DestTitle = dc.Title
				if dc.BotAdmin || dc.CanPost {
					db.BotChatPut(dc.ID, dc.Title)
					if wantsTopics && !dc.Forum {
						warn = "⚠️ Destination FORUM (Topics ON) nahi — topic settings kam karnar nahit. 'Enable Topics' button vapra kiva navin forum group banva."
					}
					return
				}
				warn = "⚠️ Main bot la ya destination madhe post/admin permission nahi — '👮 Apply to selected Destination' click karun Main Bot la admin add kara."
				return
			}
		}
		// Fallback: dest userbot (kiva source userbot) varun title check kara, pan Main Bot admin naslyacha warning dya.
		checkKey := destSessionKey
		if checkKey == "" || checkKey == "bot" {
			checkKey = t.SessionKey
		}
		if dcl, err := asWebClientForKey(ctx, checkKey); err == nil && dcl != nil {
			if dc, e := asResolveChat(ctx, dcl, destID); e == nil && dc != nil {
				t.DestTitle = dc.Title
			}
		}
		warn = "⚠️ Main bot ya destination madhe admin nahi (kiva bot la chat sapadla nahi) — AutoSync run honyaadhi '👮 Apply to selected Destination' click karun Main Bot la admin add kara."
	}()
	if err := db.CreateAutoSyncTask(t); err != nil {
		return nil, "", err
	}
	return t, warn, nil
}

// cleanTopicRules — rikame/duplicate rules kadhto.
func cleanTopicRules(in []db.TopicRule) []db.TopicRule {
	out := []db.TopicRule{}
	for _, r := range in {
		m := strings.TrimSpace(r.Match)
		if m == "" {
			continue
		}
		out = append(out, db.TopicRule{Match: m, Topic: strings.TrimSpace(r.Topic)})
	}
	return out
}

func parseScheduleTimesCSV(raw string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == ';'
	}) {
		p := strings.TrimSpace(part)
		if len(p) == 5 && p[2] == ':' {
			h, e1 := strconv.Atoi(p[:2])
			m, e2 := strconv.Atoi(p[3:])
			if e1 == nil && e2 == nil && h >= 0 && h <= 23 && m >= 0 && m <= 59 {
				out = append(out, p)
			}
		}
	}
	return out
}

func WebRunAutoSync(taskIDHex string) error {
	oid, err := primitive.ObjectIDFromHex(taskIDHex)
	if err != nil {
		return errors.New("invalid task id")
	}
	t, err := db.GetAutoSyncTask(oid)
	if err != nil || t == nil {
		return errors.New("task sapadla nahi")
	}
	if _, running := asRunning.Load(taskIDHex); running {
		return errors.New("ha task adhich chalu aahe")
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				utils.Logger.Sugar().Errorw("web autosync run panic", "panic", r)
				asRunning.Delete(taskIDHex)
			}
		}()
		runAutoSyncTask(asBaseCtx(), taskIDHex, true)
	}()
	return nil
}

func WebToggleAutoSync(taskIDHex string) (bool, error) {
	oid, err := primitive.ObjectIDFromHex(taskIDHex)
	if err != nil {
		return false, errors.New("invalid task id")
	}
	t, err := db.GetAutoSyncTask(oid)
	if err != nil || t == nil {
		return false, errors.New("task sapadla nahi")
	}
	nv := !t.Enabled
	return nv, db.SetAutoSyncFields(oid, bson.M{"enabled": nv})
}

func WebUpdateAutoSyncTimes(taskIDHex, timesCSV string) ([]string, error) {
	oid, err := primitive.ObjectIDFromHex(taskIDHex)
	if err != nil {
		return nil, errors.New("invalid task id")
	}
	times := parseScheduleTimesCSV(timesCSV)
	if len(times) == 0 {
		return nil, errors.New("valid HH:MM times dya (e.g. 09:00, 21:00)")
	}
	return times, db.SetAutoSyncFields(oid, bson.M{"times": times})
}

func WebResetAutoSyncCursor(taskIDHex string, cursor int) error {
	oid, err := primitive.ObjectIDFromHex(taskIDHex)
	if err != nil {
		return errors.New("invalid task id")
	}
	if cursor < 0 {
		cursor = 0
	}
	_ = db.AutoSyncMapDeleteFrom(oid, cursor)
	return db.SetAutoSyncFields(oid, bson.M{"last_msg_id": cursor, "resume": false})
}

func WebDeleteAutoSync(taskIDHex string) error {
	oid, err := primitive.ObjectIDFromHex(taskIDHex)
	if err != nil {
		return errors.New("invalid task id")
	}
	return db.DeleteAutoSyncTask(oid)
}

func WebUpdateAutoSyncConfig(taskIDHex, name, sessionKey, mode string, mirrorTopics bool, topicField string, topicMaxWords int, rules []db.TopicRule) error {
	oid, err := primitive.ObjectIDFromHex(taskIDHex)
	if err != nil {
		return errors.New("invalid task id")
	}
	if topicMaxWords < 0 {
		topicMaxWords = 0
	}
	fields := bson.M{"mirror_topics": mirrorTopics, "topic_field": strings.TrimSpace(topicField), "topic_max_words": topicMaxWords, "topic_rules": cleanTopicRules(rules)}
	if strings.TrimSpace(name) != "" {
		fields["name"] = strings.TrimSpace(name)
	}
	if strings.TrimSpace(sessionKey) != "" {
		fields["session_key"] = strings.TrimSpace(sessionKey)
	}
	if mode == "auto" || mode == "bot_fast" || mode == "fast" || mode == "full" {
		fields["mode"] = asNormCopyMode(mode)
	}
	return db.SetAutoSyncFields(oid, fields)
}

func WebSetAutoSyncReplaces(taskIDHex string, rules []db.ReplaceRule) error {
	oid, err := primitive.ObjectIDFromHex(taskIDHex)
	if err != nil {
		return errors.New("invalid task id")
	}
	if rules == nil {
		rules = []db.ReplaceRule{}
	}
	return db.SetAutoSyncFields(oid, bson.M{"replaces": rules})
}

func WebStartBackfill(scope, mode string) (string, bool) {
	if scope == "" {
		scope = "all"
	}
	if mode != "reupload" {
		mode = "fast"
	}
	return bfStart(primaryAdminID(), 0, scope, mode)
}

func WebStopBackfill() (string, bool) {
	bfMu.Lock()
	c := bfCancel
	bfMu.Unlock()
	if c == nil {
		return "Kontahi backfill chalu nahi.", false
	}
	c()
	return "Backfill thambvat aahe…", true
}

// ── 4. Userbot DL / AdminStream / AddVideo / SetDLimit ────────────────────────

func WebStartUserbotDL(chatIDInput int64, startMsg, endMsg, topicID int) error {
	if chatIDInput == 0 {
		return errors.New("chat_id hava")
	}
	if startMsg < 1 {
		return errors.New("start_msg >= 1 hava")
	}
	if endMsg < startMsg {
		endMsg = startMsg
	}
	raw := channelRawID(chatIDInput)
	fullChatID := chatIDInput
	if fullChatID > 0 {
		fullChatID = -1000000000000 - fullChatID
	}
	adminID := primaryAdminID()
	return runUserbotDL(&userbotDLParams{
		SenderID:    adminID,
		AdminChatID: adminID,
		FirstName:   "Admin",
		ChatIDRaw:   raw,
		ChatID:      fullChatID,
		TopicID:     topicID,
		StartMsg:    startMsg,
		EndMsg:      endMsg,
	}, nil)
}

func WebStopAllUserbotDL() int {
	stopped := 0
	activeProcessStore.Range(func(key, value any) bool {
		if pInfo, ok := value.(processInfo); ok && pInfo.cancel != nil {
			pInfo.cancel()
			stopped++
			activeProcessStore.Delete(key)
		}
		return true
	})
	return stopped
}

func WebGenerateAdminStreamLink(msgID int, channelID int64) (string, error) {
	if msgID < 1 {
		return "", errors.New("valid msg_id (>= 1) dya")
	}
	var (
		tok string
		err error
	)
	if channelID != 0 {
		tok, err = token.NewPublicTokenForChannel(msgID, channelID)
	} else {
		tok, err = token.NewPublicToken(msgID)
	}
	if err != nil {
		return "", err
	}
	host := strings.TrimRight(config.ValueOf.Host, "/")
	return fmt.Sprintf("%s/stream/%s", host, tok), nil
}

func WebAddVideosToCourse(courseIDHex string, startID, endID int, baseCaption string) (int, int, error) {
	courseID, err := primitive.ObjectIDFromHex(courseIDHex)
	if err != nil {
		return 0, 0, errors.New("invalid course_id")
	}
	if startID < 1 || endID < startID {
		return 0, 0, errors.New("valid range dya (start >= 1, end >= start)")
	}
	baseCaption = strings.TrimSpace(baseCaption)
	if baseCaption == "" {
		return 0, 0, errors.New("caption empty asu shakat nahi")
	}
	course, err := db.GetCourseByID(courseID)
	if err != nil || course == nil {
		return 0, 0, errors.New("course sapadla nahi")
	}
	if course.ChannelID == 0 {
		return 0, 0, errors.New("ya course la channel set nahi")
	}

	inserted, skipped := 0, 0
	for id := startID; id <= endID; id++ {
		if existing, _ := db.GetCachedFile(id, course.ChannelID); existing != nil {
			skipped++
			continue
		}
		capText := fmt.Sprintf("%s %d", baseCaption, id)
		cached := &db.CachedFile{
			MessageID: id,
			ChannelID: course.ChannelID,
			CourseID:  courseID,
			Title:     capText,
			Caption:   capText,
			FileName:  fmt.Sprintf("video_%d.mp4", id),
			MimeType:  "video/mp4",
			FileSize:  0,
			SortOrder: id,
			CreatedAt: time.Now(),
		}
		if err := db.UpsertCachedFile(cached); err != nil {
			if mongo.IsDuplicateKeyError(err) {
				skipped++
				continue
			}
			return inserted, skipped, err
		}
		inserted++
	}
	return inserted, skipped, nil
}

func WebSetCourseDailyLimit(courseIDHex string, limit int) error {
	courseID, err := primitive.ObjectIDFromHex(courseIDHex)
	if err != nil {
		return errors.New("invalid course_id")
	}
	if limit < 0 {
		return errors.New("limit >= 0 hava")
	}
	return db.UpdateCourse(courseID, bson.M{"download_limit": limit})
}

// ── 5. User Guard / Device / TG / ClearChat ───────────────────────────────────

func WebClearUserChat(userIDHex, courseIDHex string) (int, int, error) {
	if MainBotClient == nil || MainBotClient.Self == nil {
		return 0, 0, errors.New("bot client chalu nahi")
	}
	uid, err := primitive.ObjectIDFromHex(userIDHex)
	if err != nil {
		return 0, 0, errors.New("invalid user_id")
	}
	user, err := db.GetUserByID(uid)
	if err != nil || user == nil {
		return 0, 0, errors.New("user sapadla nahi")
	}
	cid := primitive.NilObjectID
	if strings.TrimSpace(courseIDHex) != "" {
		cid, err = primitive.ObjectIDFromHex(courseIDHex)
		if err != nil {
			return 0, 0, errors.New("invalid course_id")
		}
	}
	d, f, cErr := ClearTrackedMsgs(MainBotClient, uid, cid, utils.Logger)
	if cid.IsZero() && user.TelegramID != 0 {
		d += ClearScheduledChatMsgs(MainBotClient, user.TelegramID)
	}
	return d, f, cErr
}

// ── 6. Course Chats, NewChat, Invites & Members ───────────────────────────────

func WebCreateNewTelegramChat(title, about string, isGroup, protect, hide, addBot bool, sessionKey string) (string, int64, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", 0, errors.New("title hava")
	}
	if strings.TrimSpace(sessionKey) == "" {
		sessionKey = "main"
	}
	w := &ncWizard{
		sessionKey: strings.TrimSpace(sessionKey),
		isGroup:    isGroup,
		title:      title,
		about:      strings.TrimSpace(about),
		protect:    protect,
		hide:       hide,
		addBot:     addBot,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	msg, chat, err := ncCreate(ctx, w)
	if err != nil {
		return "", 0, err
	}
	var cid int64
	if chat != nil {
		cid = chat.ID
	}
	return msg, cid, nil
}

func WebCreateCourseInvite(courseIDHex string, studentTG int64, hours, memberDays int) (string, error) {
	cid, err := primitive.ObjectIDFromHex(courseIDHex)
	if err != nil {
		return "", errors.New("invalid course_id")
	}
	course, err := db.GetCourseByID(cid)
	if err != nil || course == nil {
		return "", errors.New("course sapadla nahi")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out := ciRunInvite(ctx, course, studentTG, hours, memberDays, primaryAdminID())
	return out, nil
}

func WebRevokeCourseInvite(inviteIDHex string) (string, error) {
	id, err := primitive.ObjectIDFromHex(inviteIDHex)
	if err != nil {
		return "", errors.New("invalid invite_id")
	}
	return ciRevokeInvite(id), nil
}

func WebExtendCourseMember(inviteIDHex string, days int) (string, error) {
	id, err := primitive.ObjectIDFromHex(inviteIDHex)
	if err != nil {
		return "", errors.New("invalid member/invite id")
	}
	if days < 1 {
		return "", errors.New("days >= 1 have")
	}
	return ciExtendMember(id, days), nil
}

func WebRemoveCourseMember(inviteIDHex string) (string, error) {
	id, err := primitive.ObjectIDFromHex(inviteIDHex)
	if err != nil {
		return "", errors.New("invalid member/invite id")
	}
	return ciRemoveMember(id), nil
}
