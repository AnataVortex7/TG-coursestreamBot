package commands

// Web Admin Panel AutoSync wizard: account -> source/dest chats (dropdown), navin channel/group create
// (forum ON option sahit), Topics enable, ani caption/rule topic preview.

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/utils"

	"github.com/celestix/gotgproto"
	"github.com/gotd/td/tg"
)

type WebDialog struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Forum     bool   `json:"forum"`
	Broadcast bool   `json:"broadcast"`
	Admin     bool   `json:"admin"`
	CanPost   bool   `json:"can_post"`
	Username  string `json:"username"`
}

func webDialogFrom(c *asChat) WebDialog {
	return WebDialog{ID: c.ID, Title: c.Title, Forum: c.Forum, Broadcast: c.Broadcast, Admin: c.BotAdmin, CanPost: c.CanPost, Username: c.Username}
}

type webDlgEntry struct {
	at   time.Time
	list []WebDialog
}

var webDlgCache sync.Map // sessionKey -> *webDlgEntry
var webDlgLocks sync.Map // sessionKey -> *sync.Mutex (ek veli ek account sathi ekach heavy dialogs load)

// asListDialogsAll — asListDialogs sarkhach pan pagination ne (max paryant) — jast channels/groups asleli accounts sathi.
func asListDialogsAll(ctx context.Context, c *gotgproto.Client, max int) ([]*asChat, error) {
	var out []*asChat
	seen := map[int64]bool{}
	offDate, offID := 0, 0
	var offPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
	for page := 0; page < 8 && len(out) < max; page++ {
		od, oi, op := offDate, offID, offPeer
		res, err := utils.ExecuteWithFloodWait(ctx, func() (tg.MessagesDialogsClass, error) {
			return c.API().MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
				OffsetDate: od, OffsetID: oi, OffsetPeer: op, Limit: 100,
			})
		})
		if err != nil {
			if page == 0 {
				return nil, err
			}
			break
		}
		mod, ok := res.AsModified()
		if !ok {
			break
		}
		chans := map[int64]*tg.Channel{}
		chats := map[int64]bool{}
		for _, ch := range mod.GetChats() {
			switch cc := ch.(type) {
			case *tg.Channel:
				chans[cc.ID] = cc
				if !cc.Left && !seen[cc.ID] {
					seen[cc.ID] = true
					out = append(out, asFromChannel(cc))
				}
			case *tg.Chat:
				chats[cc.ID] = true
			}
		}
		dialogs := mod.GetDialogs()
		if len(dialogs) < 100 {
			break
		}
		// next page offset = last dialog cha top message
		last, ok := dialogs[len(dialogs)-1].(*tg.Dialog)
		if !ok {
			break
		}
		found := false
		for _, mc := range mod.GetMessages() {
			var id, date int
			var peer tg.PeerClass
			switch m := mc.(type) {
			case *tg.Message:
				id, date, peer = m.ID, m.Date, m.PeerID
			case *tg.MessageService:
				id, date, peer = m.ID, m.Date, m.PeerID
			default:
				continue
			}
			if id != last.TopMessage {
				continue
			}
			switch p := peer.(type) {
			case *tg.PeerChannel:
				if ch := chans[p.ChannelID]; ch != nil {
					offPeer = &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash}
					found = true
				}
			case *tg.PeerChat:
				offPeer = &tg.InputPeerChat{ChatID: p.ChatID}
				found = true
			case *tg.PeerUser:
				for _, uc := range mod.GetUsers() {
					if us, ok := uc.(*tg.User); ok && us.ID == p.UserID {
						offPeer = &tg.InputPeerUser{UserID: us.ID, AccessHash: us.AccessHash}
						found = true
					}
				}
			}
			if found {
				offDate, offID = date, id
				break
			}
		}
		if !found {
			break
		}
	}
	return out, nil
}

// WebListDialogs — selected userbot account che saglya channels/groups (dropdown sathi). 60 sec cache.
func WebListDialogs(sessionKey string, force bool) ([]WebDialog, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		sessionKey = "main"
	}
	lk, _ := webDlgLocks.LoadOrStore(sessionKey, &sync.Mutex{})
	mu := lk.(*sync.Mutex)
	started := time.Now()
	mu.Lock()
	defer mu.Unlock()
	if v, ok := webDlgCache.Load(sessionKey); ok {
		// cache fresh (kiva dusrya request ne nukatach load kela) — Telegram la parat call nahi
		if e := v.(*webDlgEntry); (!force && time.Since(e.at) < 60*time.Second) || e.at.After(started) {
			return e.list, nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cl, err := asClientForKey(ctx, sessionKey)
	if err != nil {
		return nil, errors.New("Ha userbot account chalu nahi / login nahi: " + err.Error())
	}
	chats, err := asListDialogsAll(ctx, cl, 600)
	if err != nil {
		return nil, err
	}
	list := make([]WebDialog, 0, len(chats))
	for _, c := range chats {
		list = append(list, webDialogFrom(c))
	}
	sort.SliceStable(list, func(i, j int) bool { return strings.ToLower(list[i].Title) < strings.ToLower(list[j].Title) })
	webDlgCache.Store(sessionKey, &webDlgEntry{at: time.Now(), list: list})
	return list, nil
}

// WebCreateChat — userbot account varun navin Channel/Group banvto (forum = Topics ON, fakt group sathi).
func WebCreateChat(sessionKey, title, kind string, forum, protect, hide, addBot bool, about string, plan *db.ChatAdminPlan) (*WebDialog, string, error) {
	title = strings.TrimSpace(title)
	if title == "" || len([]rune(title)) > 128 {
		return nil, "", errors.New("Title 1-128 characters madhe dya")
	}
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		sessionKey = "main"
	}
	isGroup := kind == "group"
	w := &ncWizard{
		sessionKey: sessionKey, sessionLbl: sessionKey, isGroup: isGroup,
		title: title, about: strings.TrimSpace(about),
		protect: protect, hide: hide && isGroup, addBot: addBot,
	}
	if plan != nil {
		cp := ncCleanPlan(*plan)
		w.plan = &cp
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	summary, chat, err := ncCreate(ctx, w)
	if err != nil {
		return nil, "", err
	}
	if forum && isGroup {
		cl, e := asClientForKey(ctx, sessionKey)
		if e == nil {
			_, e = utils.ExecuteWithFloodWait(ctx, func() (tg.UpdatesClass, error) {
				return cl.API().ChannelsToggleForum(ctx, &tg.ChannelsToggleForumRequest{Channel: chat.Input, Enabled: true})
			})
		}
		if e != nil {
			summary += "\n⚠️ Topics (Forum) ON zale nahit: " + e.Error()
		} else {
			chat.Forum = true
			summary += "\n📂 Topics (Forum) ON"
		}
	}
	webDlgCache.Delete(sessionKey)
	d := webDialogFrom(chat)
	return &d, summary, nil
}

// WebEnableForum — existing supergroup madhe Topics (Forum) ON.
func WebEnableForum(sessionKey string, chatID int64) error {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		sessionKey = "main"
	}
	if chatID > 0 {
		chatID = -1000000000000 - chatID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cl, err := asClientForKey(ctx, sessionKey)
	if err != nil {
		return errors.New("Userbot account chalu nahi: " + err.Error())
	}
	chat, err := asResolveChat(ctx, cl, chatID)
	if err != nil {
		return err
	}
	if chat.Broadcast {
		return errors.New("Channel var Topics nasatat — fakt Group (supergroup) madhe")
	}
	if chat.Forum {
		return nil
	}
	if _, err = utils.ExecuteWithFloodWait(ctx, func() (tg.UpdatesClass, error) {
		return cl.API().ChannelsToggleForum(ctx, &tg.ChannelsToggleForumRequest{Channel: chat.Input, Enabled: true})
	}); err != nil {
		return errors.New("Topics ON zale nahit (account admin ahe ka?): " + err.Error())
	}
	webDlgCache.Delete(sessionKey)
	return nil
}

// WebTopicPreview — dilelya caption sathi kontya naavacha topic banel te dakhvto (rules > caption word).
func WebTopicPreview(caption, field string, words int, rules []db.TopicRule) (title, via string) {
	if len(rules) > 0 {
		if t, k := asMatchTopicRule(caption, cleanTopicRules(rules)); k != "" {
			return t, "manual rule"
		}
	}
	if strings.TrimSpace(field) != "" {
		if t, k := asExtractCaptionTopic(caption, field, words); k != "" {
			return t, "caption word \"" + strings.TrimSpace(field) + "\""
		}
	}
	return "", ""
}
