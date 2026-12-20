package commands

// AutoSync — source madhle EDIT ani DELETE destination madhe sync.
//
// Telegram "kay badalla" chi list det nahi, mhanun run chya shevti shevtche N copy zalele messages
// (default 200, AUTOSYNC_EDIT_WINDOW) source madhun parat ghetle jatat ani compare hotat:
//   - edit_date vadhla  => destination message cha text/caption EDIT (sarva replace rules + link rewrite lagun)
//   - message source madhe nahi (delete) => destination madhun pan delete (AUTOSYNC_SYNC_DELETES=0 ne band)
// Limits: media file badalli tar ti sync hot nahi (fakt text/caption). Window peksha junya messages tapasat nahit.
// Bot la destination madhe "Edit/Delete messages" admin right pahije.
import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/utils"

	"github.com/gotd/td/tg"
)

func asEditWindow() int {
	if n, err := strconv.Atoi(os.Getenv("AUTOSYNC_EDIT_WINDOW")); err == nil && n > 0 {
		if n > 2000 {
			n = 2000
		}
		return n
	}
	return 200
}

func asSyncDeletesOn() bool { return os.Getenv("AUTOSYNC_SYNC_DELETES") != "0" }

func asSyncEditsDeletes(ctx context.Context, holder *asClientHolder, t *db.AutoSyncTask, src, dst *asChat) (edited, deleted int, note string) {
	recent := db.AutoSyncMapRecent(t.ID, asEditWindow())
	if len(recent) == 0 {
		return
	}
	botAPI := asBotAPI()
	delOn := asSyncDeletesOn()
	denied := false

	for i := 0; i < len(recent) && ctx.Err() == nil && !denied; i += 100 {
		end := i + 100
		if end > len(recent) {
			end = len(recent)
		}
		chunk := recent[i:end]
		ids := make([]int, 0, len(chunk))
		byID := map[int]db.AutoSyncRecent{}
		for _, r := range chunk {
			ids = append(ids, r.Src)
			byID[r.Src] = r
		}
		res, err := utils.ExecuteWithFloodWait(ctx, func() (tg.MessagesMessagesClass, error) {
			return holder.Get().API().ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
				Channel: src.Input,
				ID:      bfIDs(ids),
			})
		})
		if err != nil {
			if asLog != nil {
				asLog.Warn("AutoSync edits: source fetch fail: " + err.Error())
			}
			return
		}
		var list []tg.MessageClass
		switch r := res.(type) {
		case *tg.MessagesChannelMessages:
			list = r.Messages
		case *tg.MessagesMessagesSlice:
			list = r.Messages
		case *tg.MessagesMessages:
			list = r.Messages
		}
		for _, mc := range list {
			if ctx.Err() != nil || denied {
				break
			}
			switch m := mc.(type) {
			case *tg.MessageEmpty:
				// source madhe delete zala
				r, ok := byID[m.ID]
				if !ok || !delOn {
					continue
				}
				_, derr := utils.ExecuteWithFloodWait(ctx, func() (*tg.MessagesAffectedMessages, error) {
					return botAPI.ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{
						Channel: dst.Input,
						ID:      []int{r.Dest},
					})
				})
				if derr != nil {
					up := strings.ToUpper(derr.Error())
					if strings.Contains(up, "CHAT_ADMIN_REQUIRED") || strings.Contains(up, "MESSAGE_DELETE_FORBIDDEN") {
						denied = true
						note = "🗑 Delete sync nahi zala: destination madhe bot la 'Delete Messages' admin right dya."
						break
					}
					continue
				}
				_ = db.AutoSyncMapPut(t.ID, m.ID, 0) // parat copy hou naye
				db.AutoSyncLinkPending(t.ID, m.ID, false)
				deleted++
			case *tg.Message:
				r, ok := byID[m.ID]
				if !ok || m.EditDate == 0 || m.EditDate <= r.EditDate {
					continue
				}
				text, ents, unres := asTransformText(t, m)
				if strings.TrimSpace(text) == "" || (m.Media != nil && len([]rune(text)) > 1024) {
					db.AutoSyncMapSetEdit(t.ID, m.ID, m.EditDate)
					continue
				}
				_, eerr := utils.ExecuteWithFloodWait(ctx, func() (tg.UpdatesClass, error) {
					return botAPI.MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{
						Peer:     dst.Peer,
						ID:       r.Dest,
						Message:  text,
						Entities: ents,
					})
				})
				if eerr != nil {
					up := strings.ToUpper(eerr.Error())
					if !strings.Contains(up, "MESSAGE_NOT_MODIFIED") {
						if strings.Contains(up, "CHAT_ADMIN_REQUIRED") || strings.Contains(up, "MESSAGE_AUTHOR_REQUIRED") {
							note = "✏️ Edit sync nahi zala: destination madhe bot la edit right nahi."
							denied = true
							break
						}
						continue // next run madhe parat try
					}
				} else {
					edited++
				}
				db.AutoSyncMapSetEdit(t.ID, m.ID, m.EditDate)
				if unres > 0 {
					db.AutoSyncLinkPending(t.ID, m.ID, true)
				}
				select {
				case <-time.After(700 * time.Millisecond):
				case <-ctx.Done():
				}
			}
		}
	}
	return
}
