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
