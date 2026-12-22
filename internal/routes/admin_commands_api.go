// internal/routes/admin_commands_api.go
//
// Full Web Admin Panel endpoints mirroring every Telegram admin command under
// /api/admin/cmd/* (protected by adminAuthMiddleware: session + Origin + CSRF).
package routes

import (
	"encoding/base64"
	"io"
	"net/http"
	"strconv"
	"strings"

	"EverythingSuckz/fsb/internal/commands"
	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/wmqueue"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func registerAdminCommandsAPI(api *gin.RouterGroup) {
	cmd := api.Group("/cmd")

	// 1. Bot Settings & Toggles
	cmd.GET("/settings", cmdGetSettings)
	cmd.POST("/toggle", cmdSetToggle)
	cmd.POST("/watermark", cmdSetWatermark)
	cmd.POST("/sendchannel", cmdSetSendChannel)
	cmd.POST("/userbotlog", cmdSetUserbotLog)
	cmd.GET("/thumbnail", cmdGetThumbnail)
	cmd.POST("/thumbnail", cmdSetThumbnail)

	// 2. Replace Rules
	cmd.GET("/replace", cmdListReplace)
	cmd.POST("/replace", cmdAddReplace)
	cmd.DELETE("/replace/:idx", cmdDelReplace)
	cmd.DELETE("/replace", cmdClearReplace)

	// 3. AutoSync & Backfill
	cmd.GET("/autosync", cmdListAutoSync)
	cmd.POST("/autosync", cmdCreateAutoSync)
	cmd.POST("/autosync/:id/run", cmdRunAutoSync)
	cmd.POST("/autosync/:id/toggle", cmdToggleAutoSync)
	cmd.PUT("/autosync/:id/times", cmdUpdateAutoSyncTimes)
	cmd.POST("/autosync/:id/reset", cmdResetAutoSync)
	cmd.GET("/autosync/:id/progress", cmdProgressAutoSync)
	cmd.DELETE("/autosync/:id", cmdDeleteAutoSync)
	cmd.PUT("/autosync/:id/config", cmdUpdateAutoSyncConfig)
	cmd.PUT("/autosync/:id/replaces", cmdSetAutoSyncReplaces)
	cmd.GET("/userbots", cmdListUserbots)
	cmd.POST("/backfill/start", cmdStartBackfill)
	cmd.POST("/backfill/stop", cmdStopBackfill)

	// 4. Userbot DL & Media Tools
	cmd.POST("/userbotdl/start", cmdStartUserbotDL)
	cmd.POST("/userbotdl/stop", cmdStopUserbotDL)
	cmd.POST("/adminstream", cmdAdminStreamLink)
	cmd.POST("/addvideo", cmdAddVideos)
	cmd.POST("/setdlimit", cmdSetDailyLimit)
	cmd.POST("/copychannel", cmdCopyChannelAPI)
	cmd.GET("/dialogs", cmdDialogsAPI)
	cmd.GET("/chat-preview", cmdChatPreviewAPI)
	cmd.POST("/newchat-wizard", cmdNewChatAPI)
	cmd.GET("/adminplan", func(c *gin.Context) { c.JSON(http.StatusOK, commands.WebGetAdminPlan()) })
	cmd.PUT("/adminplan", cmdSaveAdminPlanAPI)
	cmd.POST("/addadmins", cmdAddAdminsAPI)
	cmd.POST("/enableforum", cmdEnableForumAPI)
	cmd.POST("/topicpreview", cmdTopicPreviewAPI)
	cmd.POST("/predownload", cmdPreDownloadAPI)
	cmd.GET("/chatoptions", cmdChatOptions)

	// 5. User Guard, Device & TG Controls
	cmd.GET("/guard/suspicious", cmdGuardSuspicious)
	cmd.GET("/guard/user/:id", cmdGuardUserInfo)
	cmd.POST("/guard/block", cmdGuardBlock)
	cmd.POST("/guard/unblock", cmdGuardUnblock)
	cmd.POST("/guard/kill", cmdGuardKill)
	cmd.POST("/guard/clearchat", cmdGuardClearChat)
	cmd.POST("/guard/settg", cmdGuardSetTG)
	cmd.POST("/guard/unlinktg", cmdGuardUnlinkTG)

	// 6. Course Chats, NewChat, Invites & Members
	cmd.GET("/botchats", cmdListBotChats)
	cmd.POST("/botchats", cmdAddBotChat)
	cmd.DELETE("/botchats/:chatid", cmdDelBotChat)
	cmd.POST("/newchat", cmdNewTelegramChat)
	cmd.GET("/coursechats/:courseid", cmdListCourseChats)
	cmd.POST("/coursechats/link", cmdLinkCourseChat)
	cmd.POST("/coursechats/unlink", cmdUnlinkCourseChat)
	cmd.GET("/invites", cmdListInvites)
	cmd.POST("/invites", cmdCreateInvite)
	cmd.POST("/invites/:id/revoke", cmdRevokeInvite)
	cmd.GET("/members", cmdListMembers)
	cmd.POST("/members/:id/extend", cmdExtendMember)
	cmd.POST("/members/:id/remove", cmdRemoveMember)
}

// ── 1. Bot Settings & Toggles ─────────────────────────────────────────────────

func cmdGetSettings(c *gin.Context) {
	c.JSON(http.StatusOK, commands.WebGetBotSettings())
}

func cmdSetToggle(c *gin.Context) {
	var req struct {
		Key   string `json:"key"`
		Value bool   `json:"value"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	switch req.Key {
	case "registration_open":
		if err := db.SetSettingBool(db.SettingRegistrationOpen, req.Value); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	case "offline_watermark":
		if err := db.SetSettingBool(db.SettingOfflineWatermarkEnabled, req.Value); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	case "colab_disable_ubdl":
		if err := db.SetSettingBool(db.SettingColabDisableUserbotDL, req.Value); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	case "colab_disable_nonwm":
		if err := db.SetSettingBool(db.SettingColabDisableNonWM, req.Value); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	case "colab_stop":
		if req.Value {
			wmqueue.RequestColabStop()
		} else {
			wmqueue.ClearColabStop()
		}
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Unknown toggle key"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "settings": commands.WebGetBotSettings()})
}

func cmdSetWatermark(c *gin.Context) {
	var req struct {
		Text string `json:"text"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	commands.WebSetWatermark(req.Text)
	c.JSON(http.StatusOK, gin.H{"ok": true, "watermark_text": strings.TrimSpace(req.Text)})
}

func cmdSetSendChannel(c *gin.Context) {
	var req struct {
		ChatID int64 `json:"chat_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	commands.WebSetSendChannel(req.ChatID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "send_channel_id": req.ChatID})
}

func cmdSetUserbotLog(c *gin.Context) {
	var req struct {
		ChatID int64 `json:"chat_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	commands.WebSetUserbotLogGroup(req.ChatID)
	c.JSON(http.StatusOK, gin.H{"ok": true, "userbot_log_group_id": req.ChatID})
}

func cmdGetThumbnail(c *gin.Context) {
	data, ok := commands.WebGetThumbnail()
	if !ok || len(data) == 0 {
		c.Status(http.StatusNotFound)
		return
	}
	ct := http.DetectContentType(data)
	c.Data(http.StatusOK, ct, data)
}

func cmdSetThumbnail(c *gin.Context) {
	ct := c.GetHeader("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		f, err := c.FormFile("file")
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Thumbnail image file dya"})
			return
		}
		if f.Size > 2*1024*1024 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Thumbnail 2MB peksha lahan hava"})
			return
		}
		src, err := f.Open()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		defer src.Close()
		data, err := io.ReadAll(io.LimitReader(src, 2*1024*1024))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		commands.WebSetThumbnail(data)
		c.JSON(http.StatusOK, gin.H{"ok": true, "has_thumbnail": len(data) > 0, "size": len(data)})
		return
	}

	var req struct {
		Base64 string `json:"base64"`
		Clear  bool   `json:"clear"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	if req.Clear || strings.TrimSpace(req.Base64) == "" {
		commands.WebSetThumbnail(nil)
		c.JSON(http.StatusOK, gin.H{"ok": true, "has_thumbnail": false})
		return
	}
	raw := req.Base64
	if idx := strings.Index(raw, ","); idx >= 0 {
		raw = raw[idx+1:]
	}
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid base64 image"})
		return
	}
	if len(data) > 2*1024*1024 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Thumbnail 2MB peksha lahan hava"})
		return
	}
	commands.WebSetThumbnail(data)
	c.JSON(http.StatusOK, gin.H{"ok": true, "has_thumbnail": true, "size": len(data)})
}

// ── 2. Replace Rules ──────────────────────────────────────────────────────────

func cmdListReplace(c *gin.Context) {
	rules := commands.WebListReplaceRules()
	if rules == nil {
		rules = []db.ReplaceRule{}
	}
	c.JSON(http.StatusOK, rules)
}

func cmdAddReplace(c *gin.Context) {
	var req struct {
		Old  string `json:"old"`
		New  string `json:"new"`
		Line bool   `json:"line"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	updated, total, err := commands.WebAddReplaceRule(req.Old, req.New, req.Line)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "updated": updated, "total": total})
}

func cmdDelReplace(c *gin.Context) {
	idx, err := strconv.Atoi(c.Param("idx"))
	if err != nil || idx < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid rule index"})
		return
	}
	removed, err := commands.WebDeleteReplaceRule(idx)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "removed": removed})
}

func cmdClearReplace(c *gin.Context) {
	if err := commands.WebClearReplaceRules(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// ── 3. AutoSync & Backfill ────────────────────────────────────────────────────

func cmdListAutoSync(c *gin.Context) {
	items, err := commands.WebListAutoSync()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, items)
}

func cmdCreateAutoSync(c *gin.Context) {
	var req struct {
		Name          string `json:"name"`
		SourceID      int64  `json:"source_id"`
		DestID        int64  `json:"dest_id"`
		Times          string         `json:"times"`
		SessionKey     string         `json:"session_key"`
		DestSessionKey string         `json:"dest_session_key"`
		Mode           string         `json:"mode"`
		TopicField     string         `json:"topic_field"`
		TopicMaxWords  int            `json:"topic_max_words"`
		MirrorTopics   bool           `json:"mirror_topics"`
		TopicRules     []db.TopicRule `json:"topic_rules"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	t, warn, err := commands.WebCreateAutoSync(req.Name, req.SourceID, req.DestID, req.Times, req.SessionKey, req.DestSessionKey, req.Mode, req.TopicField, req.TopicMaxWords, req.MirrorTopics, req.TopicRules)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "id": t.ID.Hex(), "task": t, "warning": warn})
}

func cmdRunAutoSync(c *gin.Context) {
	if err := commands.WebRunAutoSync(c.Param("id")); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func cmdToggleAutoSync(c *gin.Context) {
	enabled, err := commands.WebToggleAutoSync(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "enabled": enabled})
}

func cmdUpdateAutoSyncTimes(c *gin.Context) {
	var req struct {
		Times string `json:"times"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	times, err := commands.WebUpdateAutoSyncTimes(c.Param("id"), req.Times)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "times": times})
}

func cmdResetAutoSync(c *gin.Context) {
	var req struct {
		Cursor int `json:"cursor"`
	}
	_ = c.ShouldBindJSON(&req)
	if err := commands.WebResetAutoSyncCursor(c.Param("id"), req.Cursor); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "cursor": req.Cursor})
}

func cmdProgressAutoSync(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"progress": commands.WebGetAutoSyncProgress(c.Param("id"))})
}

func cmdDeleteAutoSync(c *gin.Context) {
	if err := commands.WebDeleteAutoSync(c.Param("id")); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func cmdStartBackfill(c *gin.Context) {
	var req struct {
		Scope string `json:"scope"`
		Mode  string `json:"mode"`
	}
	_ = c.ShouldBindJSON(&req)
	msg, ok := commands.WebStartBackfill(req.Scope, req.Mode)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": msg})
}

func cmdStopBackfill(c *gin.Context) {
	msg, ok := commands.WebStopBackfill()
	c.JSON(http.StatusOK, gin.H{"ok": ok, "message": msg})
}

// ── 4. Userbot DL & Media Tools ───────────────────────────────────────────────

func cmdStartUserbotDL(c *gin.Context) {
	var req struct {
		ChatID   int64 `json:"chat_id"`
		StartMsg int   `json:"start_msg"`
		EndMsg   int   `json:"end_msg"`
		TopicID  int   `json:"topic_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	if req.ChatID == 0 || req.StartMsg < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "chat_id aani start_msg (>=1) dya"})
		return
	}
	if req.EndMsg < req.StartMsg {
		req.EndMsg = req.StartMsg
	}
	go func() {
		defer recoverGo()
		_ = commands.WebStartUserbotDL(req.ChatID, req.StartMsg, req.EndMsg, req.TopicID)
	}()
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": "UserbotDL background madhe suru zale aahe!"})
}

func cmdStopUserbotDL(c *gin.Context) {
	stopped := commands.WebStopAllUserbotDL()
	c.JSON(http.StatusOK, gin.H{"ok": true, "stopped": stopped})
}

func cmdAdminStreamLink(c *gin.Context) {
	var req struct {
		MsgID     int   `json:"msg_id"`
		ChannelID int64 `json:"channel_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	url, err := commands.WebGenerateAdminStreamLink(req.MsgID, req.ChannelID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "url": url})
}

func cmdAddVideos(c *gin.Context) {
	var req struct {
		CourseID string `json:"course_id"`
		StartID  int    `json:"start_id"`
		EndID    int    `json:"end_id"`
		Caption  string `json:"caption"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	inserted, skipped, err := commands.WebAddVideosToCourse(req.CourseID, req.StartID, req.EndID, req.Caption)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "inserted": inserted, "skipped": skipped})
}

func cmdSetDailyLimit(c *gin.Context) {
	var req struct {
		CourseID string `json:"course_id"`
		Limit    int    `json:"limit"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	if err := commands.WebSetCourseDailyLimit(req.CourseID, req.Limit); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// ── 5. User Guard, Device & TG Controls ───────────────────────────────────────

func cmdGuardSuspicious(c *gin.Context) {
	list, err := db.GetSuspiciousUsers()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if list == nil {
		list = []db.UserGuard{}
	}
	c.JSON(http.StatusOK, list)
}

func cmdGuardUserInfo(c *gin.Context) {
	uid, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}
	u, err := db.GetUserByID(uid)
	if err != nil || u == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User sapadla nahi"})
		return
	}
	guard, _ := db.GetGuard(uid)
	access, _ := db.ActiveAccessForUser(uid)
	c.JSON(http.StatusOK, gin.H{
		"user":   u,
		"guard":  guard,
		"access": access,
	})
}

func cmdGuardBlock(c *gin.Context) {
	var req struct {
		UserID string `json:"user_id"`
		Days   int    `json:"days"`
		Reason string `json:"reason"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	uid, err := primitive.ObjectIDFromHex(req.UserID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user_id"})
		return
	}
	if req.Days < 0 {
		req.Days = 0
	}
	if strings.TrimSpace(req.Reason) == "" {
		req.Reason = "Blocked via Web Admin Panel"
	}
	if err := db.BlockUser(uid, req.Days, req.Reason); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func cmdGuardUnblock(c *gin.Context) {
	var req struct {
		UserID string `json:"user_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	uid, err := primitive.ObjectIDFromHex(req.UserID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user_id"})
		return
	}
	if err := db.UnblockUser(uid); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func cmdGuardKill(c *gin.Context) {
	var req struct {
		UserID string `json:"user_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	uid, err := primitive.ObjectIDFromHex(req.UserID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user_id"})
		return
	}
	_ = db.ClearUserDevice(uid)
	_ = db.DeleteAllSessionsForUser(uid)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func cmdGuardClearChat(c *gin.Context) {
	var req struct {
		UserID   string `json:"user_id"`
		CourseID string `json:"course_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	deleted, failed, err := commands.WebClearUserChat(req.UserID, req.CourseID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "deleted": deleted, "failed": failed})
}

func cmdGuardSetTG(c *gin.Context) {
	var req struct {
		UserID     string `json:"user_id"`
		TelegramID int64  `json:"telegram_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	uid, err := primitive.ObjectIDFromHex(req.UserID)
	if err != nil || req.TelegramID < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Valid user_id aani telegram_id dya"})
		return
	}
	if err := db.SetUserTelegramID(uid, req.TelegramID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func cmdGuardUnlinkTG(c *gin.Context) {
	var req struct {
		UserID string `json:"user_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	uid, err := primitive.ObjectIDFromHex(req.UserID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user_id"})
		return
	}
	if err := db.UnlinkUserTelegramID(uid); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// ── 6. Course Chats, NewChat, Invites & Members ───────────────────────────────

func cmdListBotChats(c *gin.Context) {
	list := db.BotChatList()
	if list == nil {
		list = []db.BotChat{}
	}
	c.JSON(http.StatusOK, list)
}

func cmdAddBotChat(c *gin.Context) {
	var req struct {
		ChatID int64  `json:"chat_id"`
		Title  string `json:"title"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ChatID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Valid chat_id dya"})
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strconv.FormatInt(req.ChatID, 10)
	}
	db.BotChatPut(req.ChatID, title)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func cmdDelBotChat(c *gin.Context) {
	cid, err := strconv.ParseInt(c.Param("chatid"), 10, 64)
	if err != nil || cid == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid chat_id"})
		return
	}
	db.BotChatDelete(cid)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func cmdNewTelegramChat(c *gin.Context) {
	var req struct {
		Title      string `json:"title"`
		About      string `json:"about"`
		IsGroup    bool   `json:"is_group"`
		Protect    bool   `json:"protect"`
		Hide       bool   `json:"hide"`
		AddBot     bool   `json:"add_bot"`
		SessionKey string `json:"session_key"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	msg, chatID, err := commands.WebCreateNewTelegramChat(
		req.Title, req.About, req.IsGroup, req.Protect, req.Hide, req.AddBot, req.SessionKey,
	)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "chat_id": chatID, "message": msg})
}

func cmdListCourseChats(c *gin.Context) {
	cid, err := primitive.ObjectIDFromHex(c.Param("courseid"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course_id"})
		return
	}
	list := db.CourseChatList(cid)
	if list == nil {
		list = []db.CourseChat{}
	}
	c.JSON(http.StatusOK, list)
}

func cmdLinkCourseChat(c *gin.Context) {
	var req struct {
		CourseID string `json:"course_id"`
		ChatID   int64  `json:"chat_id"`
		Title    string `json:"title"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ChatID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Valid course_id aani chat_id dya"})
		return
	}
	cid, err := primitive.ObjectIDFromHex(req.CourseID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course_id"})
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strconv.FormatInt(req.ChatID, 10)
	}
	db.CourseChatAdd(cid, req.ChatID, title)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func cmdUnlinkCourseChat(c *gin.Context) {
	var req struct {
		CourseID string `json:"course_id"`
		ChatID   int64  `json:"chat_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ChatID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Valid course_id aani chat_id dya"})
		return
	}
	cid, err := primitive.ObjectIDFromHex(req.CourseID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course_id"})
		return
	}
	db.CourseChatRemove(cid, req.ChatID)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func cmdListInvites(c *gin.Context) {
	list := db.CourseInviteRecent(60)
	if list == nil {
		list = []db.CourseInvite{}
	}
	c.JSON(http.StatusOK, list)
}

func cmdCreateInvite(c *gin.Context) {
	var req struct {
		CourseID   string `json:"course_id"`
		StudentTG  int64  `json:"student_tg"`
		Hours      int    `json:"hours"`
		MemberDays int    `json:"member_days"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	if req.Hours < 1 {
		req.Hours = 24
	}
	msg, err := commands.WebCreateCourseInvite(req.CourseID, req.StudentTG, req.Hours, req.MemberDays)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": msg})
}

func cmdRevokeInvite(c *gin.Context) {
	msg, err := commands.WebRevokeCourseInvite(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": msg})
}

func cmdListMembers(c *gin.Context) {
	list := db.CourseInviteMembers()
	if list == nil {
		list = []db.CourseInvite{}
	}
	c.JSON(http.StatusOK, list)
}

func cmdExtendMember(c *gin.Context) {
	var req struct {
		Days int `json:"days"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Days < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Valid days (>= 1) dya"})
		return
	}
	msg, err := commands.WebExtendCourseMember(c.Param("id"), req.Days)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": msg})
}

func cmdRemoveMember(c *gin.Context) {
	msg, err := commands.WebRemoveCourseMember(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": msg})
}


func cmdListUserbots(c *gin.Context) {
	c.JSON(http.StatusOK, commands.WebListUserbotSessions())
}

func cmdUpdateAutoSyncConfig(c *gin.Context) {
	var req struct {
		Name          string `json:"name"`
		SessionKey    string `json:"session_key"`
		Mode          string `json:"mode"`
		MirrorTopics  bool   `json:"mirror_topics"`
		TopicField    string `json:"topic_field"`
		TopicMaxWords int    `json:"topic_max_words"`
		TopicRules    []db.TopicRule `json:"topic_rules"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	if err := commands.WebUpdateAutoSyncConfig(c.Param("id"), req.Name, req.SessionKey, req.Mode, req.MirrorTopics, req.TopicField, req.TopicMaxWords, req.TopicRules); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func cmdSetAutoSyncReplaces(c *gin.Context) {
	var req struct {
		Rules []db.ReplaceRule `json:"rules"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	if err := commands.WebSetAutoSyncReplaces(c.Param("id"), req.Rules); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}


// ── 7. CopyChannel / PreDownload / Chat dropdown options ─────────────────────

// POST /api/admin/cmd/copychannel — /copychannel <src> <dest> <start> [end]
func cmdCopyChannelAPI(c *gin.Context) {
	var req struct {
		SourceChatID int64 `json:"source_chat_id"`
		DestChatID   int64 `json:"dest_chat_id"`
		StartMsg     int   `json:"start_msg"`
		EndMsg       int   `json:"end_msg"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	if req.SourceChatID == 0 || req.DestChatID == 0 || req.StartMsg < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Source chat, Destination chat aani Start Msg (>=1) dya"})
		return
	}
	if req.SourceChatID == req.DestChatID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Source aani Destination vegle asave"})
		return
	}
	if err := commands.WebCopyChannel(req.SourceChatID, req.DestChatID, req.StartMsg, req.EndMsg); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": "CopyChannel background madhe suru zale! Progress admin Telegram chat madhe disel. Thambvayla 'Stop All DL' vapra."})
}

// POST /api/admin/cmd/predownload — /predownload <user> <course>
func cmdPreDownloadAPI(c *gin.Context) {
	var req struct {
		UserID   string `json:"user_id"`
		CourseID string `json:"course_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	if err := commands.WebPreDownload(req.UserID, req.CourseID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "message": "Pre-download background madhe suru zale! Progress admin Telegram chat madhe disel. Thambvayla 'Stop All DL' vapra."})
}

// GET /api/admin/cmd/chatoptions — chat-ID dropdowns saathi saglya known chats
// (saved Bot Chats + AutoSync source/dest). Duplicate IDs merge hotat.
func cmdChatOptions(c *gin.Context) {
	type opt struct {
		ChatID int64  `json:"chat_id"`
		Title  string `json:"title"`
		From   string `json:"from"`
	}
	seen := map[int64]int{}
	out := []opt{}
	add := func(id int64, title, from string) {
		if id == 0 {
			return
		}
		title = strings.TrimSpace(title)
		if i, ok := seen[id]; ok {
			// better title mil'la tar replace (generic "Chat -100.." peksha)
			if strings.HasPrefix(out[i].Title, "Chat ") && title != "" && !strings.HasPrefix(title, "Chat ") {
				out[i].Title = title
			}
			return
		}
		if title == "" {
			title = strconv.FormatInt(id, 10)
		}
		seen[id] = len(out)
		out = append(out, opt{ChatID: id, Title: title, From: from})
	}
	for _, bc := range db.BotChatList() {
		add(bc.ChatID, bc.Title, "Bot Chat")
	}
	if tasks, err := commands.WebListAutoSync(); err == nil {
		for _, t := range tasks {
			add(t.SourceID, t.SourceTitle, "AutoSync source")
			add(t.DestID, t.DestTitle, "AutoSync dest")
		}
	}
	c.JSON(http.StatusOK, out)
}


// ── AutoSync wizard helpers ──────────────────────────────────────────────────

// GET /api/admin/cmd/dialogs?session=main&refresh=1 — account che channels/groups
func cmdDialogsAPI(c *gin.Context) {
	list, err := commands.WebListDialogsCtx(c.Request.Context(), c.Query("session"), c.Query("refresh") == "1")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, list)
}

// GET /api/admin/cmd/chat-preview?session=main&chat_id=-100...&limit=12&refresh=1 — zero-download metadata preview
func cmdChatPreviewAPI(c *gin.Context) {
	chatID, err := strconv.ParseInt(strings.TrimSpace(c.Query("chat_id")), 10, 64)
	if err != nil || chatID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Valid chat_id select kara"})
		return
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
	prev, err := commands.WebPreviewChat(c.Request.Context(), c.Query("session"), chatID, limit, c.Query("refresh") == "1")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, prev)
}

// POST /api/admin/cmd/newchat-wizard — navin channel/group (forum option)
func cmdNewChatAPI(c *gin.Context) {
	var req struct {
		SessionKey string `json:"session_key"`
		Title      string `json:"title"`
		Kind       string `json:"kind"` // channel | group
		About      string `json:"about"`
		Forum      bool   `json:"forum"`
		Protect    bool   `json:"protect"`
		Hide       bool   `json:"hide"`
		AddBot     bool   `json:"add_bot"`
		Plan       *db.ChatAdminPlan `json:"plan"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	d, summary, err := commands.WebCreateChat(req.SessionKey, req.Title, req.Kind, req.Forum, req.Protect, req.Hide, req.AddBot, req.About, req.Plan)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "chat": d, "summary": summary})
}

// POST /api/admin/cmd/enableforum — existing group madhe Topics ON
func cmdEnableForumAPI(c *gin.Context) {
	var req struct {
		SessionKey string `json:"session_key"`
		ChatID     int64  `json:"chat_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ChatID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "chat_id dya"})
		return
	}
	if err := commands.WebEnableForum(req.SessionKey, req.ChatID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// POST /api/admin/cmd/topicpreview — caption sathi kontha topic banel
func cmdTopicPreviewAPI(c *gin.Context) {
	var req struct {
		Caption       string         `json:"caption"`
		TopicField    string         `json:"topic_field"`
		TopicMaxWords int            `json:"topic_max_words"`
		TopicRules    []db.TopicRule `json:"topic_rules"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	title, via := commands.WebTopicPreview(req.Caption, req.TopicField, req.TopicMaxWords, req.TopicRules)
	c.JSON(http.StatusOK, gin.H{"topic": title, "via": via})
}

// PUT /api/admin/cmd/adminplan — default admin plan (har navin chat sathi) save
func cmdSaveAdminPlanAPI(c *gin.Context) {
	var plan db.ChatAdminPlan
	if err := c.ShouldBindJSON(&plan); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid JSON"})
		return
	}
	if err := commands.WebSaveAdminPlan(plan); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// POST /api/admin/cmd/addadmins — existing chat madhe plan (admins) lava
func cmdAddAdminsAPI(c *gin.Context) {
	var req struct {
		SessionKey string           `json:"session_key"`
		ChatID     int64            `json:"chat_id"`
		Plan       db.ChatAdminPlan `json:"plan"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.ChatID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "chat_id dya"})
		return
	}
	summary, err := commands.WebApplyAdminPlan(req.SessionKey, req.ChatID, req.Plan)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "summary": summary})
}
