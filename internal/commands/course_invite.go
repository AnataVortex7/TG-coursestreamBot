// internal/commands/course_invite.go
//
// Phase 2 — course la private channel/group link karne + ek-vaparachi (single-use) invite links.
//
//   /linkchat    course ← chat (bot admin asleli) link
//   /unlinkchat  link kadhun taka
//   /invite      admin: course + student Telegram ID + validity (hours) => single-use link (track hoto)
//   /invites     last invites + status (active / used / expired / revoked)
//   /revokeinvite <id>
//   /join        STUDENT: aaplya purchased courses che join buttons
//
// Link BOT banvto (bot tya chat madhe admin asava). Tracker (60s) link vaparla ka te tapasto, kon join zala te
// dakhvto (intended user nasel tar admin la warning). Purchase / access grant zalyavar student la join button DM hoto.
package commands

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/utils"

	"github.com/celestix/gotgproto"
	"github.com/celestix/gotgproto/dispatcher"
	"github.com/celestix/gotgproto/dispatcher/handlers"
	"github.com/celestix/gotgproto/dispatcher/handlers/filters"
	"github.com/celestix/gotgproto/ext"
	"github.com/gotd/td/tg"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.uber.org/zap"
)

func ciRandID() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return int64(binary.LittleEndian.Uint64(b[:]) >> 1)
}

func ciLinkHours() int {
	if v, err := strconv.Atoi(os.Getenv("INVITE_LINK_HOURS")); err == nil && v > 0 {
		return v
	}
	return 24
}

// ciCourseChats — course che sagle linked chats (course.ChannelID pan).
func ciCourseChats(course *db.Course) []db.CourseChat {
	seen := map[int64]bool{}
	var out []db.CourseChat
	for _, cc := range db.CourseChatList(course.ID) {
		id := normChatID(cc.ChatID)
		if !seen[id] {
			seen[id] = true
			out = append(out, db.CourseChat{CourseID: course.ID, ChatID: id, Title: cc.Title})
		}
	}
	if course.ChannelID != 0 {
		id := normChatID(course.ChannelID)
		if !seen[id] {
			out = append(out, db.CourseChat{CourseID: course.ID, ChatID: id, Title: course.Title + " (main channel)"})
		}
	}
	return out
}

// ciMakeInvite — BOT kadun single-use link banvto + DB madhe save.
func ciMakeInvite(ctx context.Context, course *db.Course, cc db.CourseChat, studentTG int64, hours int, source string, createdBy int64, memberDays int) (*db.CourseInvite, error) {
	bc, err := asResolveViaBot(ctx, cc.ChatID)
	if err != nil {
		return nil, err
	}
	if !bc.BotAdmin {
		return nil, fmt.Errorf("bot '%s' madhe admin nahi", bc.Title)
	}
	exp := time.Now().Add(time.Duration(hours) * time.Hour)
	title := "Course access"
	if studentTG > 0 {
		title = "ID " + strconv.FormatInt(studentTG, 10)
	}
	res, err := utils.ExecuteWithFloodWait(ctx, func() (tg.ExportedChatInviteClass, error) {
		return MainBotClient.API().MessagesExportChatInvite(ctx, &tg.MessagesExportChatInviteRequest{
			Peer:       bc.Peer,
			UsageLimit: 1,
			ExpireDate: int(exp.Unix()),
			Title:      title,
		})
	})
	if err != nil {
		return nil, err
	}
	ex, ok := res.(*tg.ChatInviteExported)
	if !ok || ex.Link == "" {
		return nil, fmt.Errorf("Telegram ne invite link dila nahi")
	}
	inv := &db.CourseInvite{
		CourseID: course.ID, CourseTtl: course.Title,
		ChatID: bc.ID, ChatTitle: bc.Title,
		StudentTG: studentTG, Link: ex.Link, Source: source, CreatedBy: createdBy, ExpiresAt: exp, MemberDays: memberDays,
	}
	if err := db.CourseInviteCreate(inv); err != nil {
		return nil, err
	}
	return inv, nil
}

// ─── DM helper ───────────────────────────────────────────────────────────────

func ciSendDM(ctx context.Context, tgID int64, text string, markup tg.ReplyMarkupClass) error {
	if MainBotClient == nil {
		return fmt.Errorf("bot ready nahi")
	}
	peer := MainBotClient.PeerStorage.GetInputPeerById(tgID)
	if peer.Zero() {
		return fmt.Errorf("user ne bot start kela nahi")
	}
	req := &tg.MessagesSendMessageRequest{Peer: peer, Message: text, RandomID: ciRandID()}
	if markup != nil {
		req.ReplyMarkup = markup
	}
	_, err := MainBotClient.API().MessagesSendMessage(ctx, req)
	return err
}

func ciJoinMarkup(courseHex string) tg.ReplyMarkupClass {
	return &tg.ReplyInlineMarkup{Rows: []tg.KeyboardButtonRow{{Buttons: []tg.KeyboardButtonClass{
		&tg.KeyboardButtonCallback{Text: "🔗 Join Course Group/Channel", Data: []byte("joinc:" + courseHex)},
	}}}}
}

// ─── /linkchat, /unlinkchat ──────────────────────────────────────────────────

func listBotChatItems() ([]listItem, string, error) {
	ctx, cancel := context.WithTimeout(asBaseCtx(), 2*time.Minute)
	defer cancel()
	list := botAdminChats(ctx, nil)
	if len(list) == 0 {
		return nil, "Bot jithe admin ahe ase chat nahit. Adhi /newchat kiva /addchat vapra.", nil
	}
	items := make([]listItem, 0, len(list))
	for _, c := range list {
		items = append(items, listItem{display: clipRunes(c.Title, 40), id: strconv.FormatInt(c.ID, 10)})
	}
	return items, "", nil
}

func cmdLinkChat(ctx *ext.Context, u *ext.Update) error {
	a := args(u)
	if len(a) < 2 {
		reply(ctx, u, "Use: /linkchat <course_id> <chat_id>")
		return dispatcher.EndGroups
	}
	cid, err := primitive.ObjectIDFromHex(a[0])
	if err != nil {
		reply(ctx, u, "❌ Invalid course ID.")
		return dispatcher.EndGroups
	}
	course, err := db.GetCourseByID(cid)
	if err != nil || course == nil {
		reply(ctx, u, "❌ Course sapadla nahi.")
		return dispatcher.EndGroups
	}
	v, err := strconv.ParseInt(a[1], 10, 64)
	if err != nil || v == 0 {
		reply(ctx, u, "❌ Invalid chat ID.")
		return dispatcher.EndGroups
	}
	cctx, cancel := context.WithTimeout(asBaseCtx(), 30*time.Second)
	defer cancel()
	bc, rerr := asResolveViaBot(cctx, normChatID(v))
	if rerr != nil {
		reply(ctx, u, "❌ "+rerr.Error())
		return dispatcher.EndGroups
	}
	if !bc.BotAdmin {
		reply(ctx, u, "❌ Bot ya chat madhe admin nahi — adhi bot la admin kara.")
		return dispatcher.EndGroups
	}
	db.CourseChatAdd(cid, bc.ID, bc.Title)
	db.BotChatPut(bc.ID, bc.Title)
	reply(ctx, u, fmt.Sprintf("✅ Link kela:\n📚 %s\n🔗 %s (%d)", course.Title, bc.Title, bc.ID))
	return dispatcher.EndGroups
}

func cmdUnlinkChat(ctx *ext.Context, u *ext.Update) error {
	a := args(u)
	if len(a) < 2 {
		reply(ctx, u, "Use: /unlinkchat <course_id> <chat_id>")
		return dispatcher.EndGroups
	}
	cid, err := primitive.ObjectIDFromHex(a[0])
	v, err2 := strconv.ParseInt(a[1], 10, 64)
	if err != nil || err2 != nil {
		reply(ctx, u, "❌ Invalid course/chat ID.")
		return dispatcher.EndGroups
	}
	db.CourseChatRemove(cid, normChatID(v))
	reply(ctx, u, "✅ Link kadhla.")
	return dispatcher.EndGroups
}

// ─── /invite <course_id> <student_tg_id|0> <hours> ───────────────────────────

func cmdInvite(ctx *ext.Context, u *ext.Update) error {
	a := args(u)
	if len(a) < 2 {
		reply(ctx, u, "Use: /invite <course_id> <student_telegram_id | 0> [link_hours] [member_days]\n\n0 = konihi ek jan (pan link ek-vaparachi).\nmember_days = group madhe kiti divas rahu dyaycha, nantar aaplyaaap remove (0 = without validity).")
		return dispatcher.EndGroups
	}
	cid, err := primitive.ObjectIDFromHex(a[0])
	if err != nil {
		reply(ctx, u, "❌ Invalid course ID.")
		return dispatcher.EndGroups
	}
	course, err := db.GetCourseByID(cid)
	if err != nil || course == nil {
		reply(ctx, u, "❌ Course sapadla nahi.")
		return dispatcher.EndGroups
	}
	student, err := strconv.ParseInt(a[1], 10, 64)
	if err != nil || student < 0 {
		reply(ctx, u, "❌ Student Telegram ID number asava (kiva 0).")
		return dispatcher.EndGroups
	}
	hours := ciLinkHours()
	if len(a) >= 3 {
		if h, e := strconv.Atoi(a[2]); e == nil && h > 0 && h <= 24*30 {
			hours = h
		}
	}
	memberDays := 0
	if len(a) >= 4 {
		if d, e := strconv.Atoi(a[3]); e == nil && d > 0 && d <= 3650 {
			memberDays = d
		}
	}
	adminID := u.EffectiveUser().GetID()
	reply(ctx, u, ciRunInvite(asBaseCtx(), course, student, hours, memberDays, adminID))
	return dispatcher.EndGroups
}

// ciRunInvite — single-use links banvto (sagle linked chats), student la DM, result text return.
func ciRunInvite(ctx context.Context, course *db.Course, student int64, hours, memberDays int, adminID int64) string {
	chats := ciCourseChats(course)
	if len(chats) == 0 {
		return "❌ Ya course la ekahi chat link nahi. Adhi 🔗 Link Chat → Course kara."
	}
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	var sb strings.Builder
	validity := "without validity (kayam)"
	if memberDays > 0 {
		validity = fmt.Sprintf("%d divas (nantar aaplyaaap remove)", memberDays)
	}
	sb.WriteString(fmt.Sprintf("🔗 Invite links — %s\n⏳ Link valid: %d tas | ek-vaparachi\n🗓 Membership: %s\n", course.Title, hours, validity))
	var links []string
	for _, cc := range chats {
		inv, e := ciMakeInvite(cctx, course, cc, student, hours, "admin", adminID, memberDays)
		if e != nil {
			sb.WriteString(fmt.Sprintf("\n❌ %s: %s", cc.Title, e.Error()))
			continue
		}
		links = append(links, fmt.Sprintf("%s\n%s", inv.ChatTitle, inv.Link))
		sb.WriteString(fmt.Sprintf("\n✅ %s\n%s\n🆔 %s", inv.ChatTitle, inv.Link, inv.ID.Hex()))
	}
	if student > 0 && len(links) > 0 {
		msg := fmt.Sprintf("🎓 %s\n\nTumcha course join link (ek-vaparachi, %d tas valid):\n\n%s", course.Title, hours, strings.Join(links, "\n\n"))
		if e := ciSendDM(cctx, student, msg, nil); e != nil {
			sb.WriteString("\n\nℹ️ Student la DM gela nahi (" + e.Error() + ") — link tumhi swatah pathva.")
		} else {
			sb.WriteString("\n\n📨 Student la DM pathvla.")
		}
	}
	return sb.String()
}

// ─── /invites, /revokeinvite ─────────────────────────────────────────────────

func cmdInvites(ctx *ext.Context, u *ext.Update) error {
	list := db.CourseInviteRecent(20)
	if len(list) == 0 {
		reply(ctx, u, "Ajun ekahi invite nahi.")
		return dispatcher.EndGroups
	}
	icon := map[string]string{db.InviteActive: "🟡 active", db.InviteUsed: "🟢 used", db.InviteExpired: "⚪ expired", db.InviteRevoked: "🔴 revoked"}
	var sb strings.Builder
	sb.WriteString("🔗 Last invites:\n\n")
	for _, inv := range list {
		who := "konihi"
		if inv.StudentTG > 0 {
			who = strconv.FormatInt(inv.StudentTG, 10)
		}
		line := fmt.Sprintf("%s | %s → %s\n   👤 for: %s | 🆔 %s", icon[inv.Status], clipRunes(inv.CourseTtl, 24), clipRunes(inv.ChatTitle, 24), who, inv.ID.Hex())
		if inv.Status == db.InviteUsed {
			invCopy := inv
			line += fmt.Sprintf("\n   ✅ joined: %s (%s)", ciDisplayName(&invCopy), inv.UsedAt.In(istLoc()).Format("02 Jan 15:04"))
			if exp := ciMemberExpiry(&invCopy); exp != nil {
				line += fmt.Sprintf(" | ⏳ %s", exp.In(istLoc()).Format("02 Jan 2006"))
			}
			if inv.Mismatch {
				line += " ⚠️ dusra user"
			}
		}
		sb.WriteString(line + "\n\n")
	}
	reply(ctx, u, sb.String())
	return dispatcher.EndGroups
}

func cmdRevokeInvite(ctx *ext.Context, u *ext.Update) error {
	a := args(u)
	if len(a) < 1 {
		reply(ctx, u, "Use: /revokeinvite <invite_id>  (/invites madhun)")
		return dispatcher.EndGroups
	}
	id, err := primitive.ObjectIDFromHex(a[0])
	if err != nil {
		reply(ctx, u, "❌ Invalid ID.")
		return dispatcher.EndGroups
	}
	reply(ctx, u, ciRevokeInvite(id))
	return dispatcher.EndGroups
}

// ciRevokeInvite — Telegram link revoke + status revoked. Result text.
func ciRevokeInvite(id primitive.ObjectID) string {
	inv, err := db.CourseInviteGet(id)
	if err != nil {
		return "❌ Invite sapadla nahi."
	}
	cctx, cancel := context.WithTimeout(asBaseCtx(), 30*time.Second)
	defer cancel()
	if bc, e := asResolveViaBot(cctx, inv.ChatID); e == nil {
		_, _ = MainBotClient.API().MessagesEditExportedChatInvite(cctx, &tg.MessagesEditExportedChatInviteRequest{
			Revoked: true, Peer: bc.Peer, Link: inv.Link,
		})
	}
	db.CourseInviteSet(id, bson.M{"status": db.InviteRevoked})
	return "✅ Revoke kela."
}

// ─── student: /join + button ─────────────────────────────────────────────────

func ciAccessibleCourses(tgID int64) (*db.User, []db.Course) {
	user, err := db.GetUserByTelegramID(tgID)
	if err != nil || user == nil {
		return nil, nil
	}
	courses, err := db.ListAllCourses()
	if err != nil {
		return user, nil
	}
	var out []db.Course
	for _, c := range courses {
		if ok, _ := db.HasAccess(user.ID, c.ID); ok && len(ciCourseChats(&c)) > 0 {
			out = append(out, c)
		}
	}
	return user, out
}

func cmdJoin(ctx *ext.Context, u *ext.Update) error {
	tgID := u.EffectiveUser().GetID()
	_, courses := ciAccessibleCourses(tgID)
	if len(courses) == 0 {
		reply(ctx, u, "Tumchya courses sathi join karayla group/channel nahi (kiva account link nahi).")
		return dispatcher.EndGroups
	}
	var rows []tg.KeyboardButtonRow
	for _, c := range courses {
		rows = append(rows, tg.KeyboardButtonRow{Buttons: []tg.KeyboardButtonClass{
			&tg.KeyboardButtonCallback{Text: "🔗 " + clipRunes(c.Title, 40), Data: []byte("joinc:" + c.ID.Hex())},
		}})
	}
	_, _ = ctx.Reply(u, ext.ReplyTextString("🎓 Tumche courses — join karayla button daba:"), &ext.ReplyOpts{Markup: &tg.ReplyInlineMarkup{Rows: rows}})
	return dispatcher.EndGroups
}

func handleJoinCb(ctx *ext.Context, u *ext.Update) error {
	cbq := u.CallbackQuery
	if cbq == nil {
		return dispatcher.EndGroups
	}
	tgID := u.EffectiveUser().GetID()
	answer := func(msg string) {
		_, _ = ctx.AnswerCallback(&tg.MessagesSetBotCallbackAnswerRequest{QueryID: cbq.QueryID, Message: msg, Alert: true})
	}
	cid, err := primitive.ObjectIDFromHex(strings.TrimPrefix(string(cbq.Data), "joinc:"))
	if err != nil {
		answer("❌ Invalid")
		return dispatcher.EndGroups
	}
	user, _ := db.GetUserByTelegramID(tgID)
	course, cerr := db.GetCourseByID(cid)
	if user == nil || cerr != nil || course == nil {
		answer("❌ Account kiva course sapadla nahi.")
		return dispatcher.EndGroups
	}
	if ok, _ := db.HasAccess(user.ID, cid); !ok {
		answer("❌ Ya course cha access nahi.")
		return dispatcher.EndGroups
	}
	answer("⏳ Link banvat ahe...")
	cctx, cancel := context.WithTimeout(asBaseCtx(), 60*time.Second)
	defer cancel()
	var links []string
	for _, cc := range ciCourseChats(course) {
		inv := db.CourseInviteActiveFor(cid, cc.ChatID, tgID)
		if inv == nil {
			var e error
			inv, e = ciMakeInvite(cctx, course, cc, tgID, ciLinkHours(), "user", 0, 0)
			if e != nil {
				utils.Logger.Sugar().Warnw("join link failed", "course", course.Title, "err", e)
				continue
			}
		}
		links = append(links, fmt.Sprintf("%s\n%s", inv.ChatTitle, inv.Link))
	}
	if len(links) == 0 {
		_ = ciSendDM(cctx, tgID, "❌ Link banvta ala nahi — admin shi sampark kara.", nil)
		return dispatcher.EndGroups
	}
	_ = ciSendDM(cctx, tgID, fmt.Sprintf("🎓 %s\n\nTumcha join link (ek-vaparachi, %d tas valid — fakt tumchyasathi):\n\n%s", course.Title, ciLinkHours(), strings.Join(links, "\n\n")), nil)
	return dispatcher.EndGroups
}

// access grant / purchase nantar student la join button DM.
func ciOnAccessGranted(userID, courseID primitive.ObjectID) {
	user, err := db.GetUserByID(userID)
	if err != nil || user == nil || user.TelegramID == 0 || MainBotClient == nil {
		return
	}
	course, err := db.GetCourseByID(courseID)
	if err != nil || course == nil || len(ciCourseChats(course)) == 0 {
		return
	}
	if db.CourseInviteUsedFor(courseID, user.TelegramID) {
		return // already join kela — renew var parat DM nako
	}
	cctx, cancel := context.WithTimeout(asBaseCtx(), 30*time.Second)
	defer cancel()
	_ = ciSendDM(cctx, user.TelegramID, fmt.Sprintf("🎉 %s — access milala!\n\nCourse group/channel join karayla khali button daba:", course.Title), ciJoinMarkup(courseID.Hex()))
}

// ─── tracker ─────────────────────────────────────────────────────────────────

func ciNotifyAdmins(ctx context.Context, inv *db.CourseInvite, text string) {
	targets := map[int64]bool{}
	if inv.CreatedBy > 0 {
		targets[inv.CreatedBy] = true
	} else {
		for _, id := range db.ActiveAdminIDs() {
			targets[id] = true
		}
	}
	db.SaveAdminInbox(db.AdminInboxItem{Type: db.InboxNotification, Text: text})
	for id := range targets {
		if db.IsLockedAdmin(id) {
			continue
		}
		_ = ciSendDM(ctx, id, text, nil)
	}
}

// ciDisplayName — joined user cha human-readable naav (Telegram name / @username / DB user / ID).
func ciDisplayName(inv *db.CourseInvite) string {
	if inv == nil {
		return "unknown"
	}
	name := strings.TrimSpace(inv.JoinedName)
	uname := strings.TrimPrefix(strings.TrimSpace(inv.JoinedUsername), "@")
	if name == "" && inv.JoinedTG > 0 && db.ColUsers != nil {
		if us, _ := db.GetUserByTelegramID(inv.JoinedTG); us != nil && strings.TrimSpace(us.FullName) != "" {
			name = strings.TrimSpace(us.FullName)
		}
	}
	if name != "" {
		if uname != "" {
			return fmt.Sprintf("%s (@%s · %d)", name, uname, inv.JoinedTG)
		}
		if inv.JoinedTG > 0 {
			return fmt.Sprintf("%s (%d)", name, inv.JoinedTG)
		}
		return name
	}
	if uname != "" {
		if inv.JoinedTG > 0 {
			return fmt.Sprintf("@%s (%d)", uname, inv.JoinedTG)
		}
		return "@" + uname
	}
	if inv.JoinedTG > 0 {
		return strconv.FormatInt(inv.JoinedTG, 10)
	}
	return "unknown"
}

// ciRecordJoin — real-time UpdateChannelParticipant kiva userbot fallback kadun join record karto + admin la notify.
func ciRecordJoin(ctx context.Context, inv *db.CourseInvite, joinedTG, joinedHash int64, joinedName, joinedUsername string) {
	if inv == nil || joinedTG <= 0 {
		return
	}
	alreadyRecorded := inv.Status == db.InviteUsed && inv.JoinedTG == joinedTG
	if joinedHash == 0 && MainBotClient != nil {
		if p, ok := MainBotClient.PeerStorage.GetInputPeerById(joinedTG).(*tg.InputPeerUser); ok && p != nil {
			joinedHash = p.AccessHash
		}
	}
	if alreadyRecorded && (inv.JoinedHash != 0 || joinedHash == 0) && (inv.JoinedName != "" || joinedName == "") && (inv.JoinedUsername != "" || joinedUsername == "") {
		return
	}

	now := time.Now()
	usedAt := inv.UsedAt
	if usedAt.IsZero() {
		usedAt = now
	}
	mismatch := inv.StudentTG > 0 && joinedTG != inv.StudentTG
	upd := bson.M{
		"status":    db.InviteUsed,
		"used_at":   usedAt,
		"joined_tg": joinedTG,
		"mismatch":  mismatch,
		"removed":   false,
	}
	if joinedHash != 0 {
		upd["joined_hash"] = joinedHash
		inv.JoinedHash = joinedHash
	}
	if strings.TrimSpace(joinedName) != "" {
		upd["joined_name"] = strings.TrimSpace(joinedName)
		inv.JoinedName = strings.TrimSpace(joinedName)
	}
	if strings.TrimSpace(joinedUsername) != "" {
		upd["joined_username"] = strings.TrimPrefix(strings.TrimSpace(joinedUsername), "@")
		inv.JoinedUsername = strings.TrimPrefix(strings.TrimSpace(joinedUsername), "@")
	}
	if inv.MemberDays > 0 && inv.MemberUntil.IsZero() {
		until := usedAt.AddDate(0, 0, inv.MemberDays)
		upd["member_until"] = until
		inv.MemberUntil = until
	}
	inv.Status = db.InviteUsed
	inv.UsedAt = usedAt
	inv.JoinedTG = joinedTG
	inv.Mismatch = mismatch
	inv.Removed = false

	db.CourseInviteSet(inv.ID, upd)

	if alreadyRecorded {
		return
	}
	who := ciDisplayName(inv)
	msg := fmt.Sprintf("✅ Link vaparla gela\n📚 %s → %s\n👤 Joined: %s", inv.CourseTtl, inv.ChatTitle, who)
	if exp := ciMemberExpiry(inv); exp != nil {
		msg += fmt.Sprintf("\n⏳ Validity: %s paryant", exp.In(istLoc()).Format("02 Jan 2006 15:04"))
	}
	if mismatch {
		msg += fmt.Sprintf("\n⚠️ Ha link %d sathi hota — dusrya user ne vaparla!", inv.StudentTG)
	}
	if inv.Source == "admin" || mismatch {
		ciNotifyAdmins(ctx, inv, msg)
	}
}

// ciExtractEntityUser — update entities madhun user cha accessHash, fullName ani username kadhto.
func ciExtractEntityUser(entities *tg.Entities, userID int64) (accessHash int64, fullName, username string) {
	if entities == nil || userID <= 0 {
		return 0, "", ""
	}
	if u, ok := entities.Users[userID]; ok && u != nil {
		accessHash = u.AccessHash
		fullName = strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName))
		username = strings.TrimPrefix(strings.TrimSpace(u.Username), "@")
	}
	return accessHash, fullName, username
}

// handleCourseChatMemberUpdate — Telegram kadun real-time join/leave update pakadto (channel/supergroup/group).
// Bot la MessagesGetChatInviteImporters (user-only RPC) chalat nahi, tyamule ha handler join tracking cha primary source ahe.
func handleCourseChatMemberUpdate(ctx *ext.Context, u *ext.Update) error {
	if u == nil {
		return dispatcher.ContinueGroups
	}
	var (
		chatID     int64
		userID     int64
		inviteLink string
		isJoin     bool
		isLeave    bool
	)

	if cp := u.ChannelParticipant; cp != nil {
		chatID = normChatID(cp.ChannelID)
		userID = cp.UserID
		prevP, hasPrev := cp.GetPrevParticipant()
		newP, hasNew := cp.GetNewParticipant()

		prevWasOut := !hasPrev
		if hasPrev {
			switch prevP.(type) {
			case *tg.ChannelParticipantLeft, *tg.ChannelParticipantBanned:
				prevWasOut = true
			}
		}
		newIsOut := !hasNew
		if hasNew {
			switch newP.(type) {
			case *tg.ChannelParticipantLeft, *tg.ChannelParticipantBanned:
				newIsOut = true
			}
		}
		if prevWasOut && !newIsOut {
			isJoin = true
		} else if !prevWasOut && newIsOut {
			isLeave = true
		}
		if invCls, ok := cp.GetInvite(); ok && invCls != nil {
			if ex, ok := invCls.(*tg.ChatInviteExported); ok && ex != nil {
				inviteLink = ex.Link
			}
		}
	} else if cp := u.ChatParticipant; cp != nil {
		chatID = -cp.ChatID
		userID = cp.UserID
		_, hasPrev := cp.GetPrevParticipant()
		_, hasNew := cp.GetNewParticipant()
		if !hasPrev && hasNew {
			isJoin = true
		} else if hasPrev && !hasNew {
			isLeave = true
		}
		if invCls, ok := cp.GetInvite(); ok && invCls != nil {
			if ex, ok := invCls.(*tg.ChatInviteExported); ok && ex != nil {
				inviteLink = ex.Link
			}
		}
	} else {
		return dispatcher.ContinueGroups
	}

	if userID <= 0 || chatID == 0 {
		return dispatcher.ContinueGroups
	}

	if isJoin && inviteLink != "" {
		accessHash, fullName, username := ciExtractEntityUser(u.Entities, userID)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					utils.Logger.Sugar().Errorw("course join handler panic", "panic", r, "chat", chatID, "user", userID)
				}
			}()
			cctx, cancel := context.WithTimeout(asBaseCtx(), 30*time.Second)
			defer cancel()
			inv := db.CourseInviteFindByChatAndLink(chatID, inviteLink)
			if inv == nil {
				return
			}
			ciRecordJoin(cctx, inv, userID, accessHash, fullName, username)
		}()
	} else if isLeave {
		go func() {
			defer recoverGo()
			db.CourseInviteMarkLeft(chatID, userID)
		}()
	}
	return dispatcher.ContinueGroups
}

// ciLiveUserbotClients — currently connected userbot clients chi non-blocking snapshot list.
func ciLiveUserbotClients() []*gotgproto.Client {
	seen := map[*gotgproto.Client]bool{}
	var out []*gotgproto.Client
	if GetLiveUserbotClient != nil {
		if c := GetLiveUserbotClient(); c != nil {
			seen[c] = true
			out = append(out, c)
		}
	}
	userbotClientsMu.Lock()
	for _, c := range userbotClients {
		if c != nil && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	userbotClientsMu.Unlock()
	return out
}

// ciFindImporterViaUserbot — MessagesGetChatInviteImporters user-only RPC ahe, mhanun live userbot client varun fallback.
func ciFindImporterViaUserbot(ctx context.Context, chatID int64, link string) (int64, int64, string, string) {
	for _, cl := range ciLiveUserbotClients() {
		if cl == nil || cl.PeerStorage == nil {
			continue
		}
		peer := cl.PeerStorage.GetInputPeerById(chatID)
		if peer == nil || peer.Zero() {
			continue
		}
		list, err := cl.API().MessagesGetChatInviteImporters(ctx, &tg.MessagesGetChatInviteImportersRequest{
			Peer: peer, Link: link, OffsetUser: &tg.InputUserEmpty{}, Limit: 1,
		})
		if err != nil || list == nil || len(list.Importers) == 0 {
			continue
		}
		joined := list.Importers[0].UserID
		var hash int64
		var fullName, username string
		for _, uc := range list.Users {
			if us, ok := uc.(*tg.User); ok && us.ID == joined {
				hash = us.AccessHash
				fullName = strings.TrimSpace(strings.TrimSpace(us.FirstName) + " " + strings.TrimSpace(us.LastName))
				username = strings.TrimPrefix(strings.TrimSpace(us.Username), "@")
				break
			}
		}
		if joined > 0 {
			return joined, hash, fullName, username
		}
	}
	return 0, 0, "", ""
}

func ciCheckInvites(ctx context.Context) {
	if MainBotClient == nil {
		return
	}
	for _, inv := range db.CourseInvitesNeedingSync() {
		inv := inv
		bc, err := asResolveViaBot(ctx, inv.ChatID)
		if err != nil {
			continue
		}
		// Repair path: invite adhich "used" ahe pan purvichya BOT_METHOD_INVALID bug mule joined_tg==0 rahila hota.
		if inv.Status == db.InviteUsed && inv.JoinedTG == 0 {
			if jid, jhash, jname, juname := ciFindImporterViaUserbot(ctx, inv.ChatID, inv.Link); jid > 0 {
				ciRecordJoin(ctx, &inv, jid, jhash, jname, juname)
			}
			continue
		}
		res, err := MainBotClient.API().MessagesGetExportedChatInvite(ctx, &tg.MessagesGetExportedChatInviteRequest{Peer: bc.Peer, Link: inv.Link})
		if err != nil {
			// Grace window: expire zalyavar 2 min thambunach expired mark kara (in-flight join race talnyasathi).
			if inv.Status == db.InviteActive && time.Now().After(inv.ExpiresAt.Add(2*time.Minute)) {
				db.CourseInviteSet(inv.ID, bson.M{"status": db.InviteExpired})
			}
			continue
		}
		var info *tg.ChatInviteExported
		if r, ok := res.(*tg.MessagesExportedChatInvite); ok {
			info, _ = r.Invite.(*tg.ChatInviteExported)
		}
		if info == nil {
			continue
		}
		if info.Usage > 0 {
			if jid, jhash, jname, juname := ciFindImporterViaUserbot(ctx, inv.ChatID, inv.Link); jid > 0 {
				ciRecordJoin(ctx, &inv, jid, jhash, jname, juname)
				continue
			}
			// Real-time update ajun ala nasel ani userbot tya channel madhe admin nasel tar status=used save kara
			// (joined_tg=0 thevlyamule pudhe update/userbot sync alyavar aaplyaaap repair hoil).
			if inv.Status == db.InviteActive {
				now := time.Now()
				upd := bson.M{"status": db.InviteUsed, "used_at": now}
				if inv.MemberDays > 0 && inv.MemberUntil.IsZero() {
					upd["member_until"] = now.AddDate(0, 0, inv.MemberDays)
				}
				db.CourseInviteSet(inv.ID, upd)
			}
			continue
		}
		if info.Revoked {
			db.CourseInviteSet(inv.ID, bson.M{"status": db.InviteRevoked})
		} else if time.Now().After(inv.ExpiresAt) {
			db.CourseInviteSet(inv.ID, bson.M{"status": db.InviteExpired})
		}
	}
}

// StartInviteTracker — run.go madhun goroutine mhanun.
func StartInviteTracker(ctx context.Context, _ *gotgproto.Client, log *zap.Logger) {
	select {
	case <-time.After(45 * time.Second):
	case <-ctx.Done():
		return
	}
	t := time.NewTicker(60 * time.Second)
	defer t.Stop()
	for {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Error("invite tracker panic", zap.Any("panic", r))
				}
			}()
			cctx, cancel := context.WithTimeout(ctx, 50*time.Second)
			defer cancel()
			ciCheckInvites(cctx)
		}()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func init() {
	db.OnAccessGranted = ciOnAccessGranted
	registerCmd(menuCmd{key: "linkchat", label: "🔗 Link / Unlink Chat", kind: kindView, fn: adminOnly(ccEntry(ccLinkMenu, cmdLinkChat))})
	registerCmd(menuCmd{key: "invite", label: "🎟 Create Invite Link", kind: kindView, fn: adminOnly(ccEntry(ccInviteMenu, cmdInvite))})
	registerCmd(menuCmd{key: "members", label: "👥 Members (Extend/Remove)", kind: kindView, fn: adminOnly(ccMembersMenu)})
	registerCmd(menuCmd{key: "invites", label: "📋 Invites (Revoke)", kind: kindView, fn: adminOnly(ccInvitesMenu)})
	categories = append(categories, category{"invites", "🎟 Course Chats & Invites", []string{
		"newchat", "botchats", "addchat", "chatbots", "extbots", "linkchat", "invite", "invites", "members",
	}})
}

// LoadCourseInvite — commands.Load() reflect ne auto call karto.
func (m *command) LoadCourseInvite(d dispatcher.Dispatcher) {
	d.AddHandler(handlers.NewChatMemberUpdated(nil, handleCourseChatMemberUpdate))
	d.AddHandler(handlers.NewCommand("linkchat", adminOnly(ccEntry(ccLinkMenu, cmdLinkChat))))
	d.AddHandler(handlers.NewCommand("unlinkchat", adminOnly(cmdUnlinkChat)))
	d.AddHandler(handlers.NewCommand("invite", adminOnly(ccEntry(ccInviteMenu, cmdInvite))))
	d.AddHandler(handlers.NewCommand("invites", adminOnly(ccInvitesMenu)))
	d.AddHandler(handlers.NewCommand("revokeinvite", adminOnly(cmdRevokeInvite)))
	d.AddHandler(handlers.NewCommand("members", adminOnly(ccMembersMenu)))
	d.AddHandler(handlers.NewCommand("extendmember", adminOnly(cmdExtendMember)))
	d.AddHandler(handlers.NewCommand("removemember", adminOnly(cmdRemoveMember)))
	d.AddHandler(handlers.NewCommand("join", cmdJoin))
	d.AddHandler(handlers.NewCallbackQuery(filters.CallbackQuery.Prefix("joinc:"), handleJoinCb))
}

// ═══════════════════════════════════════════════════════════════════════════
// Phase 3 — membership validity: reminder + auto remove (ban nahi — rejoin shakya)
// ═══════════════════════════════════════════════════════════════════════════

// ciMemberExpiry — ya member cha expiry. nil = without validity (kayam).
//   admin ne member_days dile => join + days (/extendmember ne vadhto)
//   nahi tar user cha course Access.ExpiresAt follow (renew zalyavar aaplyaaap vadhto)
//   source "user" (purchase) ani Access record nasel (revoke zala) => lagech expire
func ciMemberExpiry(inv *db.CourseInvite) *time.Time {
	if inv == nil {
		return nil
	}
	if inv.MemberDays > 0 {
		if !inv.MemberUntil.IsZero() {
			t := inv.MemberUntil
			return &t
		}
		if !inv.UsedAt.IsZero() {
			t := inv.UsedAt.AddDate(0, 0, inv.MemberDays)
			return &t
		}
	}
	if inv.JoinedTG <= 0 || db.ColUsers == nil {
		return nil
	}
	user, _ := db.GetUserByTelegramID(inv.JoinedTG)
	if user == nil {
		return nil
	}
	acc := db.GetAccessRecord(user.ID, inv.CourseID)
	if acc == nil {
		if inv.Source == "user" {
			now := time.Now().Add(-time.Second)
			return &now
		}
		return nil
	}
	return acc.ExpiresAt
}

// ciIsNotParticipantErr — Telegram error madhe user adhich group/channel madhun baher padla asel ka.
func ciIsNotParticipantErr(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToUpper(err.Error())
	return strings.Contains(s, "USER_NOT_PARTICIPANT") || strings.Contains(s, "PARTICIPANT_ID_INVALID")
}

// ciKick — chat madhun kadhto (ban + lagech unban => parat navin link ne join shakya).
func ciKick(ctx context.Context, inv *db.CourseInvite) error {
	if inv == nil || inv.JoinedTG <= 0 {
		return fmt.Errorf("user ID nahi")
	}
	bc, err := asResolveViaBot(ctx, inv.ChatID)
	if err != nil {
		return err
	}
	api := MainBotClient.API()
	accessHash := inv.JoinedHash
	if accessHash == 0 && MainBotClient != nil {
		if p, ok := MainBotClient.PeerStorage.GetInputPeerById(inv.JoinedTG).(*tg.InputPeerUser); ok && p != nil {
			accessHash = p.AccessHash
		}
	}
	if accessHash == 0 {
		// PeerStorage madhe nasel tar ChannelsGetParticipant try kara (hash milto kiva USER_NOT_PARTICIPANT).
		if partRes, perr := api.ChannelsGetParticipant(ctx, &tg.ChannelsGetParticipantRequest{
			Channel:     bc.Input,
			Participant: &tg.InputPeerUser{UserID: inv.JoinedTG},
		}); perr == nil && partRes != nil {
			for _, uc := range partRes.Users {
				if us, ok := uc.(*tg.User); ok && us.ID == inv.JoinedTG && us.AccessHash != 0 {
					accessHash = us.AccessHash
					db.CourseInviteSet(inv.ID, bson.M{"joined_hash": accessHash})
					break
				}
			}
		} else if ciIsNotParticipantErr(perr) {
			return nil
		}
	}
	if accessHash == 0 {
		return fmt.Errorf("user access hash nahi (ID %d)", inv.JoinedTG)
	}
	part := &tg.InputPeerUser{UserID: inv.JoinedTG, AccessHash: accessHash}
	if _, err = api.ChannelsEditBanned(ctx, &tg.ChannelsEditBannedRequest{
		Channel: bc.Input, Participant: part, BannedRights: tg.ChatBannedRights{ViewMessages: true},
	}); err != nil {
		if ciIsNotParticipantErr(err) {
			return nil
		}
		return err
	}
	_, _ = api.ChannelsEditBanned(ctx, &tg.ChannelsEditBannedRequest{
		Channel: bc.Input, Participant: part, BannedRights: tg.ChatBannedRights{},
	})
	return nil
}

func ciCheckMembers(ctx context.Context) {
	if MainBotClient == nil {
		return
	}
	now := time.Now()
	for _, inv := range db.CourseInviteMembers() {
		inv := inv
		exp := ciMemberExpiry(&inv)
		if exp == nil {
			continue
		}
		left := exp.Sub(now)
		if left > 0 {
			stage := 0
			switch {
			case left <= 24*time.Hour:
				stage = 2
			case left <= 72*time.Hour:
				stage = 1
			}
			if stage > 0 && inv.Reminded&stage == 0 {
				db.CourseInviteSet(inv.ID, bson.M{"reminded": inv.Reminded | stage})
				_ = ciSendDM(ctx, inv.JoinedTG, fmt.Sprintf("⏳ %s — tumcha access %s la sampnar ahe (%d tas shillak).\nSampalyavar group/channel madhun aaplyaaap remove hoil. Renew sathi admin shi sampark kara.",
					inv.CourseTtl, exp.In(istLoc()).Format("02 Jan 2006 15:04"), int(left.Hours())), nil)
			}
			continue
		}
		// expire zala — kick
		if err := ciKick(ctx, &inv); err != nil {
			utils.Logger.Sugar().Warnw("member kick failed", "chat", inv.ChatTitle, "user", inv.JoinedTG, "err", err)
			continue
		}
		db.CourseInviteSet(inv.ID, bson.M{"removed": true, "removed_at": time.Now()})
		_ = ciSendDM(ctx, inv.JoinedTG, fmt.Sprintf("⌛ %s — tumcha access sampla. Tumhala %s madhun remove kele.\nRenew kelyavar parat join karta yeil.", inv.CourseTtl, inv.ChatTitle), nil)
		ciNotifyAdmins(ctx, &inv, fmt.Sprintf("🧹 Validity sampli — remove kela\n📚 %s → %s\n👤 %s", inv.CourseTtl, inv.ChatTitle, ciDisplayName(&inv)))
	}
}

func StartMembershipWorker(ctx context.Context, _ *gotgproto.Client, log *zap.Logger) {
	select {
	case <-time.After(90 * time.Second):
	case <-ctx.Done():
		return
	}
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Error("membership worker panic", zap.Any("panic", r))
				}
			}()
			cctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
			defer cancel()
			ciCheckMembers(cctx)
		}()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// /members — active members + validity
func cmdMembers(ctx *ext.Context, u *ext.Update) error {
	list := db.CourseInviteMembers()
	if len(list) == 0 {
		reply(ctx, u, "Ekahi active member nahi (invite varun join zalele).")
		return dispatcher.EndGroups
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("👥 Members (%d):\n\n", len(list)))
	for i, inv := range list {
		if i >= 40 {
			sb.WriteString("...\n")
			break
		}
		inv := inv
		val := "♾️ without validity"
		if exp := ciMemberExpiry(&inv); exp != nil {
			val = "⏳ " + exp.In(istLoc()).Format("02 Jan 2006")
		}
		name := ciDisplayName(&inv)
		sb.WriteString(fmt.Sprintf("%s\n   📚 %s → %s\n   %s | 🆔 %s\n\n", name, clipRunes(inv.CourseTtl, 22), clipRunes(inv.ChatTitle, 22), val, inv.ID.Hex()))
	}
	sb.WriteString("/extendmember <id> <days>\n/removemember <id>")
	reply(ctx, u, sb.String())
	return dispatcher.EndGroups
}

// /extendmember <invite_id> <days> — admin-validity member cha MemberUntil vadhvto (nasel tar aajpasun days set).
func cmdExtendMember(ctx *ext.Context, u *ext.Update) error {
	a := args(u)
	if len(a) < 2 {
		reply(ctx, u, "Use: /extendmember <invite_id> <days>")
		return dispatcher.EndGroups
	}
	id, err := primitive.ObjectIDFromHex(a[0])
	days, e2 := strconv.Atoi(a[1])
	if err != nil || e2 != nil || days <= 0 {
		reply(ctx, u, "❌ Invalid ID / days.")
		return dispatcher.EndGroups
	}
	reply(ctx, u, ciExtendMember(id, days))
	return dispatcher.EndGroups
}

// ciExtendMember — member validity vadhvto. Result text.
func ciExtendMember(id primitive.ObjectID, days int) string {
	inv, err := db.CourseInviteGet(id)
	if err != nil || inv.Status != db.InviteUsed {
		return "❌ Member sapadla nahi."
	}
	base := inv.MemberUntil
	if base.IsZero() || base.Before(time.Now()) {
		base = time.Now()
	}
	until := base.AddDate(0, 0, days)
	db.CourseInviteSet(id, bson.M{"member_until": until, "member_days": inv.MemberDays + days, "removed": false, "reminded": 0})
	return fmt.Sprintf("✅ Validity vadhvli: %s paryant.", until.In(istLoc()).Format("02 Jan 2006"))
}

// /removemember <invite_id> — lagech kadha.
func cmdRemoveMember(ctx *ext.Context, u *ext.Update) error {
	a := args(u)
	if len(a) < 1 {
		reply(ctx, u, "Use: /removemember <invite_id>  (/members madhun)")
		return dispatcher.EndGroups
	}
	id, err := primitive.ObjectIDFromHex(a[0])
	if err != nil {
		reply(ctx, u, "❌ Invalid ID.")
		return dispatcher.EndGroups
	}
	reply(ctx, u, ciRemoveMember(id))
	return dispatcher.EndGroups
}

// ciRemoveMember — member lagech kadhto (ban nahi). Result text.
func ciRemoveMember(id primitive.ObjectID) string {
	inv, err := db.CourseInviteGet(id)
	if err != nil || inv.Status != db.InviteUsed {
		return "❌ Member sapadla nahi."
	}
	cctx, cancel := context.WithTimeout(asBaseCtx(), 30*time.Second)
	defer cancel()
	if err := ciKick(cctx, inv); err != nil {
		return "❌ Remove zale nahi: " + err.Error()
	}
	db.CourseInviteSet(id, bson.M{"removed": true, "removed_at": time.Now()})
	return "✅ Member remove kela (navin link ne parat join karta yeil)."
}
