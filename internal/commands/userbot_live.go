// internal/commands/userbot_live.go
//
// Userbot accounts chya list madhe fakt chalu (active) sessions. Telegram var
// terminate/revoke zalela session tapasun DB madhun delete hoto.
package commands

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"EverythingSuckz/fsb/internal/db"

	"github.com/celestix/gotgproto"
	"github.com/celestix/gotgproto/sessionMaker"
	"github.com/gotd/td/tg"
)

const (
	ubCheckTimeout = 12 * time.Second
	ubAliveFor     = 60 * time.Second // ekdach tapaslela jivant session 1 minit parat tapasaycha nahi
)

var ubAliveAt sync.Map // key -> time.Time

// liveUserbotSessions — sagle saved sessions, pan revoked/expired vagalun.
// Network error / timeout asel tar session list madhe RAHTO (delete nahi).
func liveUserbotSessions() ([]db.UserBotSessionDoc, error) {
	docs, err := db.GetAllUserBotSessions()
	if err != nil {
		return nil, err
	}
	dead := make([]bool, len(docs))
	var wg sync.WaitGroup
	for i, d := range docs {
		if d.Session == "" {
			dead[i] = true
			continue
		}
		if t, ok := ubAliveAt.Load(d.Key); ok && time.Since(t.(time.Time)) < ubAliveFor {
			continue
		}
		wg.Add(1)
		go func(i int, key string) {
			defer wg.Done()
			done := make(chan bool, 1)
			go func() { done <- userbotSessionDead(key) }()
			select {
			case dead[i] = <-done:
			case <-time.After(ubCheckTimeout):
			}
		}(i, d.Key)
	}
	wg.Wait()
	out := make([]db.UserBotSessionDoc, 0, len(docs))
	for i, d := range docs {
		if !dead[i] {
			out = append(out, d)
		}
	}
	return out, nil
}

// userbotSessionDead — true fakt Telegram ne session marla asel tar (tevhach delete).
func userbotSessionDead(key string) bool {
	var client *gotgproto.Client
	var err error
	switch {
	case strings.HasPrefix(key, "user_"):
		id, perr := strconv.ParseInt(strings.TrimPrefix(key, "user_"), 10, 64)
		if perr != nil || id == 0 {
			return false
		}
		client, err = userbotClientByOwner(id)
	case key == db.SystemUserbotKey():
		if GetLiveUserbotClient != nil {
			client = GetLiveUserbotClient()
		}
	default:
		return false // dusrya server cha key: haat lavaycha nahi (AUTH_KEY_DUPLICATED)
	}
	if err == nil {
		if client == nil {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), ubCheckTimeout)
		defer cancel()
		// Auth lagnara call — HelpGetNearestDC revoked session var pan chalto.
		_, err = client.API().UsersGetUsers(ctx, []tg.InputUserClass{&tg.InputUserSelf{}})
	}
	if err == nil {
		ubAliveAt.Store(key, time.Now())
		return false
	}
	if !asIsDeadSessErr(err) {
		return false
	}
	ubAliveAt.Delete(key)
	asDeleteSession(key)
	return true
}

// userbotClientByOwner — tyach owner cha cached client, nasel tar DB session madhun.
// (GetUserbotClientForUser admin sathi system client deto, mhanun ithe vaparla nahi.)
func userbotClientByOwner(id int64) (*gotgproto.Client, error) {
	lk, _ := userbotConnLocks.LoadOrStore(id, &sync.Mutex{})
	mu := lk.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()

	userbotClientsMu.Lock()
	c := userbotClients[id]
	userbotClientsMu.Unlock()
	if c != nil {
		return c, nil
	}
	doc, err := db.GetUserBotSessionDocForUser(id)
	if err != nil || doc == nil || doc.Session == "" {
		return nil, err
	}
	apiID, apiHash := db.SessionAPICreds(doc.Session)
	c, err = gotgproto.NewClient(apiID, apiHash, gotgproto.ClientTypePhone(""), &gotgproto.ClientOpts{
		Session:          sessionMaker.PyrogramSession(doc.Session),
		DisableCopyright: true,
		NoAutoAuth:       true,
	})
	if err != nil {
		return nil, err
	}
	userbotClientsMu.Lock()
	userbotClients[id] = c
	userbotClientsMu.Unlock()
	return c, nil
}

// LiveUserbotAccount represents one active, connected Telegram userbot session
// (either the System Userbot or a per-user saved userbot session from MongoDB).
type LiveUserbotAccount struct {
	Key    string
	Label  string
	UserID int64
	Client *gotgproto.Client
}

func formatUserbotLabel(prefix string, c *gotgproto.Client, doc *db.UserBotSessionDoc) string {
	if c != nil && c.Self != nil {
		if u := strings.TrimSpace(c.Self.Username); u != "" {
			return prefix + " (@" + u + ")"
		}
		if fn := strings.TrimSpace(c.Self.FirstName); fn != "" {
			return prefix + " (" + fn + ")"
		}
	}
	if doc != nil {
		if u := strings.TrimSpace(doc.Username); u != "" {
			return prefix + " (@" + u + ")"
		}
		if fn := strings.TrimSpace(doc.FirstName); fn != "" {
			return prefix + " (" + fn + ")"
		}
		if ph := strings.TrimSpace(doc.Phone); ph != "" {
			return prefix + " (" + ph + ")"
		}
	}
	return prefix
}

// GetAllLiveUserbotClients returns every active userbot session available in this
// server (System Userbot + all per-user saved userbot sessions), deduplicated by
// Telegram UserID and reusing cached clients to avoid AUTH_KEY_DUPLICATED.
func GetAllLiveUserbotClients() []LiveUserbotAccount {
	var out []LiveUserbotAccount
	seenUID := make(map[int64]bool)

	// 1. System userbot first (already connected in memory)
	if GetLiveUserbotClient != nil {
		if sysClient := GetLiveUserbotClient(); sysClient != nil {
			var uid int64
			if sysClient.Self != nil {
				uid = sysClient.Self.ID
			}
			if uid != 0 {
				seenUID[uid] = true
			}
			out = append(out, LiveUserbotAccount{
				Key:    db.SystemUserbotKey(),
				Label:  formatUserbotLabel("System Userbot", sysClient, nil),
				UserID: uid,
				Client: sysClient,
			})
		}
	}

	// 2. All other live saved userbot sessions from MongoDB
	if db.Database == nil {
		return out
	}
	docs, err := liveUserbotSessions()
	if err != nil {
		return out
	}
	for i := range docs {
		d := docs[i]
		if d.Key == db.SystemUserbotKey() || !strings.HasPrefix(d.Key, "user_") {
			continue
		}
		ownerID, perr := strconv.ParseInt(strings.TrimPrefix(d.Key, "user_"), 10, 64)
		if perr != nil || ownerID == 0 {
			continue
		}
		cl, cerr := userbotClientByOwner(ownerID)
		if cerr != nil || cl == nil {
			continue
		}
		var uid int64
		if cl.Self != nil {
			uid = cl.Self.ID
		} else {
			uid = d.UserID
		}
		if uid != 0 && seenUID[uid] {
			continue
		}
		if uid != 0 {
			seenUID[uid] = true
		}
		out = append(out, LiveUserbotAccount{
			Key:    d.Key,
			Label:  formatUserbotLabel("Userbot", cl, &d),
			UserID: uid,
			Client: cl,
		})
	}
	return out
}

// CountSavedUserbotSessions returns the number of active/saved userbot sessions
// without making slow Telegram network pings (safe for fast UI list loads).
func CountSavedUserbotSessions() int {
	count := 0
	if GetLiveUserbotClient != nil && GetLiveUserbotClient() != nil {
		count++
	}
	if db.Database == nil {
		return count
	}
	docs, err := db.GetAllUserBotSessions()
	if err != nil {
		return count
	}
	for _, d := range docs {
		if d.Session == "" || d.Key == db.SystemUserbotKey() {
			continue
		}
		if strings.HasPrefix(d.Key, "user_") {
			count++
		}
	}
	return count
}
