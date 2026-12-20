package commands

// AutoSync — source madhle PINNED messages destination madhe pan pin (ani unpin zale tar unpin).
//
// Kasa: run chya shevti source madhle sadhya pinned message IDs (MessagesSearch + Pinned filter) ghetle jatat.
// Je message already destination madhe copy zalet (map madhe dest id ahe) tyanna BOT dest madhe pin karto
// (silent). Je ajun copy zale nahit te pudhchya run madhe pin hotil. Source madhe unpin zala tar dest madhe pan.
// Bot la destination madhe "Pin Messages" admin right pahije.
import (
	"context"
	"fmt"
	"sort"
	"strings"

	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/utils"

	"github.com/gotd/td/tg"
	"go.mongodb.org/mongo-driver/bson"
)

func asSourcePinned(ctx context.Context, api *tg.Client, src *asChat) ([]int, error) {
	res, err := utils.ExecuteWithFloodWait(ctx, func() (tg.MessagesMessagesClass, error) {
		return api.MessagesSearch(ctx, &tg.MessagesSearchRequest{
			Peer:   src.Peer,
			Q:      "",
			Filter: &tg.InputMessagesFilterPinned{},
			Limit:  100,
		})
	})
	if err != nil {
		return nil, err
	}
	var msgs []tg.MessageClass
	switch r := res.(type) {
	case *tg.MessagesChannelMessages:
		msgs = r.Messages
	case *tg.MessagesMessagesSlice:
		msgs = r.Messages
	case *tg.MessagesMessages:
		msgs = r.Messages
	}
	var ids []int
	for _, mc := range msgs {
		if m, ok := mc.(*tg.Message); ok && m.Pinned {
			ids = append(ids, m.ID)
		}
	}
	sort.Ints(ids) // oldest -> newest: sarvat navin shevti pin hoto (varti disto)
	return ids, nil
}

// asSyncPins — (pinned, unpinned, note). note = rikama nasel tar status madhe dakhvaycha warning.
func asSyncPins(ctx context.Context, holder *asClientHolder, t *db.AutoSyncTask, src, dst *asChat) (pinned, unpinned int, note string) {
	cur, err := asSourcePinned(ctx, holder.Get().API(), src)
	if err != nil {
		if asLog != nil {
			asLog.Warn("AutoSync pins: source pinned fetch fail: " + err.Error())
		}
		return 0, 0, ""
	}
	task := t
	if nt, e := db.GetAutoSyncTask(t.ID); e == nil && nt != nil {
		task = nt
	}
	prev := map[int]bool{}
	for _, id := range task.PinnedSrc {
		prev[id] = true
	}
	curSet := map[int]bool{}
	for _, id := range cur {
		curSet[id] = true
	}

	var keep []int // dest madhe pinned asleli (source id)
	botAPI := asBotAPI()
	denied := false

	// 1) navin pin (ascending)
	for _, sid := range cur {
		if prev[sid] {
			keep = append(keep, sid)
			continue
		}
		did, ok := db.AutoSyncMapGet(t.ID, sid)
		if !ok || did <= 0 {
			continue // ajun dest madhe copy zala nahi — next run
		}
		_, perr := utils.ExecuteWithFloodWait(ctx, func() (tg.UpdatesClass, error) {
			return botAPI.MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{
				Silent: true,
				Peer:   dst.Peer,
				ID:     did,
			})
		})
		if perr != nil {
			up := strings.ToUpper(perr.Error())
			if strings.Contains(up, "CHAT_ADMIN_REQUIRED") || strings.Contains(up, "RIGHT_FORBIDDEN") || strings.Contains(up, "CHAT_NOT_MODIFIED") {
				if !strings.Contains(up, "CHAT_NOT_MODIFIED") {
					denied = true
					break
				}
				keep = append(keep, sid) // already pinned
				continue
			}
			if asLog != nil {
				asLog.Warn(fmt.Sprintf("AutoSync pins: msg %d pin fail: %v", sid, perr))
			}
			continue
		}
		keep = append(keep, sid)
		pinned++
	}
	if denied {
		return pinned, unpinned, "📌 Pin sync nahi zala: destination madhe bot la 'Pin Messages' admin right dya."
	}

	// 2) source madhe unpin zalele — destination madhe pan unpin
	for sid := range prev {
		if curSet[sid] {
			continue
		}
		if did, ok := db.AutoSyncMapGet(t.ID, sid); ok && did > 0 {
			_, uerr := utils.ExecuteWithFloodWait(ctx, func() (tg.UpdatesClass, error) {
				return botAPI.MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{
					Unpin: true,
					Peer:  dst.Peer,
					ID:    did,
				})
			})
			if uerr == nil {
				unpinned++
			}
		}
	}

	_ = db.SetAutoSyncFields(t.ID, bson.M{"pinned_src": keep})
	return pinned, unpinned, ""
}
