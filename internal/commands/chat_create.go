// internal/commands/chat_create.go
//
// /newchat — AutoSync cha userbot account select karun NAVIN private channel / group banvto.
//
// Wizard: account → type (channel/group) → naav → about → forward protection → members hide (group)
//         → course bot admin → confirm → create.
//
// Banalela chat PRIVATE asto (public username nahi). Course bot la admin rights (invite/ban/post/pin/delete)
// dile jatat — pudhche phases (user add/remove, validity, invite links) sathi he lagte.
package commands

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/utils"

	"github.com/celestix/gotgproto/dispatcher"
	"github.com/celestix/gotgproto/dispatcher/handlers"
	"github.com/celestix/gotgproto/ext"
	"github.com/gotd/td/tg"
)

const (
	ncStepAccount = iota
	ncStepKind
	ncStepTitle
	ncStepAbout
	ncStepProtect
	ncStepHide
	ncStepBot
	ncStepConfirm
)

type ncWizard struct {
	mu         sync.Mutex
	step       int
	sessions   []db.UserBotSessionDoc
	sessionKey string
	sessionLbl string
	isGroup    bool
	title      string
	about      string
	protect    bool
	hide       bool
	addBot     bool
	plan       *db.ChatAdminPlan // panel/web: custom admin plan (nil = addBot asel tar saved default plan)
	defaultKey string // embedded: source account (list madhe mark)
	onDone     func(*ext.Context, *ext.Update, *asChat) // embedded: chat banlyavar callback
	expires    time.Time
}

const ncTTL = 15 * time.Minute

var (
	ncMu  sync.Mutex
	ncWiz = map[int64]*ncWizard{}
)

func getNCWizard(id int64) *ncWizard {
	ncMu.Lock()
	defer ncMu.Unlock()
	w, ok := ncWiz[id]
	if !ok {
		return nil
	}
	if time.Now().After(w.expires) {
		delete(ncWiz, id)
		return nil
	}
	return w
}

func setNCWizard(id int64, w *ncWizard) {
	w.expires = time.Now().Add(ncTTL)
	ncMu.Lock()
	ncWiz[id] = w
	ncMu.Unlock()
}

func clearNCWizard(id int64) {
	ncMu.Lock()
	delete(ncWiz, id)
	ncMu.Unlock()
}

func touchNCWizard(w *ncWizard) {
	ncMu.Lock()
	w.expires = time.Now().Add(ncTTL)
	ncMu.Unlock()
}

func ncYesNo(text string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "1", "ho", "yes", "y":
		return true, true
	case "2", "nahi", "no", "n":
		return false, true
	}
	return false, false
}

func ncYN(b bool) string {
	if b {
		return "✅ Ho"
	}
	return "❌ Nahi"
}

func cmdNewChat(ctx *ext.Context, u *ext.Update) error {
	senderID := u.EffectiveUser().GetID()
	clearASWizard(senderID) // dusre wizard che replies khau nayet
	ncBegin(ctx, u, senderID, "", nil)
	return dispatcher.EndGroups
}

// ncBegin — wizard suru. onDone != nil => embedded (AutoSync destination madhun): course bot nehmi admin hoto, ani banlyavar callback.
func ncBegin(ctx *ext.Context, u *ext.Update, senderID int64, defaultKey string, onDone func(*ext.Context, *ext.Update, *asChat)) {
	docs, err := db.GetAllUserBotSessions()
	if err != nil || len(docs) == 0 {
		reply(ctx, u, "❌ Ekahi userbot account login nahi.\n\n/asaccount ne account login kara, mag /newchat.")
		return
	}
	w := &ncWizard{step: ncStepAccount, sessions: docs, defaultKey: defaultKey, onDone: onDone}
	setNCWizard(senderID, w)
	var sb strings.Builder
	sb.WriteString("🆕 NAVIN CHANNEL / GROUP\n\n🤖 Konatya USERBOT ACCOUNT ne banvaycha? (to tyacha owner hoil)\n\n")
	for i, d := range docs {
		mark := ""
		if defaultKey != "" && d.Key == defaultKey {
			mark = "  ← source cha account"
		}
		sb.WriteString(fmt.Sprintf("%d. %s%s\n", i+1, asSessionLabel(d), mark))
	}
	sb.WriteString("\nNumber pathva (same kiva dusra account)." + asWizardCancelHint())
	reply(ctx, u, sb.String())
}

func handleNewChatWizard(ctx *ext.Context, u *ext.Update) error {
	msg := u.EffectiveMessage
	if msg == nil || u.EffectiveUser() == nil {
		return dispatcher.ContinueGroups
	}
	senderID := u.EffectiveUser().GetID()
	w := getNCWizard(senderID)
	if w == nil || !utils.Contains(config.Admins(), senderID) {
		return dispatcher.ContinueGroups
	}
	text := strings.TrimSpace(msg.Text)
	low := strings.ToLower(text)
	if low == "/cancel" || low == "cancel" {
		clearNCWizard(senderID)
		reply(ctx, u, "❌ Cancel kela.")
		return dispatcher.EndGroups
	}
	if strings.HasPrefix(text, "/") {
		clearNCWizard(senderID)
		return dispatcher.ContinueGroups
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				utils.Logger.Sugar().Errorw("newchat wizard panic", "panic", r)
				clearNCWizard(senderID)
				reply(ctx, u, "❌ Anapekshit error — /newchat punha suru kara.")
			}
		}()
		w.mu.Lock()
		defer w.mu.Unlock()
		ncWizardStep(ctx, u, senderID, w, text)
	}()
	return dispatcher.EndGroups
}

func ncSummary(w *ncWizard) string {
	kind := "📢 Channel"
	if w.isGroup {
		kind = "👥 Group (supergroup)"
	}
	hide := "— (channel madhe members adhich lapavlele astat)"
	if w.isGroup {
		hide = ncYN(w.hide)
	}
	return fmt.Sprintf("📋 SUMMARY\n\n🤖 Account: %s\n🔖 Type: %s\n📝 Naav: %s\nℹ️ About: %s\n🔒 Private: ✅ Ho (public link nahi)\n🚫 Forward protection: %s\n🙈 Members hide: %s\n🤝 Course bot admin: %s",
		w.sessionLbl, kind, w.title, ncDash(w.about), ncYN(w.protect), hide, ncYN(w.addBot))
}

func ncDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func ncWizardStep(ctx *ext.Context, u *ext.Update, senderID int64, w *ncWizard, text string) {
	touchNCWizard(w)
	switch w.step {

	case ncStepAccount:
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > len(w.sessions) {
			reply(ctx, u, "❌ Yadi madhla number pathva:")
			return
		}
		d := w.sessions[n-1]
		w.sessionKey = d.Key
		w.sessionLbl = asSessionLabel(d)
		w.step = ncStepKind
		reply(ctx, u, "🔖 Kay banvaycha?\n\n1 = 📢 Channel (fakt admin post karto)\n2 = 👥 Group (members chat karu shaktat)"+asWizardCancelHint())

	case ncStepKind:
		switch text {
		case "1":
			w.isGroup = false
		case "2":
			w.isGroup = true
		default:
			reply(ctx, u, "❌ 1 (channel) kiva 2 (group) pathva:")
			return
		}
		w.step = ncStepTitle
		reply(ctx, u, "📝 Naav dya (1-128 characters):"+asWizardCancelHint())

	case ncStepTitle:
		t := strings.TrimSpace(asCleanLine(text))
		if t == "" || len([]rune(t)) > 128 {
			reply(ctx, u, "❌ Naav 1-128 characters che dya:")
			return
		}
		w.title = t
		w.step = ncStepAbout
		reply(ctx, u, "ℹ️ About / description dya (max 255). Nako tar - pathva."+asWizardCancelHint())

	case ncStepAbout:
		if strings.TrimSpace(text) != "-" {
			a := strings.TrimSpace(text)
			if len([]rune(a)) > 255 {
				reply(ctx, u, "❌ Max 255 characters. Chota pathva (kiva -):")
				return
			}
			w.about = a
		} else {
			w.about = ""
		}
		w.step = ncStepProtect
		reply(ctx, u, "🚫 FORWARD PROTECTION (forward / save / copy band) laavaychi?\n\n1 = Ho\n2 = Nahi"+asWizardCancelHint())

	case ncStepProtect:
		v, ok := ncYesNo(text)
		if !ok {
			reply(ctx, u, "❌ 1 (ho) kiva 2 (nahi) pathva:")
			return
		}
		w.protect = v
		if w.isGroup {
			w.step = ncStepHide
			reply(ctx, u, "🙈 MEMBERS HIDE karaychi? (members list kunalach disnar nahi)\n\n1 = Ho\n2 = Nahi\n\nℹ️ Telegram he fakt motha group (sadharan 100+ members) asel tarach allow karto — nahi zala tar nantar kara."+asWizardCancelHint())
		} else {
			w.hide = false
			ncNextAfterHide(ctx, u, w)
		}

	case ncStepHide:
		v, ok := ncYesNo(text)
		if !ok {
			reply(ctx, u, "❌ 1 (ho) kiva 2 (nahi) pathva:")
			return
		}
		w.hide = v
		ncNextAfterHide(ctx, u, w)

	case ncStepBot:
		v, ok := ncYesNo(text)
		if !ok {
			reply(ctx, u, "❌ 1 (ho) kiva 2 (nahi) pathva:")
			return
		}
		w.addBot = v
		w.step = ncStepConfirm
		reply(ctx, u, ncSummary(w)+"\n\n✅ Banvu? 1 = Ho, 2 = Cancel")

	case ncStepConfirm:
		v, ok := ncYesNo(text)
		if !ok || !v {
			clearNCWizard(senderID)
			reply(ctx, u, "❌ Cancel kela. (/newchat ne punha suru kara)")
			return
		}
		reply(ctx, u, "⏳ Banvat ahe...")
		cctx, cancel := context.WithTimeout(asBaseCtx(), 2*time.Minute)
		defer cancel()
		res, chat, err := ncCreate(cctx, w)
		clearNCWizard(senderID)
		if err != nil {
			reply(ctx, u, "❌ Banvta ala nahi: "+err.Error())
			return
		}
		reply(ctx, u, res)
		if w.onDone != nil && chat != nil {
			w.onDone(ctx, u, chat)
		}
	}
}

// ncNextAfterHide — embedded (AutoSync destination) madhe bot admin compulsory (bot ne post karaycha), mhanun prashna nahi.
func ncNextAfterHide(ctx *ext.Context, u *ext.Update, w *ncWizard) {
	if w.onDone != nil {
		w.addBot = true
		w.step = ncStepConfirm
		reply(ctx, u, ncSummary(w)+"\n\n✅ Banvu ani destination mhanun vaparu? 1 = Ho, 2 = Cancel")
		return
	}
	w.step = ncStepBot
	reply(ctx, u, ncBotPrompt())
}

func ncBotPrompt() string {
	uname := ""
	if MainBotClient != nil && MainBotClient.Self != nil && MainBotClient.Self.Username != "" {
		uname = " (@" + MainBotClient.Self.Username + ")"
	}
	return "🤝 Course bot" + uname + " la ADMIN banvaycha?\n(Invite links, user add/remove sathi he pudhe lagnar.)\n\n1 = Ho (recommended)\n2 = Nahi" + asWizardCancelHint()
}

func ncChannelFromUpdates(res tg.UpdatesClass) *tg.Channel {
	var chats []tg.ChatClass
	switch r := res.(type) {
	case *tg.Updates:
		chats = r.Chats
	case *tg.UpdatesCombined:
		chats = r.Chats
	}
	for _, c := range chats {
		if ch, ok := c.(*tg.Channel); ok {
			return ch
		}
	}
	return nil
}

// ncCreate — channel/group banvto + settings lavto. Settings fail zalya tari chat banlela asto (warnings dakhvto).
func ncCreate(ctx context.Context, w *ncWizard) (string, *asChat, error) {
	client, err := asClientForKey(ctx, w.sessionKey)
	if err != nil {
		return "", nil, fmt.Errorf("userbot chalu nahi: %w", err)
	}
	api := client.API()

	res, err := utils.ExecuteWithFloodWait(ctx, func() (tg.UpdatesClass, error) {
		return api.ChannelsCreateChannel(ctx, &tg.ChannelsCreateChannelRequest{
			Broadcast: !w.isGroup,
			Megagroup: w.isGroup,
			Title:     w.title,
			About:     w.about,
		})
	})
	if err != nil {
		return "", nil, err
	}
	ch := ncChannelFromUpdates(res)
	if ch == nil {
		return "", nil, fmt.Errorf("chat banla pan Telegram ne details dile nahit — account madhe tapasa")
	}
	chat := asFromChannel(ch)

	var warns []string
	var oks []string

	if w.protect {
		if _, e := api.MessagesToggleNoForwards(ctx, &tg.MessagesToggleNoForwardsRequest{Peer: chat.Peer, Enabled: true}); e != nil {
			warns = append(warns, "🚫 Forward protection lagla nahi: "+e.Error())
		} else {
			oks = append(oks, "🚫 Forward protection ON")
		}
	}

	if w.isGroup && w.hide {
		if _, e := api.ChannelsToggleParticipantsHidden(ctx, &tg.ChannelsToggleParticipantsHiddenRequest{Channel: chat.Input, Enabled: true}); e != nil {
			warns = append(warns, "🙈 Members hide zale nahit (Telegram la jast members lagtat?): "+e.Error())
		} else {
			oks = append(oks, "🙈 Members hidden")
		}
	}

	var plan *db.ChatAdminPlan
	if w.plan != nil {
		plan = w.plan
	} else if w.addBot {
		d := db.GetChatAdminPlan() // saved default (main bot + workers + extras)
		d.MainBot = true
		if d.MainBotPerms == (db.ChatAdminPerms{}) {
			d.MainBotPerms = db.FullAdminPerms()
		}
		plan = &d
	}
	if plan != nil {
		o, wr := ncApplyAdminPlan(ctx, api, chat, *plan)
		oks = append(oks, o...)
		warns = append(warns, wr...)
	}

	kind := "Channel"
	if w.isGroup {
		kind = "Group"
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🎉 %s tayar!\n\n📝 %s\n🆔 Chat ID: %d\n🔒 Private\n🤖 Owner: %s\n", kind, chat.Title, chat.ID, w.sessionLbl))
	if len(oks) > 0 {
		sb.WriteString("\n" + strings.Join(oks, "\n") + "\n")
	}
	if len(warns) > 0 {
		sb.WriteString("\n⚠️ " + strings.Join(warns, "\n⚠️ ") + "\n")
	}
	sb.WriteString("\nHa Chat ID course/AutoSync madhe vapra.")
	return sb.String(), chat, nil
}

// ncMakeBotAdmin — main course bot la admin (invite/ban/post/edit/delete/pin) banvto — userbot (owner) kadun.
func ncMakeBotAdmin(ctx context.Context, api *tg.Client, chat *asChat) error {
	if MainBotClient == nil || MainBotClient.Self == nil || MainBotClient.Self.Username == "" {
		return fmt.Errorf("main bot client ready nahi")
	}
	uname := MainBotClient.Self.Username
	rp, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: uname})
	if err != nil {
		return fmt.Errorf("@%s resolve zala nahi: %w", uname, err)
	}
	var botUser *tg.User
	for _, uc := range rp.Users {
		if us, ok := uc.(*tg.User); ok && us.ID == MainBotClient.Self.ID {
			botUser = us
			break
		}
	}
	if botUser == nil {
		return fmt.Errorf("@%s user sapadla nahi", uname)
	}
	_, err = api.ChannelsEditAdmin(ctx, &tg.ChannelsEditAdminRequest{
		Channel: chat.Input,
		UserID:  &tg.InputUser{UserID: botUser.ID, AccessHash: botUser.AccessHash},
		AdminRights: tg.ChatAdminRights{
			ChangeInfo:     true,
			PostMessages:   true,
			EditMessages:   true,
			DeleteMessages: true,
			BanUsers:       true,
			InviteUsers:    true,
			PinMessages:    true,
			ManageTopics:   true,
		},
		Rank: "admin",
	})
	return err
}

func init() {
	registerCmd(menuCmd{key: "newchat", label: "🆕 New Channel/Group", kind: kindView, fn: adminOnly(cmdNewChat)})
}

// LoadNewChat — commands.Load() reflect ne auto call karto.
func (m *command) LoadNewChat(d dispatcher.Dispatcher) {
	d.AddHandler(handlers.NewCommand("newchat", adminOnly(cmdNewChat)))
	// Group -3 — AutoSync wizard sarkhach: menu/relay chya aadhi plain-text replies.
	d.AddHandlerToGroup(handlers.NewMessage(nil, handleNewChatWizard), -3)
}
