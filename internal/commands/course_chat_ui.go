// internal/commands/course_chat_ui.go
//
// Phase 6 — "🎟 Course Chats & Invites" sagle features BUTTONS ne (ID copy/type karayachi garaj nahi).
//
//	🤝 Bot Admin Chats  -> chat button -> [🔗 Link → Course] [🤖 Bots] [🗑 List madhun kadha]
//	🔗 Link Chat→Course -> course button -> linked chats (❌ Unlink) + ➕ Link
//	🎟 Create Invite    -> course -> student (Konihi / list / ID type) -> link hours -> member days -> link
//	📋 Invites          -> prati active invite var 🔴 Revoke
//	👥 Members          -> prati member var ➕ Extend / 🗑 Remove
//
// Callback prefix: "cc:". Typed commands (/linkchat, /invite ... with args) pan adhisarkhe chalatat.
package commands

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/utils"

	"github.com/celestix/gotgproto/dispatcher"
	"github.com/celestix/gotgproto/dispatcher/handlers"
	"github.com/celestix/gotgproto/dispatcher/handlers/filters"
	"github.com/celestix/gotgproto/ext"
	"github.com/gotd/td/tg"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const ccBack = "menu:cat:invites"

func ccMarkup(rows ...tg.KeyboardButtonRow) tg.ReplyMarkupClass {
	return &tg.ReplyInlineMarkup{Rows: rows}
}

func ccHexID(s string) (primitive.ObjectID, bool) {
	id, err := primitive.ObjectIDFromHex(s)
	return id, err == nil
}

// ccEntry — callback / args nasel tar button menu; args asel tar jun typed command.
func ccEntry(menu, typed func(*ext.Context, *ext.Update) error) func(*ext.Context, *ext.Update) error {
	return func(ctx *ext.Context, u *ext.Update) error {
		if u.CallbackQuery != nil || u.EffectiveMessage == nil || len(args(u)) == 0 {
			return menu(ctx, u)
		}
		return typed(ctx, u)
	}
}

// ─── student ID await (✍️ type kara) ─────────────────────────────────────────

var (
	ccMu    sync.Mutex
	ccAwait = map[int64]ccAw{}
)

type ccAw struct {
	mode   string // "student" | "days"
	course string
	tgID   int64
	hours  int
	until  time.Time
}

func ccSetAwait(admin int64, course string) {
	ccMu.Lock()
	ccAwait[admin] = ccAw{mode: "student", course: course, until: time.Now().Add(3 * time.Minute)}
	ccMu.Unlock()
}

func ccSetDaysAwait(admin int64, course string, tgID int64, hours int) {
	ccMu.Lock()
	ccAwait[admin] = ccAw{mode: "days", course: course, tgID: tgID, hours: hours, until: time.Now().Add(3 * time.Minute)}
	ccMu.Unlock()
}

func ccGetAwait(admin int64) (ccAw, bool) {
	ccMu.Lock()
	defer ccMu.Unlock()
	a, ok := ccAwait[admin]
	if ok && time.Now().After(a.until) {
		delete(ccAwait, admin)
		return ccAw{}, false
	}
	return a, ok
}

func ccClearAwait(admin int64) {
	ccMu.Lock()
	delete(ccAwait, admin)
	ccMu.Unlock()
}

func handleCCText(ctx *ext.Context, u *ext.Update) error {
	msg := u.EffectiveMessage
	if msg == nil || u.EffectiveUser() == nil || u.CallbackQuery != nil {
		return dispatcher.ContinueGroups
	}
	id := u.EffectiveUser().GetID()
	if !isAdminUser(id) {
		return dispatcher.ContinueGroups
	}
	aw, ok := ccGetAwait(id)
	if !ok {
		return dispatcher.ContinueGroups
	}
	text := strings.TrimSpace(msg.Text)
	if strings.HasPrefix(text, "/") {
		ccClearAwait(id)
		return dispatcher.ContinueGroups
	}
	if aw.mode == "days" {
		days, err := strconv.Atoi(text)
		if err != nil || days < 0 || days > 3650 {
			reply(ctx, u, "❌ Valid divas taka (0 = without validity, kiva 1–3650), kiva /cancel:")
			return dispatcher.EndGroups
		}
		ccClearAwait(id)
		cid, ok := ccHexID(aw.course)
		if !ok {
			reply(ctx, u, "❌ Invalid course.")
			return dispatcher.EndGroups
		}
		course, _ := db.GetCourseByID(cid)
		if course == nil {
			reply(ctx, u, "❌ Course sapadla nahi.")
			return dispatcher.EndGroups
		}
		cctx, cancel := context.WithTimeout(asBaseCtx(), 90*time.Second)
		defer cancel()
		res := ccRunInviteSafe(cctx, course, aw.tgID, aw.hours, days, id)
		cbShow(ctx, u, res, ccMarkup(cbRow(cbBtn("📋 Invites", "cc:il")), cbRow(cbBtn("🎟 Ajun ek", "cc:iv")), cbBackRow(ccBack)))
		return dispatcher.EndGroups
	}
	tgID, err := strconv.ParseInt(text, 10, 64)
	if err != nil || tgID < 0 {
		reply(ctx, u, "❌ Student Telegram ID (number) pathva, kiva /cancel:")
		return dispatcher.EndGroups
	}
	ccClearAwait(id)
	t, m := ccHoursPage(aw.course, tgID)
	cbShow(ctx, u, t, m)
	return dispatcher.EndGroups
}

// ─── 🤝 Bot Admin Chats ──────────────────────────────────────────────────────

func ccRenderBotChats(ctx context.Context) (string, tg.ReplyMarkupClass) {
	list := botAdminChats(ctx, nil)
	var rows []tg.KeyboardButtonRow
	for i, c := range list {
		if i >= 40 {
			break
		}
		rows = append(rows, cbRow(cbBtn(cbChatTag(c)+" "+clipRunes(c.Title, 38), "cc:bp:"+strconv.FormatInt(c.ID, 10))))
	}
	rows = append(rows,
		cbRow(cbBtn("🆕 New Channel/Group", "cmd:newchat"), cbBtn("➕ Add Bot Chat", "cmd:addchat")),
		cbRow(cbBtn("🔄 Refresh", "cc:bc")),
		cbBackRow(ccBack))
	text := fmt.Sprintf("🤝 Bot admin/owner ahe te chats (%d)\n\nChat var click kara:", len(list))
	if len(list) == 0 {
		text = "Ekahi chat sapadla nahi.\n\n🆕 New Channel/Group kiva ➕ Add Bot Chat vapra."
	}
	return text, ccMarkup(rows...)
}

func ccLinkedCourses(chatID int64) []string {
	var out []string
	courses, _ := db.ListAllCourses()
	for i := range courses {
		for _, cc := range ciCourseChats(&courses[i]) {
			if cc.ChatID == chatID {
				out = append(out, courses[i].Title)
			}
		}
	}
	return out
}

func ccRenderChatPage(ctx context.Context, chatID int64, note string) (string, tg.ReplyMarkupClass) {
	bc, err := asResolveViaBot(ctx, chatID)
	if err != nil {
		return "❌ " + err.Error(), ccMarkup(cbBackRow("cc:bc"))
	}
	cid := strconv.FormatInt(bc.ID, 10)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s %s\n🆔 %d\n", cbChatTag(bc), bc.Title, bc.ID))
	if lc := ccLinkedCourses(bc.ID); len(lc) > 0 {
		sb.WriteString("\n📚 Linked courses:\n")
		for _, t := range lc {
			sb.WriteString("   • " + t + "\n")
		}
	} else {
		sb.WriteString("\n📚 Konatya course la link nahi.\n")
	}
	if note != "" {
		sb.WriteString("\n" + note)
	}
	return sb.String(), ccMarkup(
		cbRow(cbBtn("🔗 Link → Course", "cc:lp:"+cid)),
		cbRow(cbBtn("🤖 Bots (admin)", "cb:c:"+cid)),
		cbRow(cbBtn("🗑 List madhun kadha", "cc:bd:"+cid)),
		cbBackRow("cc:bc"))
}

func cmdBotChatsUI(ctx *ext.Context, u *ext.Update) error {
	if u.CallbackQuery != nil {
		editMenu(ctx, u, "⏳ Chats shodhat ahe...", ccMarkup(cbBackRow(ccBack)))
	}
	cctx, cancel := context.WithTimeout(asBaseCtx(), 2*time.Minute)
	defer cancel()
	t, m := ccRenderBotChats(cctx)
	cbShow(ctx, u, t, m)
	return dispatcher.EndGroups
}

// ─── 🔗 Link / Unlink ────────────────────────────────────────────────────────

func ccCoursePicker(text, prefix, back string) (string, tg.ReplyMarkupClass) {
	courses, err := db.ListAllCourses()
	if err != nil || len(courses) == 0 {
		return "Ekahi course nahi.", ccMarkup(cbBackRow(back))
	}
	var rows []tg.KeyboardButtonRow
	for _, c := range courses {
		rows = append(rows, cbRow(cbBtn("📚 "+clipRunes(c.Title, 40), prefix+c.ID.Hex())))
	}
	rows = append(rows, cbBackRow(back))
	return text, ccMarkup(rows...)
}

func ccRenderCourseLinks(courseHex, note string) (string, tg.ReplyMarkupClass) {
	id, ok := ccHexID(courseHex)
	if !ok {
		return "❌ Invalid course.", ccMarkup(cbBackRow("cc:lk"))
	}
	course, err := db.GetCourseByID(id)
	if err != nil || course == nil {
		return "❌ Course sapadla nahi.", ccMarkup(cbBackRow("cc:lk"))
	}
	var rows []tg.KeyboardButtonRow
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("📚 %s\n\n🔗 Linked chats:\n", course.Title))
	n := 0
	for _, cc := range ciCourseChats(course) {
		n++
		if course.ChannelID != 0 && cc.ChatID == normChatID(course.ChannelID) {
			sb.WriteString("   • " + cc.Title + "\n")
			continue
		}
		sb.WriteString("   • " + cc.Title + "\n")
		rows = append(rows, cbRow(cbBtn("❌ Unlink: "+clipRunes(cc.Title, 32), fmt.Sprintf("cc:ul:%s:%d", courseHex, cc.ChatID))))
	}
	if n == 0 {
		sb.WriteString("   (ekahi nahi)\n")
	}
	if note != "" {
		sb.WriteString("\n" + note)
	}
	rows = append(rows, cbRow(cbBtn("➕ Chat link kara", "cc:ln:"+courseHex)), cbBackRow("cc:lk"))
	return sb.String(), ccMarkup(rows...)
}

func ccLinkMenu(ctx *ext.Context, u *ext.Update) error {
	t, m := ccCoursePicker("🔗 Konatya course la chat link/unlink karaycha?", "cc:lc:", ccBack)
	cbShow(ctx, u, t, m)
	return dispatcher.EndGroups
}

func ccDoLink(ctx context.Context, courseHex string, chatID int64) string {
	cid, ok := ccHexID(courseHex)
	if !ok {
		return "❌ Invalid course."
	}
	bc, err := asResolveViaBot(ctx, chatID)
	if err != nil {
		return "❌ " + err.Error()
	}
	if !bc.BotAdmin {
		return "❌ Bot ya chat madhe admin nahi — adhi bot la admin kara."
	}
	db.CourseChatAdd(cid, bc.ID, bc.Title)
	db.BotChatPut(bc.ID, bc.Title)
	return "✅ Link kela: " + bc.Title
}

// ─── 🎟 Invite flow ──────────────────────────────────────────────────────────

func ccInviteMenu(ctx *ext.Context, u *ext.Update) error {
	t, m := ccCoursePicker("🎟 Konatya course sathi invite link?", "cc:i1:", ccBack)
	cbShow(ctx, u, t, m)
	return dispatcher.EndGroups
}

func ccStudentPage(courseHex string) (string, tg.ReplyMarkupClass) {
	return "👤 Link konasathi?", ccMarkup(
		cbRow(cbBtn("👥 Konihi ek jan (0)", "cc:i2:"+courseHex+":0")),
		cbRow(cbBtn("📋 Users madhun nivada", "cc:iu:"+courseHex+":0")),
		cbRow(cbBtn("✍️ Telegram ID type kara", "cc:ity:"+courseHex)),
		cbBackRow("cc:iv"))
}

const ccUsersPerPage = 10

func ccUsersPage(courseHex string, page int) (string, tg.ReplyMarkupClass) {
	users, _ := db.ListUsers()
	var list []db.User
	for _, us := range users {
		if us.TelegramID > 0 {
			list = append(list, us)
		}
	}
	if len(list) == 0 {
		return "Telegram link kelele users nahit. ✍️ ID type kara.", ccMarkup(cbBackRow("cc:i1:" + courseHex))
	}
	maxPage := (len(list) - 1) / ccUsersPerPage
	if page < 0 {
		page = 0
	}
	if page > maxPage {
		page = maxPage
	}
	var rows []tg.KeyboardButtonRow
	for _, us := range list[page*ccUsersPerPage : min(len(list), (page+1)*ccUsersPerPage)] {
		name := us.FullName
		if name == "" {
			name = us.Username
		}
		if name == "" {
			name = "User"
		}
		rows = append(rows, cbRow(cbBtn(clipRunes(name, 26)+" · "+strconv.FormatInt(us.TelegramID, 10), fmt.Sprintf("cc:i2:%s:%d", courseHex, us.TelegramID))))
	}
	var nav []tg.KeyboardButtonClass
	if page > 0 {
		nav = append(nav, cbBtn("◀️", fmt.Sprintf("cc:iu:%s:%d", courseHex, page-1)))
	}
	if page < maxPage {
		nav = append(nav, cbBtn("▶️", fmt.Sprintf("cc:iu:%s:%d", courseHex, page+1)))
	}
	if len(nav) > 0 {
		rows = append(rows, tg.KeyboardButtonRow{Buttons: nav})
	}
	rows = append(rows, cbBackRow("cc:i1:"+courseHex))
	return fmt.Sprintf("📋 Student nivada (%d/%d):", page+1, maxPage+1), ccMarkup(rows...)
}

func ccHoursPage(courseHex string, tgID int64) (string, tg.ReplyMarkupClass) {
	b := func(label string, h int) tg.KeyboardButtonClass {
		return cbBtn(label, fmt.Sprintf("cc:i3:%s:%d:%d", courseHex, tgID, h))
	}
	who := "konihi ek jan"
	if tgID > 0 {
		who = strconv.FormatInt(tgID, 10)
	}
	return "⏳ Link kiti vel valid? (ek-vaparachi)\n👤 " + who, ccMarkup(
		cbRow(b("6 tas", 6), b("24 tas", 24), b("3 divas", 72)),
		cbRow(b("7 divas", 168), b("30 divas", 720)),
		cbBackRow("cc:i1:"+courseHex))
}

func ccDaysPage(courseHex string, tgID int64, hours int) (string, tg.ReplyMarkupClass) {
	b := func(label string, d int) tg.KeyboardButtonClass {
		return cbBtn(label, fmt.Sprintf("cc:i4:%s:%d:%d:%d", courseHex, tgID, hours, d))
	}
	return "🗓 Group madhe kiti divas rahu dyaycha? Nantar aaplyaaap remove (ban nahi).", ccMarkup(
		cbRow(b("♾ Without validity", 0)),
		cbRow(b("7", 7), b("15", 15), b("30", 30)),
		cbRow(b("60", 60), b("90", 90), b("180", 180)),
		cbRow(b("365", 365), cbBtn("✏️ Custom days", fmt.Sprintf("cc:icd:%s:%d:%d", courseHex, tgID, hours))),
		cbBackRow(fmt.Sprintf("cc:i2:%s:%d", courseHex, tgID)))
}

// ─── 📋 Invites ──────────────────────────────────────────────────────────────

func ccRenderInvites(note string) (string, tg.ReplyMarkupClass) {
	list := db.CourseInviteRecent(20)
	if len(list) == 0 {
		return "Ajun ekahi invite nahi.", ccMarkup(cbRow(cbBtn("🎟 Create Invite Link", "cmd:invite")), cbBackRow(ccBack))
	}
	icon := map[string]string{db.InviteActive: "🟡 active", db.InviteUsed: "🟢 used", db.InviteExpired: "⚪ expired", db.InviteRevoked: "🔴 revoked"}
	var sb strings.Builder
	var rows []tg.KeyboardButtonRow
	sb.WriteString("🔗 Last invites:\n\n")
	for i, inv := range list {
		who := "konihi"
		if inv.StudentTG > 0 {
			who = strconv.FormatInt(inv.StudentTG, 10)
		}
		sb.WriteString(fmt.Sprintf("%d. %s | %s → %s\n   👤 for: %s", i+1, icon[inv.Status], clipRunes(inv.CourseTtl, 22), clipRunes(inv.ChatTitle, 22), who))
		if inv.Status == db.InviteUsed {
			invCopy := inv
			sb.WriteString(fmt.Sprintf("\n   ✅ joined: %s (%s)", ciDisplayName(&invCopy), inv.UsedAt.In(istLoc()).Format("02 Jan 15:04")))
			if exp := ciMemberExpiry(&invCopy); exp != nil {
				sb.WriteString(fmt.Sprintf(" | ⏳ %s", exp.In(istLoc()).Format("02 Jan 2006")))
			}
			if inv.Mismatch {
				sb.WriteString(" ⚠️ dusra user")
			}
		}
		sb.WriteString("\n\n")
		if inv.Status == db.InviteActive {
			rows = append(rows, cbRow(cbBtn(fmt.Sprintf("🔴 Revoke #%d · %s", i+1, clipRunes(inv.ChatTitle, 22)), "cc:rv:"+inv.ID.Hex())))
		}
	}
	if note != "" {
		sb.WriteString(note + "\n")
	}
	rows = append(rows, cbRow(cbBtn("🎟 Create Invite Link", "cmd:invite"), cbBtn("🔄 Refresh", "cc:il")), cbBackRow(ccBack))
	return sb.String(), ccMarkup(rows...)
}

func ccInvitesMenu(ctx *ext.Context, u *ext.Update) error {
	t, m := ccRenderInvites("")
	cbShow(ctx, u, t, m)
	return dispatcher.EndGroups
}

// ─── 👥 Members ──────────────────────────────────────────────────────────────

const ccMembersPerPage = 8

func ccMemberName(inv *db.CourseInvite) string {
	if inv == nil {
		return "unknown"
	}
	if strings.TrimSpace(inv.JoinedName) != "" {
		return strings.TrimSpace(inv.JoinedName)
	}
	if strings.TrimSpace(inv.JoinedUsername) != "" {
		return "@" + strings.TrimPrefix(strings.TrimSpace(inv.JoinedUsername), "@")
	}
	if db.ColUsers != nil {
		if us, _ := db.GetUserByTelegramID(inv.JoinedTG); us != nil && us.FullName != "" {
			return us.FullName
		}
	}
	return strconv.FormatInt(inv.JoinedTG, 10)
}

func ccRenderMembers(page int, note string) (string, tg.ReplyMarkupClass) {
	list := db.CourseInviteMembers()
	if len(list) == 0 {
		return "Ekahi active member nahi (invite varun join zalele).", ccMarkup(cbRow(cbBtn("🎟 Create Invite Link", "cmd:invite")), cbBackRow(ccBack))
	}
	maxPage := (len(list) - 1) / ccMembersPerPage
	if page < 0 {
		page = 0
	}
	if page > maxPage {
		page = maxPage
	}
	var sb strings.Builder
	var rows []tg.KeyboardButtonRow
	sb.WriteString(fmt.Sprintf("👥 Members (%d) — page %d/%d\n\n", len(list), page+1, maxPage+1))
	start := page * ccMembersPerPage
	for i, inv := range list[start:min(len(list), start+ccMembersPerPage)] {
		inv := inv
		val := "♾️ without validity"
		if exp := ciMemberExpiry(&inv); exp != nil {
			val = "⏳ " + exp.In(istLoc()).Format("02 Jan 2006")
		}
		name := ccMemberName(&inv)
		n := start + i + 1
		sb.WriteString(fmt.Sprintf("%d. %s (%d)\n   📚 %s → %s\n   %s\n\n", n, name, inv.JoinedTG, clipRunes(inv.CourseTtl, 22), clipRunes(inv.ChatTitle, 22), val))
		rows = append(rows, cbRow(
			cbBtn(fmt.Sprintf("➕ %d. %s", n, clipRunes(name, 12)), "cc:ex:"+inv.ID.Hex()),
			cbBtn(fmt.Sprintf("🗑 %d. %s", n, clipRunes(name, 12)), "cc:rm:"+inv.ID.Hex())))
	}
	if note != "" {
		sb.WriteString(note + "\n")
	}
	var nav []tg.KeyboardButtonClass
	if page > 0 {
		nav = append(nav, cbBtn("◀️", fmt.Sprintf("cc:ml:%d", page-1)))
	}
	nav = append(nav, cbBtn("🔄", fmt.Sprintf("cc:ml:%d", page)))
	if page < maxPage {
		nav = append(nav, cbBtn("▶️", fmt.Sprintf("cc:ml:%d", page+1)))
	}
	rows = append(rows, tg.KeyboardButtonRow{Buttons: nav}, cbBackRow(ccBack))
	return sb.String(), ccMarkup(rows...)
}

func ccMembersMenu(ctx *ext.Context, u *ext.Update) error {
	t, m := ccRenderMembers(0, "")
	cbShow(ctx, u, t, m)
	return dispatcher.EndGroups
}

// ─── callback router ─────────────────────────────────────────────────────────

func handleCCCb(ctx *ext.Context, u *ext.Update) error {
	if gateBlockCallback(ctx, u) {
		return dispatcher.EndGroups
	}
	cbq := u.CallbackQuery
	if !isAdminUser(u.EffectiveUser().GetID()) {
		_, _ = ctx.AnswerCallback(&tg.MessagesSetBotCallbackAnswerRequest{QueryID: cbq.QueryID, Message: "⛔ Not authorised.", Alert: true})
		return dispatcher.EndGroups
	}
	_, _ = ctx.AnswerCallback(&tg.MessagesSetBotCallbackAnswerRequest{QueryID: cbq.QueryID})
	data := string(cbq.Data)
	adminID := u.EffectiveUser().GetID()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				utils.Logger.Sugar().Errorw("cc cb panic", "panic", r, "data", data)
				editMenu(ctx, u, "❌ Anapekshit error — punha prayatna kara.", ccMarkup(cbBackRow(ccBack)))
			}
		}()
		ccRoute(ctx, u, adminID, data)
	}()
	return dispatcher.EndGroups
}

func ccRoute(ctx *ext.Context, u *ext.Update, adminID int64, data string) {
	p := strings.Split(strings.TrimPrefix(data, "cc:"), ":")
	arg := func(i int) string {
		if i < len(p) {
			return p[i]
		}
		return ""
	}
	argInt := func(i int) int64 {
		v, _ := strconv.ParseInt(arg(i), 10, 64)
		return v
	}
	show := func(t string, m tg.ReplyMarkupClass) { cbShow(ctx, u, t, m) }
	busy := func(back string) {
		editMenu(ctx, u, "⏳ Kaam chalu ahe...", ccMarkup(cbBackRow(back)))
	}
	cctx, cancel := context.WithTimeout(asBaseCtx(), 3*time.Minute)
	defer cancel()

	switch p[0] {

	// 🤝 bot chats
	case "bc":
		busy(ccBack)
		t, m := ccRenderBotChats(cctx)
		show(t, m)
	case "bp":
		t, m := ccRenderChatPage(cctx, argInt(1), "")
		show(t, m)
	case "bd":
		db.BotChatDelete(argInt(1))
		busy(ccBack)
		t, m := ccRenderBotChats(cctx)
		show(t, m)
	case "lp": // chat -> course select
		cid := arg(1)
		courses, _ := db.ListAllCourses()
		var rows []tg.KeyboardButtonRow
		for _, c := range courses {
			rows = append(rows, cbRow(cbBtn("📚 "+clipRunes(c.Title, 40), "cc:lg:"+c.ID.Hex()+":"+cid)))
		}
		rows = append(rows, cbBackRow("cc:bp:"+cid))
		show("📚 Ha chat konatya course la link karaycha?", ccMarkup(rows...))

	// 🔗 link / unlink
	case "lk":
		t, m := ccCoursePicker("🔗 Konatya course la chat link/unlink karaycha?", "cc:lc:", ccBack)
		show(t, m)
	case "lc":
		t, m := ccRenderCourseLinks(arg(1), "")
		show(t, m)
	case "ln": // course -> chat select
		courseHex := arg(1)
		busy("cc:lc:" + courseHex)
		linked := map[int64]bool{}
		if id, ok := ccHexID(courseHex); ok {
			if c, _ := db.GetCourseByID(id); c != nil {
				for _, cc := range ciCourseChats(c) {
					linked[cc.ChatID] = true
				}
			}
		}
		var rows []tg.KeyboardButtonRow
		for i, c := range botAdminChats(cctx, nil) {
			if i >= 40 || linked[c.ID] {
				continue
			}
			rows = append(rows, cbRow(cbBtn(cbChatTag(c)+" "+clipRunes(c.Title, 38), fmt.Sprintf("cc:lg:%s:%d", courseHex, c.ID))))
		}
		rows = append(rows, cbBackRow("cc:lc:"+courseHex))
		show("💬 Konta channel/group link karaycha? (bot admin asleli)", ccMarkup(rows...))
	case "lg":
		busy("cc:lc:" + arg(1))
		note := ccDoLink(cctx, arg(1), argInt(2))
		t, m := ccRenderCourseLinks(arg(1), note)
		show(t, m)
	case "ul":
		if cid, ok := ccHexID(arg(1)); ok {
			db.CourseChatRemove(cid, argInt(2))
		}
		t, m := ccRenderCourseLinks(arg(1), "✅ Link kadhla.")
		show(t, m)

	// 🎟 invite
	case "iv":
		t, m := ccCoursePicker("🎟 Konatya course sathi invite link?", "cc:i1:", ccBack)
		show(t, m)
	case "i1":
		ccClearAwait(adminID)
		t, m := ccStudentPage(arg(1))
		show(t, m)
	case "iu":
		t, m := ccUsersPage(arg(1), int(argInt(2)))
		show(t, m)
	case "ity":
		ccSetAwait(adminID, arg(1))
		show("✍️ Student cha Telegram ID pathva (0 = konihi ek jan).\n\n(3 min madhe)", ccMarkup(cbBackRow("cc:i1:"+arg(1))))
	case "i2":
		t, m := ccHoursPage(arg(1), argInt(2))
		show(t, m)
	case "i3":
		ccClearAwait(adminID)
		t, m := ccDaysPage(arg(1), argInt(2), int(argInt(3)))
		show(t, m)
	case "icd":
		ccSetDaysAwait(adminID, arg(1), argInt(2), int(argInt(3)))
		show("✏️ Custom validity divas pathva (e.g. 5, 10, 45; 0 = without validity).\n\n(3 min madhe)", ccMarkup(cbBackRow(fmt.Sprintf("cc:i3:%s:%d:%d", arg(1), argInt(2), argInt(3)))))
	case "i4":
		cid, ok := ccHexID(arg(1))
		if !ok {
			return
		}
		course, _ := db.GetCourseByID(cid)
		if course == nil {
			show("❌ Course sapadla nahi.", ccMarkup(cbBackRow("cc:iv")))
			return
		}
		busy("cc:iv")
		res := ccRunInviteSafe(cctx, course, argInt(2), int(argInt(3)), int(argInt(4)), adminID)
		show(res, ccMarkup(cbRow(cbBtn("📋 Invites", "cc:il")), cbRow(cbBtn("🎟 Ajun ek", "cc:iv")), cbBackRow(ccBack)))

	// 📋 invites
	case "il":
		t, m := ccRenderInvites("")
		show(t, m)
	case "rv":
		id, ok := ccHexID(arg(1))
		note := "❌ Invalid"
		if ok {
			note = ciRevokeInvite(id)
		}
		t, m := ccRenderInvites(note)
		show(t, m)

	// 👥 members
	case "ml":
		t, m := ccRenderMembers(int(argInt(1)), "")
		show(t, m)
	case "ex":
		h := arg(1)
		b := func(d int) tg.KeyboardButtonClass {
			return cbBtn(fmt.Sprintf("+%d", d), fmt.Sprintf("cc:exd:%s:%d", h, d))
		}
		show("➕ Kiti divas vadhvaycha?", ccMarkup(cbRow(b(7), b(15), b(30)), cbRow(b(90), b(180), b(365)), cbBackRow("cc:ml:0")))
	case "exd":
		note := "❌ Invalid"
		if id, ok := ccHexID(arg(1)); ok {
			note = ciExtendMember(id, int(argInt(2)))
		}
		t, m := ccRenderMembers(0, note)
		show(t, m)
	case "rm":
		h := arg(1)
		name := "ha member"
		if id, ok := ccHexID(h); ok {
			if inv, err := db.CourseInviteGet(id); err == nil {
				name = ccMemberName(inv) + " (" + clipRunes(inv.ChatTitle, 24) + ")"
			}
		}
		show("🗑 "+name+" la group madhun kadhu? (ban nahi — navin link ne parat join karta yeil)",
			ccMarkup(cbRow(cbBtn("✅ Ho, kadha", "cc:rmy:"+h), cbBtn("❌ Nahi", "cc:ml:0"))))
	case "rmy":
		busy("cc:ml:0")
		note := "❌ Invalid"
		if id, ok := ccHexID(arg(1)); ok {
			note = ciRemoveMember(id)
		}
		t, m := ccRenderMembers(0, note)
		show(t, m)
	}
}

func ccRunInviteSafe(ctx context.Context, course *db.Course, student int64, hours, days int, adminID int64) string {
	if hours <= 0 {
		hours = ciLinkHours()
	}
	return ciRunInvite(ctx, course, student, hours, days, adminID)
}

// LoadCourseChatUI — commands.Load() reflect ne auto call karto.
func (m *command) LoadCourseChatUI(d dispatcher.Dispatcher) {
	d.AddHandler(handlers.NewCallbackQuery(filters.CallbackQuery.Prefix("cc:"), handleCCCb))
	d.AddHandlerToGroup(handlers.NewMessage(nil, handleCCText), -3)
}
