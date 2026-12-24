package bot

import (
	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/commands"
	"EverythingSuckz/fsb/internal/db"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/celestix/gotgproto"
	"github.com/gotd/td/tg"
	"go.uber.org/zap"
)

// VerifiedBotInfo holds the verified Telegram identity returned by getMe.
type VerifiedBotInfo struct {
	BotID     int64  `json:"bot_id"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
}

const (
	SyncStatusAlreadyAdmin   = "already_admin"
	SyncStatusAddedByMainBot = "added_by_main_bot"
	SyncStatusAddedByUserbot = "added_by_userbot"
	SyncStatusManualRequired = "manual_required"
)

// CourseGroupSyncResult describes the outcome of adding/verifying a bot in one course group/channel.
type CourseGroupSyncResult struct {
	ChannelID         int64  `json:"channel_id"`
	Title             string `json:"title"`
	Status            string `json:"status"` // already_admin | added_by_main_bot | added_by_userbot | manual_required
	AddedByAccount    string `json:"added_by_account,omitempty"`
	MainBotError      string `json:"main_bot_error,omitempty"`
	UserbotError      string `json:"userbot_error,omitempty"`
	ManualInstruction string `json:"manual_instruction,omitempty"`
}

// CourseSyncSummary aggregates results across all course groups/channels.
type CourseSyncSummary struct {
	BotID                int64                   `json:"bot_id"`
	BotUsername          string                  `json:"bot_username"`
	TotalGroups          int                     `json:"total_groups"`
	AlreadyAdmin         int                     `json:"already_admin"`
	AddedByMainBot       int                     `json:"added_by_main_bot"`
	AddedByUserbot       int                     `json:"added_by_userbot"`
	ManualRequired       int                     `json:"manual_required"`
	ManualActionRequired bool                    `json:"manual_action_required"`
	ManualMessage        string                  `json:"manual_message,omitempty"`
	Results              []CourseGroupSyncResult `json:"results"`
}

type syncTargetChat struct {
	ChannelID int64
	Title     string
}

// UserbotAttemptOutcome captures the result of trying one userbot account on a target chat.
type UserbotAttemptOutcome struct {
	InChat       bool
	AlreadyAdmin bool
	Succeeded    bool
	AccountNote  string // e.g. "Userbot (@rahul)" or "Userbot (@rahul) invited + Main Bot promoted"
	Err          error
}

var (
	botTokenFormatRe   = regexp.MustCompile(`^\d{5,20}:[A-Za-z0-9_-]{20,}$`)
	telegramAPIBaseURL = "https://api.telegram.org"
	telegramHTTPClient = &http.Client{Timeout: 10 * time.Second}

	// Injectable hooks for unit testing without live Telegram/Mongo connections.
	courseSyncListTargetsFunc = defaultListCourseSyncTargets
	courseSyncMainBotFunc     = tryEnsureBotViaMainBot
	courseSyncUserbotFunc     = tryEnsureBotViaAnyUserbot
	listLiveUserbotsFunc      = defaultListLiveUserbots
	trySingleUserbotFunc      = ensureBotWithSingleUserbot
	courseSyncDelay           = 600 * time.Millisecond
)

// IsInvalidBotTokenErr reports whether err indicates a permanently invalid,
// revoked, or unauthorized Telegram bot token (as opposed to a transient network error).
func IsInvalidBotTokenErr(err error) bool {
	if err == nil {
		return false
	}
	up := strings.ToUpper(err.Error())
	for _, needle := range []string{
		"UNAUTHORIZED",
		"ACCESS_TOKEN_EXPIRED",
		"ACCESS_TOKEN_INVALID",
		"TOKEN_INVALID",
		"AUTH_KEY_UNREGISTERED",
		"USER_DEACTIVATED",
		"BOT_TOKEN",
		"INVALID BOT TOKEN",
		"HTTP 401",
		"HTTP 404",
		"NOT FOUND",
	} {
		if strings.Contains(up, needle) {
			return true
		}
	}
	return false
}

// ValidateBotTokenFormat checks basic Telegram BotFather token syntax.
func ValidateBotTokenFormat(token string) error {
	t := strings.TrimSpace(token)
	if t == "" {
		return errors.New("bot token is required")
	}
	if !botTokenFormatRe.MatchString(t) {
		return errors.New("invalid bot token format (expected format: 123456789:AAH...)")
	}
	return nil
}

// VerifyBotToken verifies a bot token against Telegram's getMe API and returns
// its verified bot_id, @username, and first_name.
func VerifyBotToken(ctx context.Context, botToken string) (*VerifiedBotInfo, error) {
	tok := strings.TrimSpace(botToken)
	if err := ValidateBotTokenFormat(tok); err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	url := fmt.Sprintf("%s/bot%s/getMe", strings.TrimRight(telegramAPIBaseURL, "/"), tok)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to build getMe request: %w", err)
	}
	resp, err := telegramHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Telegram API getMe request failed: %w", err)
	}
	defer resp.Body.Close()

	var payload struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Result      struct {
			ID        int64  `json:"id"`
			IsBot     bool   `json:"is_bot"`
			FirstName string `json:"first_name"`
			Username  string `json:"username"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("invalid response from Telegram getMe: %w", err)
	}
	if !payload.OK {
		desc := strings.TrimSpace(payload.Description)
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("bot token verification failed (HTTP %d): %s", resp.StatusCode, desc)
	}
	if !payload.Result.IsBot || payload.Result.ID <= 0 {
		return nil, errors.New("token does not belong to a valid Telegram bot")
	}
	username := strings.TrimPrefix(strings.TrimSpace(payload.Result.Username), "@")
	if username == "" {
		return nil, errors.New("verified bot has no @username")
	}

	return &VerifiedBotInfo{
		BotID:     payload.Result.ID,
		Username:  username,
		FirstName: strings.TrimSpace(payload.Result.FirstName),
	}, nil
}

// normalizeMTProtoChannelID strips -100 prefix (if present) for MTProto ChannelsGetChannels.
func normalizeMTProtoChannelID(channelID int64) int64 {
	if channelID < 0 {
		abs := -channelID
		if abs > 1000000000000 {
			return abs - 1000000000000
		}
		return abs
	}
	return channelID
}

// normalizeBotAPIChannelID ensures a positive raw channel ID is represented in -100... form for deduplication/display.
func normalizeBotAPIChannelID(channelID int64) int64 {
	if channelID > 0 {
		return -(1000000000000 + channelID)
	}
	return channelID
}

func defaultListCourseSyncTargets() ([]syncTargetChat, error) {
	seen := make(map[int64]bool)
	var targets []syncTargetChat

	// 1. All courses with a configured Telegram channel/group
	courses, err := db.ListAllCourses()
	if err != nil {
		return nil, err
	}
	for _, c := range courses {
		if c.ChannelID == 0 {
			continue
		}
		norm := normalizeBotAPIChannelID(c.ChannelID)
		if seen[norm] {
			continue
		}
		seen[norm] = true
		title := strings.TrimSpace(c.Title)
		if title == "" {
			title = fmt.Sprintf("Course %d", norm)
		}
		targets = append(targets, syncTargetChat{
			ChannelID: norm,
			Title:     title,
		})
	}

	// 2. Also include LOG_CHANNEL if configured and not already in course list
	if config.ValueOf.LogChannelID != 0 {
		norm := normalizeBotAPIChannelID(config.ValueOf.LogChannelID)
		if !seen[norm] {
			seen[norm] = true
			targets = append(targets, syncTargetChat{
				ChannelID: norm,
				Title:     "LOG_CHANNEL (Main Storage)",
			})
		}
	}

	return targets, nil
}

// CountAvailableUserbots returns how many connected userbot sessions are available
// for fallback group/channel sync.
func CountAvailableUserbots() int {
	if n := commands.CountSavedUserbotSessions(); n > 0 {
		return n
	}
	if UserBot != nil && UserBot.GetClient() != nil {
		return 1
	}
	return 0
}

func defaultListLiveUserbots() []commands.LiveUserbotAccount {
	accounts := commands.GetAllLiveUserbotClients()
	if len(accounts) > 0 {
		return accounts
	}
	// Fallback to system UserBot directly if commands hook wasn't wired yet
	if UserBot != nil {
		if cl := UserBot.GetClient(); cl != nil {
			var uid int64
			label := "System Userbot"
			if cl.Self != nil {
				uid = cl.Self.ID
				if cl.Self.Username != "" {
					label = "System Userbot (@" + cl.Self.Username + ")"
				} else if cl.Self.FirstName != "" {
					label = "System Userbot (" + cl.Self.FirstName + ")"
				}
			}
			return []commands.LiveUserbotAccount{{
				Key:    db.SystemUserbotKey(),
				Label:  label,
				UserID: uid,
				Client: cl,
			}}
		}
	}
	return nil
}

// EnsureBotInAllCourseGroups checks every course group/channel (and LOG_CHANNEL)
// to verify if @botUsername is already an admin; if not, it attempts to add/promote
// the bot using the Main Bot first, falls back across ALL connected Userbot sessions
// (picking whichever userbot is in that group/channel — supporting Admin add or
// Supergroup user-access invite + Main Bot promote), and produces a clear manual-add
// message if all fail.
func EnsureBotInAllCourseGroups(ctx context.Context, botID int64, botUsername string) (*CourseSyncSummary, error) {
	cleanUser := strings.TrimPrefix(strings.TrimSpace(botUsername), "@")
	if botID <= 0 || cleanUser == "" {
		return nil, errors.New("valid bot_id and bot_username are required")
	}

	targets, err := courseSyncListTargetsFunc()
	if err != nil {
		return nil, err
	}

	summary := &CourseSyncSummary{
		BotID:       botID,
		BotUsername: cleanUser,
		TotalGroups: len(targets),
		Results:     make([]CourseGroupSyncResult, 0, len(targets)),
	}

	var manualGroups []string
syncLoop:
	for idx, t := range targets {
		res := CourseGroupSyncResult{
			ChannelID: t.ChannelID,
			Title:     t.Title,
		}

		// Step 1: Try via Main Bot (checks already admin; promotes if bot is already in chat)
		already, mainErr := courseSyncMainBotFunc(ctx, t.ChannelID, botID, cleanUser)
		if already {
			res.Status = SyncStatusAlreadyAdmin
			summary.AlreadyAdmin++
		} else if mainErr == nil {
			res.Status = SyncStatusAddedByMainBot
			res.AddedByAccount = "Main Bot"
			summary.AddedByMainBot++
		} else {
			res.MainBotError = mainErr.Error()

			// Step 2: Fallback across ALL available Userbot sessions — pick the one in this group/channel!
			alreadyUB, accountNote, ubErr := courseSyncUserbotFunc(ctx, t.ChannelID, botID, cleanUser)
			if alreadyUB {
				res.Status = SyncStatusAlreadyAdmin
				summary.AlreadyAdmin++
			} else if ubErr == nil {
				res.Status = SyncStatusAddedByUserbot
				res.AddedByAccount = accountNote
				summary.AddedByUserbot++
			} else {
				// Step 3: Both Main Bot and all Userbots failed — clear manual add instruction
				res.UserbotError = ubErr.Error()
				res.Status = SyncStatusManualRequired
				res.ManualInstruction = fmt.Sprintf(
					"Please add @%s manually as Admin to \"%s\" (Chat ID: %d)",
					cleanUser, t.Title, t.ChannelID,
				)
				summary.ManualRequired++
				manualGroups = append(manualGroups, fmt.Sprintf("%s (%d)", t.Title, t.ChannelID))
			}
		}

		summary.Results = append(summary.Results, res)

		if idx < len(targets)-1 && courseSyncDelay > 0 {
			select {
			case <-ctx.Done():
				break syncLoop
			case <-time.After(courseSyncDelay):
			}
		}
	}

	if summary.ManualRequired > 0 {
		summary.ManualActionRequired = true
		summary.ManualMessage = fmt.Sprintf(
			"Could not auto-add @%s to %d group(s) via Main Bot or any connected Userbot session. Please add @%s manually as Admin in: %s",
			cleanUser,
			summary.ManualRequired,
			cleanUser,
			strings.Join(manualGroups, ", "),
		)
	}

	return summary, nil
}

func tryEnsureBotViaMainBot(ctx context.Context, channelID, botID int64, botUsername string) (alreadyAdmin bool, err error) {
	mainW := GetMainBot()
	if mainW == nil || mainW.Client == nil {
		return false, errors.New("Main Bot client is not running")
	}
	return ensureBotAdminWithMainBot(ctx, mainW.Client, channelID, botID, botUsername)
}

// tryEnsureBotViaAnyUserbot iterates through all available live Userbot sessions,
// skips userbots that are not in channelID, and uses whichever userbot IS in
// channelID to add/promote @botUsername.
func tryEnsureBotViaAnyUserbot(ctx context.Context, channelID, botID int64, botUsername string) (alreadyAdmin bool, accountNote string, err error) {
	accounts := listLiveUserbotsFunc()
	if len(accounts) == 0 {
		return false, "", errors.New("No Userbot account is connected")
	}

	var inChatErrors []string
	notInChatCount := 0

	for _, acc := range accounts {
		outcome := trySingleUserbotFunc(ctx, acc, channelID, botID, botUsername)
		if outcome.AlreadyAdmin {
			return true, acc.Label, nil
		}
		if outcome.Succeeded {
			note := outcome.AccountNote
			if note == "" {
				note = acc.Label
			}
			return false, note, nil
		}
		if !outcome.InChat {
			notInChatCount++
			continue
		}
		if outcome.Err != nil {
			inChatErrors = append(inChatErrors, outcome.Err.Error())
		}
	}

	if len(inChatErrors) > 0 {
		return false, "", errors.New(strings.Join(inChatErrors, "; "))
	}
	return false, "", fmt.Errorf("None of the %d connected Userbot session(s) are a member of this group/channel", notInChatCount)
}

// humanizeTelegramSyncError translates raw MTProto RPC errors into clear, actionable reasons.
func humanizeTelegramSyncError(actorName, botUsername string, err error) string {
	if err == nil {
		return ""
	}
	raw := err.Error()
	up := strings.ToUpper(raw)
	switch {
	case strings.Contains(up, "CHAT_ADMIN_INVITE_REQUIRED"):
		if actorName == "Main Bot" {
			return fmt.Sprintf("Telegram does not allow a Bot (Main Bot) to add another bot (@%s) into a group/channel — only Userbot or manual admin add works.", botUsername)
		}
		return fmt.Sprintf("%s needs invite permission to add @%s to this chat.", actorName, botUsername)
	case strings.Contains(up, "BOT_METHOD_INVALID") || strings.Contains(up, "USER_BOT"):
		return fmt.Sprintf("Telegram blocks bots from inviting other bots (@%s) directly — requires Userbot or manual add.", botUsername)
	case strings.Contains(up, "CHANNEL_INVALID") || strings.Contains(up, "CHANNEL_PRIVATE"):
		return fmt.Sprintf("%s is not a member of this group/channel (chat not accessible).", actorName)
	case strings.Contains(up, "CHAT_ADMIN_REQUIRED"):
		return fmt.Sprintf("%s does not have Admin permission to add bots in this group/channel.", actorName)
	case strings.Contains(up, "RIGHT_FORBIDDEN"):
		return fmt.Sprintf("%s does not have enough admin permissions to promote @%s in this chat.", actorName, botUsername)
	case strings.Contains(up, "BOTS_TOO_MUCH"):
		return "Telegram limit reached: too many bots in this group/channel."
	default:
		return fmt.Sprintf("%s failed: %s", actorName, raw)
	}
}

func ensureBotAdminWithMainBot(
	ctx context.Context,
	cl *gotgproto.Client,
	channelID, botID int64,
	botUsername string,
) (alreadyAdmin bool, err error) {
	if cl == nil {
		return false, errors.New("Main Bot client unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	opCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	entry, err := resolveInputChannelForClient(opCtx, cl, channelID, false)
	if err != nil {
		return false, errors.New(humanizeTelegramSyncError("Main Bot", botUsername, err))
	}
	inputChannel := entry.Input

	// 1. Check if target bot is already an admin/creator.
	if isBotAlreadyAdmin(opCtx, cl, inputChannel, botID) {
		return true, nil
	}

	// 2. Check Main Bot's own admin status & rights.
	selfPart, err := cl.API().ChannelsGetParticipant(opCtx, &tg.ChannelsGetParticipantRequest{
		Channel:     inputChannel,
		Participant: &tg.InputPeerSelf{},
	})
	if err != nil {
		return false, errors.New(humanizeTelegramSyncError("Main Bot", botUsername, err))
	}

	canAddAdmins := false
	switch p := selfPart.Participant.(type) {
	case *tg.ChannelParticipantCreator:
		canAddAdmins = true
	case *tg.ChannelParticipantAdmin:
		canAddAdmins = p.AdminRights.AddAdmins
	}
	if !canAddAdmins {
		return false, errors.New("Main Bot does not have 'Add New Admins' permission in this chat")
	}

	// 3. Resolve target bot username into InputUser.
	protoCtx := cl.CreateContext()
	botInfo, err := protoCtx.ResolveUsername(botUsername)
	if err != nil {
		return false, fmt.Errorf("Main Bot could not resolve @%s: %w", botUsername, err)
	}
	inputUser := botInfo.GetInputUser()
	if inputUser == nil {
		return false, fmt.Errorf("Main Bot resolved @%s but got nil InputUser", botUsername)
	}

	// 4. Promote bot as admin (succeeds if bot is already a member of the group).
	_, err = cl.API().ChannelsEditAdmin(opCtx, &tg.ChannelsEditAdminRequest{
		Channel: inputChannel,
		UserID:  inputUser,
		AdminRights: tg.ChatAdminRights{
			PostMessages:   true,
			EditMessages:   true,
			DeleteMessages: true,
		},
		Rank: "worker",
	})
	if err != nil {
		return false, errors.New(humanizeTelegramSyncError("Main Bot", botUsername, err))
	}
	return false, nil
}

// ensureBotWithSingleUserbot attempts to add/promote @botUsername using ONE specific
// userbot session. Supports:
//  1. Userbot is Creator/Admin with AddAdmins -> directly adds & promotes @botUsername.
//  2. Userbot has only normal user/member access (or Admin without AddAdmins):
//     - In a Supergroup: tries ChannelsInviteToChannel to add @botUsername as a member,
//       and immediately asks Main Bot to promote @botUsername to Admin!
//     - In a Broadcast Channel: Telegram forbids non-admins from adding bots to channels,
//       so returns a clear explanation so the caller can try the next userbot session.
func ensureBotWithSingleUserbot(
	ctx context.Context,
	acc commands.LiveUserbotAccount,
	channelID, botID int64,
	botUsername string,
) UserbotAttemptOutcome {
	cl := acc.Client
	if cl == nil {
		return UserbotAttemptOutcome{InChat: false, Err: errors.New(acc.Label + " client unavailable")}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	opCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	// 1. Check if THIS userbot has access to channelID (via its own PeerStorage / MessagesGetDialogs cache)
	entry, err := resolveInputChannelForClient(opCtx, cl, channelID, true)
	if err != nil {
		return UserbotAttemptOutcome{InChat: false, Err: errors.New(humanizeTelegramSyncError(acc.Label, botUsername, err))}
	}
	inputChannel := entry.Input

	// 2. Check if @botUsername is already an admin in this chat.
	if isBotAlreadyAdmin(opCtx, cl, inputChannel, botID) {
		return UserbotAttemptOutcome{InChat: true, AlreadyAdmin: true, AccountNote: acc.Label}
	}

	// 3. Check THIS userbot's own participant role in this chat.
	selfPart, err := cl.API().ChannelsGetParticipant(opCtx, &tg.ChannelsGetParticipantRequest{
		Channel:     inputChannel,
		Participant: &tg.InputPeerSelf{},
	})
	if err != nil {
		return UserbotAttemptOutcome{InChat: false, Err: errors.New(humanizeTelegramSyncError(acc.Label, botUsername, err))}
	}

	canAddAdmins := false
	switch p := selfPart.Participant.(type) {
	case *tg.ChannelParticipantCreator:
		canAddAdmins = true
	case *tg.ChannelParticipantAdmin:
		canAddAdmins = p.AdminRights.AddAdmins
	}

	// Resolve target bot username via this userbot
	protoCtx := cl.CreateContext()
	botInfo, err := protoCtx.ResolveUsername(botUsername)
	if err != nil {
		return UserbotAttemptOutcome{InChat: true, Err: fmt.Errorf("%s could not resolve @%s: %w", acc.Label, botUsername, err)}
	}
	inputUser := botInfo.GetInputUser()
	if inputUser == nil {
		return UserbotAttemptOutcome{InChat: true, Err: fmt.Errorf("%s resolved @%s but got nil InputUser", acc.Label, botUsername)}
	}

	// Case A: Userbot is Creator or Admin with AddAdmins -> add & promote directly!
	if canAddAdmins {
		adminReq := &tg.ChannelsEditAdminRequest{
			Channel: inputChannel,
			UserID:  inputUser,
			AdminRights: tg.ChatAdminRights{
				PostMessages:   true,
				EditMessages:   true,
				DeleteMessages: true,
			},
			Rank: "worker",
		}
		_, err = cl.API().ChannelsEditAdmin(opCtx, adminReq)
		if err != nil {
			upErr := strings.ToUpper(err.Error())
			if strings.Contains(upErr, "USER_NOT_PARTICIPANT") || strings.Contains(upErr, "CHAT_ADMIN_INVITE_REQUIRED") {
				_, invErr := cl.API().ChannelsInviteToChannel(opCtx, &tg.ChannelsInviteToChannelRequest{
					Channel: inputChannel,
					Users:   []tg.InputUserClass{inputUser},
				})
				if invErr == nil {
					_, err = cl.API().ChannelsEditAdmin(opCtx, adminReq)
				} else {
					return UserbotAttemptOutcome{InChat: true, Err: errors.New(humanizeTelegramSyncError(acc.Label, botUsername, invErr))}
				}
			}
		}
		if err != nil {
			return UserbotAttemptOutcome{InChat: true, Err: errors.New(humanizeTelegramSyncError(acc.Label, botUsername, err))}
		}
		if Workers != nil && Workers.log != nil {
			Workers.log.Info("Added/promoted streaming worker bot via Userbot",
				zap.String("userbot", acc.Label),
				zap.String("bot", botUsername),
				zap.Int64("channel_id", channelID),
			)
		}
		return UserbotAttemptOutcome{InChat: true, Succeeded: true, AccountNote: acc.Label}
	}

	// Case B: Userbot has only normal user/member access (or Admin without AddAdmins).
	// In a Broadcast Channel, Telegram strictly forbids non-admins from adding bots.
	if entry.Broadcast {
		return UserbotAttemptOutcome{
			InChat: true,
			Err:    fmt.Errorf("%s has only member/subscriber access in this Broadcast Channel — Telegram requires Admin ('Add New Admins') to add bots to channels", acc.Label),
		}
	}

	// In a Supergroup: try inviting @botUsername as a member, then let Main Bot promote it!
	_, invErr := cl.API().ChannelsInviteToChannel(opCtx, &tg.ChannelsInviteToChannelRequest{
		Channel: inputChannel,
		Users:   []tg.InputUserClass{inputUser},
	})
	if invErr != nil {
		return UserbotAttemptOutcome{
			InChat: true,
			Err:    fmt.Errorf("%s has only member access and could not invite @%s to this group (%s)", acc.Label, botUsername, humanizeTelegramSyncError(acc.Label, botUsername, invErr)),
		}
	}

	// Invite succeeded! Now try promoting @botUsername to Admin using Main Bot.
	if mainW := GetMainBot(); mainW != nil && mainW.Client != nil {
		if _, promErr := ensureBotAdminWithMainBot(opCtx, mainW.Client, channelID, botID, botUsername); promErr == nil {
			return UserbotAttemptOutcome{
				InChat:      true,
				Succeeded:   true,
				AccountNote: acc.Label + " (invited) + Main Bot (promoted to Admin)",
			}
		}
	}

	// Even if Main Bot couldn't promote, @botUsername is now a member of the supergroup!
	return UserbotAttemptOutcome{
		InChat:      true,
		Succeeded:   true,
		AccountNote: acc.Label + " (added as group member)",
	}
}

type ubChanEntry struct {
	Input     *tg.InputChannel
	Broadcast bool
}

// Per-userbot cache of channel AccessHashes populated via MessagesGetDialogs.
// Keyed by userbot UserID because Telegram AccessHash is strictly per-account!
var (
	ubChanCacheMu       sync.Mutex
	ubChanCache         = map[int64]map[int64]ubChanEntry{}
	ubChanCacheLoadedAt = map[int64]time.Time{}
)

func userbotCacheKey(cl *gotgproto.Client) int64 {
	if cl != nil && cl.Self != nil && cl.Self.ID != 0 {
		return cl.Self.ID
	}
	return 0
}

func warmUserbotChannelCache(ctx context.Context, cl *gotgproto.Client, forceRefresh bool) {
	uid := userbotCacheKey(cl)
	ubChanCacheMu.Lock()
	if !forceRefresh && len(ubChanCache[uid]) > 0 && time.Since(ubChanCacheLoadedAt[uid]) < 2*time.Minute {
		ubChanCacheMu.Unlock()
		return
	}
	ubChanCacheMu.Unlock()

	found := make(map[int64]ubChanEntry)
	// Check both main dialogs (FolderID=0) and archived dialogs (FolderID=1)
	for _, folderID := range []int{0, 1} {
		var offDate, offID int
		var offPeer tg.InputPeerClass = &tg.InputPeerEmpty{}
		for page := 0; page < 8; page++ {
			pageCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			res, err := cl.API().MessagesGetDialogs(pageCtx, &tg.MessagesGetDialogsRequest{
				FolderID:   folderID,
				OffsetDate: offDate,
				OffsetID:   offID,
				OffsetPeer: offPeer,
				Limit:      100,
			})
			cancel()
			if err != nil {
				break
			}
			mod, ok := res.AsModified()
			if !ok {
				break
			}
			chMap := make(map[int64]*tg.Channel)
			for _, ch := range mod.GetChats() {
				if cc, ok := ch.(*tg.Channel); ok && cc.ID != 0 {
					chMap[cc.ID] = cc
					if cc.AccessHash != 0 {
						found[cc.ID] = ubChanEntry{
							Input:     cc.AsInput(),
							Broadcast: cc.Broadcast,
						}
					}
				}
			}
			dialogs := mod.GetDialogs()
			if len(dialogs) < 100 {
				break
			}
			last, ok := dialogs[len(dialogs)-1].(*tg.Dialog)
			if !ok {
				break
			}
			advanced := false
			for _, mc := range mod.GetMessages() {
				var id, date int
				switch m := mc.(type) {
				case *tg.Message:
					id, date = m.ID, m.Date
				case *tg.MessageService:
					id, date = m.ID, m.Date
				default:
					continue
				}
				if id != last.TopMessage {
					continue
				}
				offID = id
				offDate = date
				switch p := last.Peer.(type) {
				case *tg.PeerChannel:
					if cc := chMap[p.ChannelID]; cc != nil {
						offPeer = &tg.InputPeerChannel{ChannelID: cc.ID, AccessHash: cc.AccessHash}
						advanced = true
					}
				case *tg.PeerChat:
					offPeer = &tg.InputPeerChat{ChatID: p.ChatID}
					advanced = true
				case *tg.PeerUser:
					offPeer = &tg.InputPeerUser{UserID: p.UserID}
					advanced = true
				}
				break
			}
			if !advanced {
				break
			}
		}
	}

	ubChanCacheMu.Lock()
	if ubChanCache[uid] == nil {
		ubChanCache[uid] = make(map[int64]ubChanEntry)
	}
	for k, v := range found {
		ubChanCache[uid][k] = v
	}
	ubChanCacheLoadedAt[uid] = time.Now()
	ubChanCacheMu.Unlock()
}

func resolveInputChannelForClient(ctx context.Context, cl *gotgproto.Client, channelID int64, isUserbot bool) (ubChanEntry, error) {
	mtprotoID := normalizeMTProtoChannelID(channelID)

	// 1. For Userbot: check per-account MessagesGetDialogs cache first (has both AccessHash AND Broadcast flag!)
	if isUserbot {
		uid := userbotCacheKey(cl)
		warmUserbotChannelCache(ctx, cl, false)
		ubChanCacheMu.Lock()
		cached, ok := ubChanCache[uid][mtprotoID]
		ubChanCacheMu.Unlock()
		if ok && cached.Input != nil && cached.Input.AccessHash != 0 {
			return cached, nil
		}
		// One forced refresh in case the channel was joined recently
		warmUserbotChannelCache(ctx, cl, true)
		ubChanCacheMu.Lock()
		cached, ok = ubChanCache[uid][mtprotoID]
		ubChanCacheMu.Unlock()
		if ok && cached.Input != nil && cached.Input.AccessHash != 0 {
			return cached, nil
		}
	}

	// 2. Try PeerStorage cache (ONLY if AccessHash != 0 — zero hash causes CHANNEL_INVALID).
	if cl.PeerStorage != nil {
		for _, candidate := range []int64{channelID, mtprotoID} {
			if peer := cl.PeerStorage.GetInputPeerById(candidate); peer != nil {
				if ch, ok := peer.(*tg.InputPeerChannel); ok && ch.ChannelID != 0 && ch.AccessHash != 0 {
					return ubChanEntry{
						Input: &tg.InputChannel{
							ChannelID:  ch.ChannelID,
							AccessHash: ch.AccessHash,
						},
					}, nil
				}
			}
		}
	}

	// 3. Fallback: ChannelsGetChannels with raw MTProto ID (works for bots on accessible chats).
	channelInfos, err := cl.API().ChannelsGetChannels(
		ctx,
		[]tg.InputChannelClass{
			&tg.InputChannel{ChannelID: mtprotoID},
		},
	)
	if err != nil {
		return ubChanEntry{}, err
	}
	if len(channelInfos.GetChats()) == 0 {
		return ubChanEntry{}, errors.New("CHANNEL_INVALID")
	}
	channelChat, ok := channelInfos.GetChats()[0].(*tg.Channel)
	if !ok {
		return ubChanEntry{}, errors.New("chat is not a supergroup/channel")
	}
	return ubChanEntry{
		Input:     channelChat.AsInput(),
		Broadcast: channelChat.Broadcast,
	}, nil
}

func isBotAlreadyAdmin(ctx context.Context, cl *gotgproto.Client, inputChannel *tg.InputChannel, botID int64) bool {
	admins, err := cl.API().ChannelsGetParticipants(ctx, &tg.ChannelsGetParticipantsRequest{
		Channel: inputChannel,
		Filter:  &tg.ChannelParticipantsAdmins{},
		Offset:  0,
		Limit:   100,
	})
	if err != nil {
		return false
	}
	if adminList, ok := admins.(*tg.ChannelsChannelParticipants); ok {
		for _, admin := range adminList.Participants {
			switch a := admin.(type) {
			case *tg.ChannelParticipantAdmin:
				if a.UserID == botID {
					return true
				}
			case *tg.ChannelParticipantCreator:
				if a.UserID == botID {
					return true
				}
			}
		}
	}
	return false
}
