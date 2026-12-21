package commands

// ADMIN_PASSWORD — bot chya private chat madhe ENV madhla password text mhanun
// pathavla ki to user silently admin hoto (/cmd etc. chalatat). Password cha message
// delete hoto ani bot kahich reply det nahi — baki lokanna normal user sarkhach vagto.
import (
	"crypto/subtle"
	"strings"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/db"

	"github.com/celestix/gotgproto/dispatcher"
	"github.com/celestix/gotgproto/dispatcher/handlers"
	"github.com/celestix/gotgproto/dispatcher/handlers/filters"
	"github.com/celestix/gotgproto/ext"
	"github.com/gotd/td/tg"
)

func (m *command) LoadAAdminPassword(d dispatcher.Dispatcher) {
	// Group -2: relay (-1) aadhi — password admin la forward hou naye.
	d.AddHandlerToGroup(handlers.NewMessage(nil, handleAdminPassword), -2)
	// /adminoff — password-admin mode BAND. Password-admin nasel tar kahich hot nahi (normal command sarkhach vagto).
	d.AddHandlerToGroup(handlers.NewCommand("adminoff", handleAdminOff), -2)
	// 🔒 Admin Mode OFF button (/cmd menu madhe)
	d.AddHandler(handlers.NewCallbackQuery(filters.CallbackQuery.Equal("admoff"), handleAdminOffButton))
}

func handleAdminOffButton(ctx *ext.Context, u *ext.Update) error {
	user := u.EffectiveUser()
	if user == nil || u.CallbackQuery == nil {
		return dispatcher.EndGroups
	}
	id := user.GetID()
	if config.IsPasswordAdmin(id) {
		config.RevokeAdmin(id)
		db.DeleteAdminGrant(id)
		_ = ctx.DeleteMessages(id, []int{u.CallbackQuery.MsgID})
		_, _ = ctx.AnswerCallback(&tg.MessagesSetBotCallbackAnswerRequest{QueryID: u.CallbackQuery.QueryID, Message: "🔒 Admin mode band zala"})
	} else {
		_, _ = ctx.AnswerCallback(&tg.MessagesSetBotCallbackAnswerRequest{QueryID: u.CallbackQuery.QueryID})
	}
	return dispatcher.EndGroups
}

func handleAdminOff(ctx *ext.Context, u *ext.Update) error {
	user := u.EffectiveUser()
	chat := u.EffectiveChat()
	msg := u.EffectiveMessage
	if user == nil || chat == nil || msg == nil {
		return dispatcher.ContinueGroups
	}
	id := user.GetID()
	if chat.GetID() != id || !config.IsPasswordAdmin(id) {
		return dispatcher.ContinueGroups
	}
	config.RevokeAdmin(id)
	db.DeleteAdminGrant(id)
	_ = ctx.DeleteMessages(chat.GetID(), []int{msg.ID})
	_, _ = ctx.Reply(u, ext.ReplyTextString("🔒 Admin mode band zala. Parat chalu karayla password pathava."), nil)
	return dispatcher.EndGroups
}

func handleAdminPassword(ctx *ext.Context, u *ext.Update) error {
	pw := config.ValueOf.AdminPassword
	if pw == "" {
		return dispatcher.ContinueGroups
	}
	msg := u.EffectiveMessage
	user := u.EffectiveUser()
	chat := u.EffectiveChat()
	if msg == nil || user == nil || chat == nil || msg.Text == "" {
		return dispatcher.ContinueGroups
	}
	senderID := user.GetID()
	// fakt private chat (group madhe password lik hou naye)
	if chat.GetID() != senderID {
		return dispatcher.ContinueGroups
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(msg.Text)), []byte(pw)) != 1 {
		return dispatcher.ContinueGroups
	}

	// Fakt ALLOWED_USERS madhle Telegram IDs admin hou shaktat; baki sarvanna
	// ha message normal text sarkhach (relay vagaire) — kahi ulakhat nahi.
	if !config.CanUnlockAdmin(senderID) {
		return dispatcher.ContinueGroups
	}
	config.GrantAdmin(senderID)
	db.SaveAdminGrant(senderID, config.AdminPasswordHash())
	// password cha message chat madhun ghalava (kahi disu naye)
	_ = ctx.DeleteMessages(chat.GetID(), []int{msg.ID})
	return dispatcher.EndGroups
}
