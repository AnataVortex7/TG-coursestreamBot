// internal/commands/admin_lock.go
//
// Group -7: baki sagalya handlers chya aadhi chalto, mhanun password message
// relay / gate / wizard paryant pohochat nahi.
package commands

import (
	"crypto/sha256"
	"crypto/subtle"
	"strings"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/utils"

	"github.com/celestix/gotgproto/dispatcher"
	"github.com/celestix/gotgproto/dispatcher/handlers"
	"github.com/celestix/gotgproto/dispatcher/handlers/filters"
	"github.com/celestix/gotgproto/ext"
	"github.com/gotd/td/tg"
)

const adminCloseLabel = "🔒 Close Admin"

func (m *command) LoadAdminLock(d dispatcher.Dispatcher) {
	log := m.log.Named("adminlock")
	defer log.Sugar().Info("Loaded admin lock")
	d.AddHandlerToGroup(handlers.NewMessage(nil, handleAdminLock), -7)
	d.AddHandler(handlers.NewCallbackQuery(filters.CallbackQuery.Equal("admoff"), handleAdminOffButton))
}

func samePassword(a, b string) bool {
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

func handleAdminLock(ctx *ext.Context, u *ext.Update) error {
	msg := u.EffectiveMessage
	user := u.EffectiveUser()
	chat := u.EffectiveChat()
	if msg == nil || user == nil || chat == nil {
		return dispatcher.ContinueGroups
	}
	id := user.GetID()
	// Fakt private chat + ALLOWED_USERS.
	if chat.GetID() != id || !utils.Contains(config.ValueOf.AllowedUsers, id) {
		return dispatcher.ContinueGroups
	}
	pass := db.AdminChatPassword()
	if pass == "" {
		return dispatcher.ContinueGroups
	}
	txt := strings.TrimSpace(msg.Text)

	// Password (unlock asताना parat takla tari delete).
	if samePassword(txt, strings.TrimSpace(pass)) {
		deleteSilently(ctx, msg.ID)
		if err := db.SetAdminUnlocked(id, true); err != nil {
			sendSilent(ctx, id, "❌ Error, parat prayatna kara.", nil)
			return dispatcher.EndGroups
		}
		sendSilent(ctx, id, "🔓", mainReplyKeyboardForUser(id))
		return dispatcher.EndGroups
	}

	cmd := strings.ToLower(txt)
	if i := strings.Index(cmd, "@"); i > 0 {
		cmd = cmd[:i]
	}
	if cmd != "/close" && cmd != "/adminoff" && txt != adminCloseLabel {
		return dispatcher.ContinueGroups
	}
	if !db.IsAdminActive(id) {
		return dispatcher.ContinueGroups // locked => normal user sarkhech
	}
	deleteSilently(ctx, msg.ID)
	if err := db.SetAdminUnlocked(id, false); err != nil {
		sendSilent(ctx, id, "❌ Lock zala nahi, parat prayatna kara.", nil)
		return dispatcher.EndGroups
	}
	clearAdminPrompts(id)
	sendSilent(ctx, id, "👇 Menu", mainReplyKeyboardForUser(id))
	return dispatcher.EndGroups
}

// clearAdminPrompts — lock hotana ardhvat admin prompts/wizards pusun taka.
func clearAdminPrompts(id int64) {
	clearPending(id)
	clearUserbotLogin(id)
	clearASWizard(id)
	ccClearAwait(id)
}

// handleAdminOffButton — /cmd menu madhla "🔒 Admin Mode OFF".
func handleAdminOffButton(ctx *ext.Context, u *ext.Update) error {
	user, q := u.EffectiveUser(), u.CallbackQuery
	if user == nil || q == nil {
		return dispatcher.EndGroups
	}
	id := user.GetID()
	_, _ = ctx.AnswerCallback(&tg.MessagesSetBotCallbackAnswerRequest{QueryID: q.QueryID})
	if db.AdminChatPassword() == "" || !db.IsAdminActive(id) || db.SetAdminUnlocked(id, false) != nil {
		return dispatcher.EndGroups
	}
	deleteSilently(ctx, q.MsgID)
	clearAdminPrompts(id)
	sendSilent(ctx, id, "👇 Menu", mainReplyKeyboardForUser(id))
	return dispatcher.EndGroups
}

func deleteSilently(ctx *ext.Context, msgID int) {
	_, err := ctx.Raw.MessagesDeleteMessages(ctx, &tg.MessagesDeleteMessagesRequest{Revoke: true, ID: []int{msgID}})
	if err != nil {
		utils.Logger.Sugar().Warnw("adminlock: message delete failed", "err", err)
	}
}

func sendSilent(ctx *ext.Context, chatID int64, text string, markup tg.ReplyMarkupClass) {
	_, _ = ctx.SendMessage(chatID, &tg.MessagesSendMessageRequest{
		Message: text, ReplyMarkup: markup, Silent: true,
	})
}
