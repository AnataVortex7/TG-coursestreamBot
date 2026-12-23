package commands

import (
	"fmt"
	"strings"

	"EverythingSuckz/fsb/internal/wmqueue"

	"github.com/celestix/gotgproto/dispatcher"
	"github.com/celestix/gotgproto/ext"
	"github.com/gotd/td/tg"
)

func colabButton(text, data string) *tg.KeyboardButtonCallback {
	return &tg.KeyboardButtonCallback{Text: text, Data: []byte(data)}
}

func colabRow(b ...tg.KeyboardButtonClass) tg.KeyboardButtonRow {
	return tg.KeyboardButtonRow{Buttons: b}
}

// colabWorkerButtons adds unauthorised workers and their buttons to the status.
func colabWorkerButtons(msg string) (string, tg.ReplyMarkupClass) {
	var rows []tg.KeyboardButtonRow
	for _, p := range wmqueue.PendingWorkers() {
		msg += fmt.Sprintf("\n\n⚠️ Unauthorized worker %s (IP %s)", p.ID, p.IP)
		rows = append(rows, colabRow(
			colabButton("✅ Accept "+p.ID, "clb:a:"+p.ID),
			colabButton("❌ Reject", "clb:r:"+p.ID),
		))
	}
	for _, id := range wmqueue.ApprovedWorkers() {
		msg += "\n\n🔓 Secret शिवाय accept केलेला: " + id
		rows = append(rows, colabRow(colabButton("❌ Remove "+id, "clb:r:"+id)))
	}
	rows = append(rows, colabRow(colabButton("🔄 Refresh", "clb:s:")))
	return msg, &tg.ReplyInlineMarkup{Rows: rows}
}

func handleColabWorkerCb(ctx *ext.Context, u *ext.Update) error {
	user, q := u.EffectiveUser(), u.CallbackQuery
	if user == nil || q == nil || !isAdminUser(user.GetID()) {
		return dispatcher.EndGroups
	}
	_, _ = ctx.AnswerCallback(&tg.MessagesSetBotCallbackAnswerRequest{QueryID: q.QueryID})
	parts := strings.SplitN(string(q.Data), ":", 3)
	if len(parts) == 3 && (parts[1] == "a" || parts[1] == "r") {
		wmqueue.DecideWorker(parts[2], parts[1] == "a")
	}
	return cmdColabStatus(ctx, u)
}
