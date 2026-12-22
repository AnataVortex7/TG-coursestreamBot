package commands

// Web Admin Panel AutoSync wizard: account -> source/dest chats (dropdown), navin channel/group create
// (forum ON option sahit), Topics enable, ani caption/rule topic preview.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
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

const (
	webDlgCacheTTL     = 5 * time.Minute
	webDlgFetchTimeout = 25 * time.Second // Koyeb/Cloudflare 60s gateway timeout chya aatach clean JSON return
)

var webDlgCache sync.Map // sessionKey -> *webDlgEntry

// asWebClientForKey — Web Admin Panel wizard sathi fast, non-destructive userbot client lookup.
// Active AutoSync download chalu astana ping timeout mule client Stop/drop karat nahi
// (nahitar chalnara download tutato ani HTTP request Koyeb 60s gateway timeout var 502/504 deto).
func asWebClientForKey(ctx context.Context, key string) (*gotgproto.Client, error) {
	if strings.HasPrefix(key, "user_") {
		id, err := strconv.ParseInt(strings.TrimPrefix(key, "user_"), 10, 64)
		if err != nil || id == 0 {
			return nil, errors.New("invalid userbot session key: " + key)
		}
		userbotClientsMu.Lock()
		c := userbotClients[id]
		userbotClientsMu.Unlock()
		if c != nil {
			return c, nil
		}
		type connRes struct {
			c   *gotgproto.Client
			err error
		}
		ch := make(chan connRes, 1)
		go func() {
			defer recoverGo()
			cl, e := userbotClientByOwner(id)
			ch <- connRes{c: cl, err: e}
		}()
		select {
		case r := <-ch:
			if r.err != nil {
				return nil, r.err
			}
			if r.c == nil {
				return nil, errors.New("userbot session DB madhe sapadla nahi")
			}
			return r.c, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if GetLiveUserbotClient != nil {
		if c := GetLiveUserbotClient(); c != nil {
			return c, nil
		}
	}
	if GetUserbotClient != nil {
		if c := GetUserbotClient(); c != nil {
			return c, nil
		}
	}
	return asClientForKey(ctx, key)
}

// asListDialogsAll — asListDialogs sarkhach pan pagination ne (max paryant) — jast channels/groups asleli accounts sathi.
func asListDialogsAll(ctx context.Context, c *gotgproto.Client, max int) ([]*asChat, error) {
	var out []*asChat
	seen := map[int64]bool{}
	offDate, offID := 0, 0
	var offPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
	for page := 0; page < 8 && len(out) < max; page++ {
		if ctx.Err() != nil {
			if page == 0 {
				return nil, ctx.Err()
			}
			break
		}
		if page > 0 {
			if dl, ok := ctx.Deadline(); ok && time.Until(dl) < 3*time.Second {
				break
			}
		}
		od, oi, op := offDate, offID, offPeer
		pageCtx := ctx
		var pageCancel context.CancelFunc
		if page > 0 {
			pageCtx, pageCancel = context.WithTimeout(ctx, 8*time.Second)
		}
		res, err := utils.ExecuteWithFloodWait(pageCtx, func() (tg.MessagesDialogsClass, error) {
			return c.API().MessagesGetDialogs(pageCtx, &tg.MessagesGetDialogsRequest{
				OffsetDate: od, OffsetID: oi, OffsetPeer: op, Limit: 100,
			})
		})
		if pageCancel != nil {
			pageCancel()
		}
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

// WebListDialogs — selected userbot account che saglya channels/groups (dropdown sathi). 5 min cache.
func WebListDialogs(sessionKey string, force bool) ([]WebDialog, error) {
	return WebListDialogsCtx(context.Background(), sessionKey, force)
}

// WebListDialogsCtx — request-scoped context sah dialog fetch (Koyeb 60s timeout chya aatach clean response).
func WebListDialogsCtx(reqCtx context.Context, sessionKey string, force bool) ([]WebDialog, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		sessionKey = "main"
	}
	var stale *webDlgEntry
	if v, ok := webDlgCache.Load(sessionKey); ok {
		stale = v.(*webDlgEntry)
		if !force && time.Since(stale.at) < webDlgCacheTTL {
			return stale.list, nil
		}
	}
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(reqCtx, webDlgFetchTimeout)
	defer cancel()

	if sessionKey == "bot" {
		chats := botAdminChats(ctx, nil)
		if len(chats) == 0 && stale != nil && len(stale.list) > 0 && ctx.Err() != nil {
			return stale.list, nil
		}
		list := make([]WebDialog, 0, len(chats))
		for _, c := range chats {
			list = append(list, webDialogFrom(c))
		}
		sort.SliceStable(list, func(i, j int) bool { return strings.ToLower(list[i].Title) < strings.ToLower(list[j].Title) })
		webDlgCache.Store("bot", &webDlgEntry{at: time.Now(), list: list})
		return list, nil
	}

	cl, err := asWebClientForKey(ctx, sessionKey)
	if err != nil {
		if stale != nil && len(stale.list) > 0 {
			return stale.list, nil
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("Userbot account busy/slow aahe (AutoSync download chalu asu shakte). Thodya velane 🔄 Reload list click kara kiva Chat ID manually taka.")
		}
		return nil, errors.New("Ha userbot account chalu nahi / login nahi: " + err.Error())
	}

	chats, err := asListDialogsAll(ctx, cl, 600)
	// Fakt genuine closed-engine error asel tar ekda revive try kara (timeout var active client drop karat nahi!)
	if err != nil && isTransientConnErr(err) && ctx.Err() == nil {
		if strings.HasPrefix(sessionKey, "user_") {
			if id, perr := strconv.ParseInt(strings.TrimPrefix(sessionKey, "user_"), 10, 64); perr == nil && id != 0 {
				dropUserbotClient(id)
			}
		}
		if cl2, rerr := asWebClientForKey(ctx, sessionKey); rerr == nil && cl2 != nil {
			chats, err = asListDialogsAll(ctx, cl2, 600)
		}
	}
	if err != nil {
		if stale != nil && len(stale.list) > 0 {
			return stale.list, nil
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("Telegram dialogs load hotana timeout zala (ya account var AutoSync download chalu aslyamule connection busy asu shakte). Thodya velane 🔄 Reload list click kara kiva Chat ID manually taka.")
		}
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
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	summary, chat, err := ncCreate(ctx, w)
	if err != nil {
		return nil, "", err
	}
	if forum && isGroup {
		cl, e := asWebClientForKey(ctx, sessionKey)
		if e == nil {
			_, e = cl.API().ChannelsToggleForum(ctx, &tg.ChannelsToggleForumRequest{Channel: chat.Input, Enabled: true})
		}
		if e != nil {
			summary += "\n⚠️ Topics (Forum) ON zale nahit: " + e.Error()
		} else {
			chat.Forum = true
			summary += "\n📂 Topics (Forum) ON"
		}
	}
	webDlgCache.Delete(sessionKey)
	webDlgCache.Delete("bot")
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
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	cl, err := asWebClientForKey(ctx, sessionKey)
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
	if _, err = cl.API().ChannelsToggleForum(ctx, &tg.ChannelsToggleForumRequest{Channel: chat.Input, Enabled: true}); err != nil {
		return errors.New("Topics ON zale nahit (account admin ahe ka?): " + err.Error())
	}
	webDlgCache.Delete(sessionKey)
	webDlgCache.Delete("bot")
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

// ── Lightweight Source Channel/Group Preview (Zero media download, ~0% CPU/RAM) ──

type WebPreviewMsg struct {
	ID       int    `json:"id"`
	Date     string `json:"date"`
	Type     string `json:"type"`
	FileName string `json:"file_name,omitempty"`
	Size     string `json:"size,omitempty"`
	Duration string `json:"duration,omitempty"`
	Text     string `json:"text,omitempty"`
	FullText string `json:"full_text,omitempty"` // caption tester sathi (max 800 runes)
}

type WebChatPreview struct {
	ID         int64           `json:"id"`
	Title      string          `json:"title"`
	Username   string          `json:"username,omitempty"`
	Broadcast  bool            `json:"broadcast"`
	Forum      bool            `json:"forum"`
	TotalCount int             `json:"total_count"`
	Topics     []string        `json:"topics,omitempty"`
	Messages   []WebPreviewMsg `json:"messages"`
	Cached     bool            `json:"cached"`
}

type webPreviewEntry struct {
	at   time.Time
	data *WebChatPreview
}

var (
	webPreviewMu    sync.Mutex
	webPreviewCache = map[string]*webPreviewEntry{}
)

func fmtPreviewBytes(b int64) string {
	if b <= 0 {
		return ""
	}
	const kb, mb, gb = 1024, 1024 * 1024, 1024 * 1024 * 1024
	switch {
	case b >= gb:
		return fmt.Sprintf("%.2f GB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(mb))
	case b >= kb:
		return fmt.Sprintf("%.0f KB", float64(b)/float64(kb))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func fmtPreviewDur(sec float64) string {
	s := int(sec + 0.5)
	if s <= 0 {
		return ""
	}
	h := s / 3600
	m := (s % 3600) / 60
	r := s % 60
	if h > 0 {
		return fmt.Sprintf("%dh %02dm", h, m)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %02ds", m, r)
	}
	return fmt.Sprintf("%ds", r)
}

func truncRunes(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// WebPreviewChat — selected source channel/group madhil latest messages cha lightweight metadata preview.
// Kuthlahi media/photo/video download hot nahi — fakt 1 chhota MTProto history RPC (<10 KB RAM, ~0% CPU).
func WebPreviewChat(reqCtx context.Context, sessionKey string, chatID int64, limit int, force bool) (*WebChatPreview, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		sessionKey = "main"
	}
	if sessionKey == "bot" {
		return nil, errors.New("Main Bot Telegram API madhun chat history vachu shakat nahi — Source Userbot account select kara.")
	}
	if chatID == 0 {
		return nil, errors.New("chat_id dya")
	}
	if chatID > 0 {
		chatID = -1000000000000 - chatID
	}
	if limit < 5 {
		limit = 12
	}
	if limit > 20 {
		limit = 20
	}

	cacheKey := fmt.Sprintf("%s:%d:%d", sessionKey, chatID, limit)
	webPreviewMu.Lock()
	ent := webPreviewCache[cacheKey]
	if !force && ent != nil && time.Since(ent.at) < 2*time.Minute {
		cp := *ent.data
		cp.Cached = true
		webPreviewMu.Unlock()
		return &cp, nil
	}
	webPreviewMu.Unlock()

	if reqCtx == nil {
		reqCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(reqCtx, 15*time.Second)
	defer cancel()

	cl, err := asWebClientForKey(ctx, sessionKey)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("Userbot account busy/slow aahe — thodya velane punha try kara.")
		}
		return nil, errors.New("Userbot account chalu nahi: " + err.Error())
	}

	chat, err := asResolveChat(ctx, cl, chatID)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("Chat resolve timeout (download chalu aslyamule connection busy asu shakte).")
		}
		return nil, err
	}

	res, err := cl.API().MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
		Peer:  chat.Peer,
		Limit: limit,
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("Preview fetch timeout — thodya velane punha try kara.")
		}
		return nil, err
	}

	var rawMsgs []tg.MessageClass
	totalCount := 0
	switch r := res.(type) {
	case *tg.MessagesChannelMessages:
		rawMsgs = r.Messages
		totalCount = r.Count
	case *tg.MessagesMessagesSlice:
		rawMsgs = r.Messages
		totalCount = r.Count
	case *tg.MessagesMessages:
		rawMsgs = r.Messages
		totalCount = len(r.Messages)
	}

	ist := time.FixedZone("IST", 5*3600+30*60)
	msgs := make([]WebPreviewMsg, 0, len(rawMsgs))
	for _, mc := range rawMsgs {
		m, ok := mc.(*tg.Message)
		if !ok {
			continue
		}
		pm := WebPreviewMsg{
			ID:       m.ID,
			Date:     time.Unix(int64(m.Date), 0).In(ist).Format("02 Jan 15:04"),
			Type:     "📝 Text",
			Text:     truncRunes(m.Message, 280),
			FullText: truncRunes(m.Message, 800),
		}
		if m.Media != nil {
			switch md := m.Media.(type) {
			case *tg.MessageMediaPhoto:
				pm.Type = "🖼️ Photo"
			case *tg.MessageMediaWebPage:
				pm.Type = "🔗 Link"
			case *tg.MessageMediaPoll:
				pm.Type = "📊 Poll"
			case *tg.MessageMediaDocument:
				pm.Type = "📎 File"
				if d, ok := md.Document.AsNotEmpty(); ok {
					pm.Size = fmtPreviewBytes(d.Size)
					mime := strings.ToLower(d.MimeType)
					if strings.Contains(mime, "pdf") {
						pm.Type = "📄 PDF"
					} else if strings.HasPrefix(mime, "video/") {
						pm.Type = "🎬 Video"
					} else if strings.HasPrefix(mime, "audio/") {
						pm.Type = "🎵 Audio"
					}
					for _, a := range d.Attributes {
						switch at := a.(type) {
						case *tg.DocumentAttributeFilename:
							if at.FileName != "" {
								pm.FileName = truncRunes(at.FileName, 90)
							}
						case *tg.DocumentAttributeVideo:
							pm.Type = "🎬 Video"
							if pm.Duration == "" {
								pm.Duration = fmtPreviewDur(at.Duration)
							}
						case *tg.DocumentAttributeAudio:
							if at.Voice {
								pm.Type = "🎤 Voice"
							} else {
								pm.Type = "🎵 Audio"
							}
							if pm.Duration == "" {
								pm.Duration = fmtPreviewDur(float64(at.Duration))
							}
						}
					}
				}
			default:
				pm.Type = "📎 Media"
			}
		}
		msgs = append(msgs, pm)
	}

	var topics []string
	if chat.Forum {
		tctx, tcancel := context.WithTimeout(ctx, 4*time.Second)
		if tres, terr := cl.API().MessagesGetForumTopics(tctx, &tg.MessagesGetForumTopicsRequest{
			Peer:  chat.Peer,
			Limit: 15,
		}); terr == nil && tres != nil {
			for _, tc := range tres.Topics {
				if ft, ok := tc.(*tg.ForumTopic); ok && strings.TrimSpace(ft.Title) != "" {
					topics = append(topics, ft.Title)
				}
			}
		}
		tcancel()
	}

	out := &WebChatPreview{
		ID:         chat.ID,
		Title:      chat.Title,
		Username:   chat.Username,
		Broadcast:  chat.Broadcast,
		Forum:      chat.Forum,
		TotalCount: totalCount,
		Topics:     topics,
		Messages:   msgs,
		Cached:     false,
	}

	webPreviewMu.Lock()
	if len(webPreviewCache) >= 30 {
		// RAM bounded thevnyasathi old entries clear
		now := time.Now()
		for k, v := range webPreviewCache {
			if now.Sub(v.at) >= 2*time.Minute {
				delete(webPreviewCache, k)
			}
		}
		if len(webPreviewCache) >= 30 {
			webPreviewCache = map[string]*webPreviewEntry{}
		}
	}
	webPreviewCache[cacheKey] = &webPreviewEntry{at: time.Now(), data: out}
	webPreviewMu.Unlock()

	return out, nil
}
