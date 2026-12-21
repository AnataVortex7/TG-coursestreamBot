package commands

// Navin (kiva existing) channel/group madhe main bot + worker bots + extra users/bots la admin banvto —
// permissions sahit (default: sarve, "Add New Admins" sodun; custom pan deta yeto).

import (
	"context"
	"fmt"
	"strings"
	"time"

	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/utils"

	"github.com/gotd/td/tg"
)

// WorkerBotInfo — worker bot (MultiTokens pool) cha id + username. run.go wire karto (bot package import cycle mhanun).
type WorkerBotInfo struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

var WorkerBotsList func() []WorkerBotInfo

func ncWorkerBots() []WorkerBotInfo {
	if WorkerBotsList == nil {
		return nil
	}
	var out []WorkerBotInfo
	for _, w := range WorkerBotsList() {
		if MainBotClient != nil && MainBotClient.Self != nil && w.ID == MainBotClient.Self.ID {
			continue // main bot vegla handle hoto
		}
		if w.Username == "" {
			continue
		}
		out = append(out, w)
	}
	return out
}

func ncRights(p db.ChatAdminPerms) tg.ChatAdminRights {
	return tg.ChatAdminRights{
		ChangeInfo:     p.ChangeInfo,
		PostMessages:   p.PostMessages,
		EditMessages:   p.EditMessages,
		DeleteMessages: p.DeleteMessages,
		BanUsers:       p.BanUsers,
		InviteUsers:    p.InviteUsers,
		PinMessages:    p.PinMessages,
		ManageTopics:   p.ManageTopics,
		ManageCall:     p.ManageCall,
		Anonymous:      p.Anonymous,
		AddAdmins:      p.AddAdmins,
	}
}

// ncMakeAdminByUsername — @username la (user kiva bot) chat madhe admin banvto. wantID != 0 asel tar tyach id cha user match karto.
func ncMakeAdminByUsername(ctx context.Context, api *tg.Client, chat *asChat, username string, wantID int64, perms db.ChatAdminPerms, rank string) error {
	username = strings.TrimPrefix(strings.TrimSpace(username), "@")
	if username == "" {
		return fmt.Errorf("username rikama")
	}
	rp, err := utils.ExecuteWithFloodWait(ctx, func() (*tg.ContactsResolvedPeer, error) {
		return api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: username})
	})
	if err != nil {
		return fmt.Errorf("@%s resolve zala nahi: %w", username, err)
	}
	var target *tg.User
	for _, uc := range rp.Users {
		if us, ok := uc.(*tg.User); ok && (wantID == 0 || us.ID == wantID) && strings.EqualFold(us.Username, username) {
			target = us
			break
		}
	}
	if target == nil {
		for _, uc := range rp.Users {
			if us, ok := uc.(*tg.User); ok && (wantID == 0 || us.ID == wantID) {
				target = us
				break
			}
		}
	}
	if target == nil {
		return fmt.Errorf("@%s user sapadla nahi", username)
	}
	if strings.TrimSpace(rank) == "" {
		rank = "admin"
	}
	if r := []rune(rank); len(r) > 16 {
		rank = string(r[:16])
	}
	_, err = utils.ExecuteWithFloodWait(ctx, func() (tg.UpdatesClass, error) {
		return api.ChannelsEditAdmin(ctx, &tg.ChannelsEditAdminRequest{
			Channel:     chat.Input,
			UserID:      &tg.InputUser{UserID: target.ID, AccessHash: target.AccessHash},
			AdminRights: ncRights(perms),
			Rank:        rank,
		})
	})
	return err
}

// ncApplyAdminPlan — plan pramane saglyana admin banvto. (oks, warns) message lines parat deto.
func ncApplyAdminPlan(ctx context.Context, api *tg.Client, chat *asChat, plan db.ChatAdminPlan) (oks, warns []string) {
	if plan.MainBot {
		if MainBotClient == nil || MainBotClient.Self == nil || MainBotClient.Self.Username == "" {
			warns = append(warns, "🤝 Main bot client ready nahi")
		} else if e := ncMakeAdminByUsername(ctx, api, chat, MainBotClient.Self.Username, MainBotClient.Self.ID, plan.MainBotPerms, "admin"); e != nil {
			warns = append(warns, "🤝 Main bot (@"+MainBotClient.Self.Username+") admin zala nahi: "+e.Error())
		} else {
			oks = append(oks, "🤝 Main bot @"+MainBotClient.Self.Username+" admin banla")
			db.BotChatPut(chat.ID, chat.Title) // bot chats registry
		}
	}
	if plan.Workers {
		for _, w := range ncWorkerBots() {
			if e := ncMakeAdminByUsername(ctx, api, chat, w.Username, w.ID, plan.WorkersPerms, "worker"); e != nil {
				warns = append(warns, "🛠 Worker @"+w.Username+" admin zala nahi: "+e.Error())
			} else {
				oks = append(oks, "🛠 Worker @"+w.Username+" admin banla")
			}
			time.Sleep(700 * time.Millisecond) // flood tala
		}
	}
	for _, ex := range plan.Extras {
		if strings.TrimSpace(ex.Username) == "" {
			continue
		}
		if e := ncMakeAdminByUsername(ctx, api, chat, ex.Username, 0, ex.Perms, ex.Rank); e != nil {
			warns = append(warns, "👤 @"+strings.TrimPrefix(ex.Username, "@")+" admin zala nahi: "+e.Error())
		} else {
			oks = append(oks, "👤 @"+strings.TrimPrefix(ex.Username, "@")+" admin banla")
		}
		time.Sleep(700 * time.Millisecond)
	}
	return oks, warns
}

// ── Web bridge ───────────────────────────────────────────────────────────────

type WebAdminPlanInfo struct {
	Plan    db.ChatAdminPlan `json:"plan"`
	Workers []WorkerBotInfo  `json:"workers"`
	MainBot string           `json:"main_bot"`
}

func WebGetAdminPlan() WebAdminPlanInfo {
	info := WebAdminPlanInfo{Plan: db.GetChatAdminPlan(), Workers: ncWorkerBots()}
	if info.Workers == nil {
		info.Workers = []WorkerBotInfo{}
	}
	if MainBotClient != nil && MainBotClient.Self != nil {
		info.MainBot = MainBotClient.Self.Username
	}
	return info
}

func WebSaveAdminPlan(p db.ChatAdminPlan) error {
	p = ncCleanPlan(p)
	return db.SaveChatAdminPlan(p)
}

func ncCleanPlan(p db.ChatAdminPlan) db.ChatAdminPlan {
	ex := []db.ChatAdminExtra{}
	for _, e := range p.Extras {
		e.Username = strings.TrimPrefix(strings.TrimSpace(e.Username), "@")
		if e.Username != "" {
			ex = append(ex, e)
		}
	}
	p.Extras = ex
	return p
}

// WebApplyAdminPlan — existing chat madhe plan lavto (userbot account admin/owner asava).
func WebApplyAdminPlan(sessionKey string, chatID int64, plan db.ChatAdminPlan) (string, error) {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		sessionKey = "main"
	}
	if chatID > 0 {
		chatID = -1000000000000 - chatID
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	cl, err := asClientForKey(ctx, sessionKey)
	if err != nil {
		return "", fmt.Errorf("Userbot account chalu nahi: %w", err)
	}
	chat, err := asResolveChat(ctx, cl, chatID)
	if err != nil {
		return "", err
	}
	oks, warns := ncApplyAdminPlan(ctx, cl.API(), chat, ncCleanPlan(plan))
	out := strings.Join(oks, "\n")
	if len(warns) > 0 {
		out += "\n⚠️ " + strings.Join(warns, "\n⚠️ ")
	}
	if strings.TrimSpace(out) == "" {
		out = "Kahi add karaychi nahi (plan rikama)"
	}
	return out, nil
}
