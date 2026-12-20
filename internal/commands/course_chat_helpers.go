// internal/commands/course_chat_helpers.go
//
// course_chat_ui.go (Phase 6) ne vaparleli chhoti UI helpers.
// Ya helpers chi definition Phase 6 zip madhe nasalyamule build madhe
// "undefined: cbBtn / cbRow / cbBackRow / cbShow / cbChatTag / isAdminUser" yet hote.
package commands

import (
	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/utils"

	"github.com/celestix/gotgproto/ext"
	"github.com/gotd/td/tg"
)

// cbBtn — ek callback button.
func cbBtn(text, data string) tg.KeyboardButtonClass {
	return &tg.KeyboardButtonCallback{Text: text, Data: []byte(data)}
}

// cbRow — buttons chi ek oli.
func cbRow(btns ...tg.KeyboardButtonClass) tg.KeyboardButtonRow {
	return tg.KeyboardButtonRow{Buttons: btns}
}

// cbBackRow — "⬅️ Back" button chi oli; data = jithe parat jayche te callback.
func cbBackRow(data string) tg.KeyboardButtonRow {
	return cbRow(cbBtn("⬅️ Back", data))
}

// cbChatTag — chat cha prakar dakhavnara emoji (channel / group).
func cbChatTag(c *asChat) string {
	if c == nil {
		return "💬"
	}
	if c.Broadcast {
		return "📢"
	}
	return "👥"
}

// isAdminUser — config madhil AllowedUsers paiki ahe ka.
func isAdminUser(id int64) bool {
	return utils.Contains(config.ValueOf.AllowedUsers, id)
}

// cbShow — button daballe asel tar tech message edit kara, nahitar navin message pathva.
func cbShow(ctx *ext.Context, u *ext.Update, text string, markup tg.ReplyMarkupClass) {
	if u.CallbackQuery != nil {
		editMenu(ctx, u, text, markup)
		return
	}
	_, _ = ctx.Reply(u, ext.ReplyTextString(text), &ext.ReplyOpts{Markup: markup})
}
