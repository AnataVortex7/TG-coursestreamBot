// internal/commands/bot_chats.go
//
// "Jithe bot admin/owner ahe" ase sagle channels/groups cha yadi (AutoSync destination select sathi) + /addchat, /botchats.
//
// Bot swatachya chats chi yadi Telegram kadun ghevu shakat nahi. Mhanun candidates:
//   registry (bot_chats) + courses + LOG_CHANNEL + AutoSync tasks + (jar dila) userbot dialogs
// jama karun pratyek BOT kadun live verify kele jatat (bot admin/owner asel tarach list madhe).
// Jya chat madhe fakt bot owner ahe ani kuthe record nahi — te ek vela ID takun (/addchat kiva wizard madhe ID) registry madhe jaate,
// pudhe kayam list madhe distat.
package commands

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/db"

	"github.com/celestix/gotgproto/dispatcher"
	"github.com/celestix/gotgproto/dispatcher/handlers"
	"github.com/celestix/gotgproto/ext"
)

func normChatID(v int64) int64 {
	if v > 0 {
		return -1000000000000 - v
	}
	return v
}

// botAdminChats — verified list: jithe bot admin/owner ahe. extra = anakhi candidate IDs (e.g. userbot dialogs).
func botAdminChats(ctx context.Context, extra []int64) []*asChat {
	cand := map[int64]bool{}
	add := func(id int64) {
		if id != 0 {
			cand[normChatID(id)] = true
		}
	}
	for _, bc := range db.BotChatList() {
		add(bc.ChatID)
	}
	if courses, err := db.ListAllCourses(); err == nil {
		for _, c := range courses {
			add(c.ChannelID)
		}
	}
	add(config.ValueOf.LogChannelID)
	if tasks, err := db.ListAutoSyncTasks(); err == nil {
		for _, t := range tasks {
			add(t.SourceChat)
			add(t.DestChat)
		}
	}
	for _, id := range extra {
		add(id)
	}

	ids := make([]int64, 0, len(cand))
	for id := range cand {
		if id < -1000000000000 { // fakt channels/supergroups
			ids = append(ids, id)
		}
	}

	var mu sync.Mutex
	var out []*asChat
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		sem <- struct{}{}
		go func(id int64) {
			defer wg.Done()
			defer func() { <-sem }()
			cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			ch, err := asResolveViaBot(cctx, id)
			if err != nil || ch == nil || !ch.BotAdmin {
				return
			}
			mu.Lock()
			out = append(out, ch)
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title) })
	return out
}

// ─── /addchat <chat_id> ──────────────────────────────────────────────────────

func cmdAddChat(ctx *ext.Context, u *ext.Update) error {
	args := strings.Fields(u.EffectiveMessage.Text)
	if len(args) < 2 {
		reply(ctx, u, "Use: /addchat <chat_id>\n\nBot jithe admin/owner ahe tya channel/group cha ID (-100... kiva t.me/c/ cha positive number).\nEk vela add kela ki to AutoSync destination list madhe kayam distoy.")
		return dispatcher.EndGroups
	}
	v, err := strconv.ParseInt(args[1], 10, 64)
	if err != nil || v == 0 {
		reply(ctx, u, "❌ Valid Chat ID dya.")
		return dispatcher.EndGroups
	}
	cctx, cancel := context.WithTimeout(asBaseCtx(), 30*time.Second)
	defer cancel()
	ch, rerr := asResolveViaBot(cctx, normChatID(v))
	if rerr != nil {
		reply(ctx, u, "❌ "+rerr.Error())
		return dispatcher.EndGroups
	}
	if !ch.BotAdmin {
		reply(ctx, u, fmt.Sprintf("⚠️ Bot ya chat madhe admin nahi: %s (%d). Adhi bot la admin kara.", ch.Title, ch.ID))
		return dispatcher.EndGroups
	}
	db.BotChatPut(ch.ID, ch.Title)
	reply(ctx, u, fmt.Sprintf("✅ Add kela: %s (%d)", ch.Title, ch.ID))
	return dispatcher.EndGroups
}

// ─── /botchats ───────────────────────────────────────────────────────────────

func cmdBotChats(ctx *ext.Context, u *ext.Update) error {
	reply(ctx, u, "⏳ Bot jithe admin ahe te chats shodhat ahe...")
	cctx, cancel := context.WithTimeout(asBaseCtx(), 2*time.Minute)
	defer cancel()
	list := botAdminChats(cctx, nil)
	if len(list) == 0 {
		reply(ctx, u, "Ekahi chat sapadla nahi.\n\n/addchat <chat_id> ne bot jithe admin/owner ahe te add kara.")
		return dispatcher.EndGroups
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🤝 Bot admin/owner ahe te chats (%d):\n\n", len(list)))
	for i, c := range list {
		sb.WriteString(asChatLine(i+1, c) + "\n")
	}
	reply(ctx, u, sb.String())
	return dispatcher.EndGroups
}

func init() {
	registerCmd(menuCmd{key: "botchats", label: "🤝 Bot Admin Chats", kind: kindView, fn: adminOnly(cmdBotChatsUI)})
	registerCmd(menuCmd{key: "addchat", label: "➕ Add Bot Chat (ID)", kind: kindFlow, fn: adminOnly(cmdAddChat), steps: []cmdStep{
		inputStep("➕ Bot jithe admin/owner ahe tya chat cha ID pathva (-100... kiva t.me/c/ cha number)"),
	}})
}

// LoadBotChats — commands.Load() reflect ne auto call karto.
func (m *command) LoadBotChats(d dispatcher.Dispatcher) {
	d.AddHandler(handlers.NewCommand("addchat", adminOnly(cmdAddChat)))
	d.AddHandler(handlers.NewCommand("botchats", adminOnly(cmdBotChatsUI)))
}
