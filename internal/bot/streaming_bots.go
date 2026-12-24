package bot

import (
	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/db"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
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
	SyncStatusAlreadyAdmin    = "already_admin"
	SyncStatusAddedByMainBot  = "added_by_main_bot"
	SyncStatusAddedByUserbot  = "added_by_userbot"
	SyncStatusManualRequired  = "manual_required"
)

// CourseGroupSyncResult describes the outcome of adding/verifying a bot in one course group/channel.
type CourseGroupSyncResult struct {
	ChannelID         int64  `json:"channel_id"`
	Title             string `json:"title"`
	Status            string `json:"status"` // already_admin | added_by_main_bot | added_by_userbot | manual_required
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

var (
	botTokenFormatRe   = regexp.MustCompile(`^\d{5,20}:[A-Za-z0-9_-]{20,}$`)
	telegramAPIBaseURL = "https://api.telegram.org"
	telegramHTTPClient = &http.Client{Timeout: 10 * time.Second}

	// Injectable hooks for unit testing without live Telegram/Mongo connections.
	courseSyncListTargetsFunc = defaultListCourseSyncTargets
	courseSyncMainBotFunc     = tryEnsureBotViaMainBot
	courseSyncUserbotFunc     = tryEnsureBotViaUserbot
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

// EnsureBotInAllCourseGroups checks every course group/channel (and LOG_CHANNEL)
// to verify if @botUsername is already an admin; if not, it attempts to add/promote
// the bot using the Main Bot first, falls back to the Userbot account on error,
// and produces a clear manual-add message if both fail.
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

		// Step 1: Try via Main Bot (which has admin privileges)
		already, mainErr := courseSyncMainBotFunc(ctx, t.ChannelID, botID, cleanUser)
		if already {
			res.Status = SyncStatusAlreadyAdmin
			summary.AlreadyAdmin++
		} else if mainErr == nil {
			res.Status = SyncStatusAddedByMainBot
			summary.AddedByMainBot++
		} else {
			res.MainBotError = mainErr.Error()

			// Step 2: Fallback via Userbot account
			alreadyUB, ubErr := courseSyncUserbotFunc(ctx, t.ChannelID, botID, cleanUser)
			if alreadyUB {
				res.Status = SyncStatusAlreadyAdmin
				summary.AlreadyAdmin++
			} else if ubErr == nil {
				res.Status = SyncStatusAddedByUserbot
				summary.AddedByUserbot++
			} else {
				// Step 3: Both failed — clear manual add instruction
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
			"Could not auto-add @%s to %d group(s) via Main Bot or Userbot fallback. Please add @%s manually as Admin in: %s",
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
		return false, errors.New("main bot client is not running")
	}
	return ensureBotAdminWithClient(ctx, mainW.Client, channelID, botID, botUsername, "Main Bot")
}

func tryEnsureBotViaUserbot(ctx context.Context, channelID, botID int64, botUsername string) (alreadyAdmin bool, err error) {
	if UserBot == nil {
		return false, errors.New("userbot is not initialized")
	}
	cl := UserBot.GetClient()
	if cl == nil {
		return false, errors.New("userbot account is not connected")
	}
	return ensureBotAdminWithClient(ctx, cl, channelID, botID, botUsername, "Userbot")
}

// ensureBotAdminWithClient uses a given gotgproto MTProto client (Main Bot or Userbot)
// to check whether botID is already an admin in channelID, and if not, attempts to
// add/promote @botUsername as an admin.
func ensureBotAdminWithClient(
	ctx context.Context,
	cl *gotgproto.Client,
	channelID, botID int64,
	botUsername, actorName string,
) (alreadyAdmin bool, err error) {
	if cl == nil {
		return false, fmt.Errorf("%s client unavailable", actorName)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	opCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	// Resolve InputChannel via PeerStorage first (has access_hash if cached), else ChannelsGetChannels.
	inputChannel, err := resolveInputChannelForClient(opCtx, cl, channelID)
	if err != nil {
		return false, fmt.Errorf("%s could not access chat %d: %w", actorName, channelID, err)
	}

	// 1. Check if target bot is already an admin/creator in this channel/group.
	if isBotAlreadyAdmin(opCtx, cl, inputChannel, botID) {
		return true, nil
	}

	// 2. Check our own admin status & rights in this channel/group.
	selfPart, err := cl.API().ChannelsGetParticipant(opCtx, &tg.ChannelsGetParticipantRequest{
		Channel:     inputChannel,
		Participant: &tg.InputPeerSelf{},
	})
	if err != nil {
		return false, fmt.Errorf("%s is not a member/admin of this chat: %w", actorName, err)
	}

	canAddAdmins := false
	switch p := selfPart.Participant.(type) {
	case *tg.ChannelParticipantCreator:
		canAddAdmins = true
	case *tg.ChannelParticipantAdmin:
		canAddAdmins = p.AdminRights.AddAdmins
	}
	if !canAddAdmins {
		return false, fmt.Errorf("%s does not have 'Add New Admins' permission in this chat", actorName)
	}

	// 3. Resolve target bot username into InputUser.
	protoCtx := cl.CreateContext()
	botInfo, err := protoCtx.ResolveUsername(botUsername)
	if err != nil {
		return false, fmt.Errorf("%s could not resolve @%s: %w", actorName, botUsername, err)
	}
	inputUser := botInfo.GetInputUser()
	if inputUser == nil {
		return false, fmt.Errorf("%s resolved @%s but got nil InputUser", actorName, botUsername)
	}

	// 4. Promote / add bot as admin.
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
		// In supergroups, Telegram may require inviting the bot before promoting.
		if strings.Contains(strings.ToUpper(err.Error()), "USER_NOT_PARTICIPANT") {
			_, invErr := cl.API().ChannelsInviteToChannel(opCtx, &tg.ChannelsInviteToChannelRequest{
				Channel: inputChannel,
				Users:   []tg.InputUserClass{inputUser},
			})
			if invErr == nil {
				_, err = cl.API().ChannelsEditAdmin(opCtx, adminReq)
			} else {
				return false, fmt.Errorf("%s invite failed: %w", actorName, invErr)
			}
		}
		if err != nil {
			return false, fmt.Errorf("%s failed to add/promote @%s: %w", actorName, botUsername, err)
		}
	}

	if Workers != nil && Workers.log != nil {
		Workers.log.Info("Added/promoted streaming worker bot in course chat",
			zap.String("actor", actorName),
			zap.String("bot", botUsername),
			zap.Int64("channel_id", channelID),
		)
	}
	return false, nil
}

func resolveInputChannelForClient(ctx context.Context, cl *gotgproto.Client, channelID int64) (*tg.InputChannel, error) {
	mtprotoID := normalizeMTProtoChannelID(channelID)

	// Try PeerStorage cache first (preserves AccessHash).
	if cl.PeerStorage != nil {
		for _, candidate := range []int64{channelID, mtprotoID} {
			if peer := cl.PeerStorage.GetInputPeerById(candidate); peer != nil {
				if ch, ok := peer.(*tg.InputPeerChannel); ok && ch.ChannelID != 0 {
					return &tg.InputChannel{
						ChannelID:  ch.ChannelID,
						AccessHash: ch.AccessHash,
					}, nil
				}
			}
		}
	}

	// Fallback: ChannelsGetChannels with raw MTProto ID.
	channelInfos, err := cl.API().ChannelsGetChannels(
		ctx,
		[]tg.InputChannelClass{
			&tg.InputChannel{ChannelID: mtprotoID},
		},
	)
	if err != nil {
		return nil, err
	}
	if len(channelInfos.GetChats()) == 0 {
		return nil, errors.New("channel not found")
	}
	channelChat, ok := channelInfos.GetChats()[0].(*tg.Channel)
	if !ok {
		return nil, errors.New("chat is not a supergroup/channel")
	}
	return channelChat.AsInput(), nil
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
