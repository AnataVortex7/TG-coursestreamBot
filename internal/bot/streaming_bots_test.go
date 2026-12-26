package bot

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"go.uber.org/zap"
	"time"
	"sync"
	"EverythingSuckz/fsb/internal/db"

	"EverythingSuckz/fsb/internal/commands"
	"github.com/celestix/gotgproto"
	"github.com/gotd/td/tg"
)

func TestValidateBotTokenFormat(t *testing.T) {
	if err := ValidateBotTokenFormat("123456789:AAH1234567890abcdefghijXYZ9"); err != nil {
		t.Fatalf("expected valid token, got error: %v", err)
	}
	for _, bad := range []string{"", "   ", "abc:def", "123:short", "123456789"} {
		if err := ValidateBotTokenFormat(bad); err == nil {
			t.Errorf("expected error for invalid token %q, got nil", bad)
		}
	}
}

func TestVerifyBotToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/bot111111111:AAHvalidToken123456789012345/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":111111111,"is_bot":true,"first_name":"Stream Helper 1","username":"StreamHelper1Bot"}}`))
		case strings.Contains(r.URL.Path, "/bot222222222:AAHbadToken12345678901234567/getMe"):
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
		case strings.Contains(r.URL.Path, "/bot333333333:AAHnotABot123456789012345678/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":333333333,"is_bot":false,"first_name":"Human","username":"human"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Not Found"}`))
		}
	}))
	defer srv.Close()

	oldBase := telegramAPIBaseURL
	oldClient := telegramHTTPClient
	telegramAPIBaseURL = srv.URL
	telegramHTTPClient = srv.Client()
	defer func() {
		telegramAPIBaseURL = oldBase
		telegramHTTPClient = oldClient
	}()

	info, err := VerifyBotToken(context.Background(), "111111111:AAHvalidToken123456789012345")
	if err != nil {
		t.Fatalf("expected success, got error: %v", err)
	}
	if info.BotID != 111111111 || info.Username != "StreamHelper1Bot" || info.FirstName != "Stream Helper 1" {
		t.Fatalf("unexpected verified info: %+v", info)
	}

	if _, err := VerifyBotToken(context.Background(), "222222222:AAHbadToken12345678901234567"); err == nil || !strings.Contains(err.Error(), "Unauthorized") {
		t.Fatalf("expected Unauthorized error, got: %v", err)
	}

	if _, err := VerifyBotToken(context.Background(), "333333333:AAHnotABot123456789012345678"); err == nil {
		t.Fatal("expected error for non-bot account, got nil")
	}
}

func TestEnsureBotInAllCourseGroups_MainFallbackAndManual(t *testing.T) {
	oldList := courseSyncListTargetsFunc
	oldMain := courseSyncMainBotFunc
	oldUB := courseSyncUserbotFunc
	oldDelay := courseSyncDelay
	defer func() {
		courseSyncListTargetsFunc = oldList
		courseSyncMainBotFunc = oldMain
		courseSyncUserbotFunc = oldUB
		courseSyncDelay = oldDelay
	}()

	courseSyncDelay = 0
	courseSyncListTargetsFunc = func() ([]syncTargetChat, error) {
		return []syncTargetChat{
			{ChannelID: -1001001, Title: "Course A (Already Admin)"},
			{ChannelID: -1001002, Title: "Course B (Main Bot Adds)"},
			{ChannelID: -1001003, Title: "Course C (Userbot Fallback)"},
			{ChannelID: -1001004, Title: "Course D (Manual Required)"},
		}, nil
	}

	ubCalls := map[int64]int{}
	courseSyncMainBotFunc = func(ctx context.Context, channelID, botID int64, botUsername string) (bool, error) {
		switch channelID {
		case -1001001:
			return true, nil
		case -1001002:
			return false, nil
		case -1001003:
			return false, errors.New("BOT_METHOD_INVALID")
		case -1001004:
			return false, errors.New("CHAT_ADMIN_REQUIRED")
		default:
			return false, errors.New("unknown")
		}
	}
	courseSyncUserbotFunc = func(ctx context.Context, channelID, botID int64, botUsername string) (bool, string, error) {
		ubCalls[channelID]++
		switch channelID {
		case -1001003:
			return false, "System Userbot (@sys)", nil
		case -1001004:
			return false, "", errors.New("userbot account is not connected")
		default:
			return false, "", errors.New("unexpected userbot call")
		}
	}

	summary, err := EnsureBotInAllCourseGroups(context.Background(), 999888, "@StreamHelperBot")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if summary.BotUsername != "StreamHelperBot" {
		t.Errorf("expected stripped username StreamHelperBot, got %q", summary.BotUsername)
	}
	if summary.TotalGroups != 4 || summary.AlreadyAdmin != 1 || summary.AddedByMainBot != 1 || summary.AddedByUserbot != 1 || summary.ManualRequired != 1 {
		t.Fatalf("unexpected counts: %+v", summary)
	}
	if ubCalls[-1001001] != 0 || ubCalls[-1001002] != 0 {
		t.Errorf("userbot should NOT be called when main bot already confirmed/added: %+v", ubCalls)
	}
	if ubCalls[-1001003] != 1 || ubCalls[-1001004] != 1 {
		t.Errorf("expected userbot fallback on failed channels, got: %+v", ubCalls)
	}
	if !summary.ManualActionRequired {
		t.Fatal("expected ManualActionRequired=true")
	}
	if !strings.Contains(summary.ManualMessage, "@StreamHelperBot") || !strings.Contains(summary.ManualMessage, "Course D (Manual Required)") {
		t.Errorf("ManualMessage missing bot or course name: %q", summary.ManualMessage)
	}
	last := summary.Results[3]
	if last.Status != SyncStatusManualRequired || !strings.Contains(last.ManualInstruction, "Add @StreamHelperBot manually") && !strings.Contains(last.ManualInstruction, "add @StreamHelperBot manually") {
		t.Errorf("unexpected manual result: %+v", last)
	}
}

func TestBotWorkersPoolSafetyAndRemoval(t *testing.T) {
	pool := &BotWorkers{Bots: make([]*Worker, 0)}

	// Empty pool should not panic
	oldWorkers := Workers
	Workers = pool
	defer func() { Workers = oldWorkers }()

	if w := GetNextWorker(); w != nil {
		t.Fatalf("expected nil from empty pool, got %v", w)
	}

	pool.Bots = append(pool.Bots,
		&Worker{ID: 1, Self: &tg.User{ID: 100, Username: "MainBot"}, BotToken: "100:main", IsDefault: true, AddedBy: "main"},
		&Worker{ID: 2, Self: &tg.User{ID: 200, Username: "Worker1Bot"}, BotToken: "200:w1", IsDefault: false, AddedBy: "admin"},
	)

	// Round-robin works
	w1 := GetNextWorker()
	w2 := GetNextWorker()
	if w1 == nil || w2 == nil || w1.Self.ID == w2.Self.ID {
		t.Fatalf("expected round-robin across 2 bots, got %v and %v", w1, w2)
	}

	// Refuses to remove main bot
	if _, err := pool.RemoveByBotID(100); err == nil {
		t.Fatal("expected error when removing main bot")
	}

	// Removes worker bot cleanly
	removed, err := pool.RemoveByBotID(200)
	if err != nil || !removed {
		t.Fatalf("expected worker removal success, got removed=%v err=%v", removed, err)
	}
	if len(pool.ListSnapshot()) != 1 {
		t.Fatalf("expected 1 remaining bot, got %d", len(pool.ListSnapshot()))
	}
}

func TestIsInvalidBotTokenErr(t *testing.T) {
	positives := []string{
		"bot token verification failed: Unauthorized",
		"rpc error code 401: ACCESS_TOKEN_EXPIRED",
		"rpc error code 400: ACCESS_TOKEN_INVALID",
		"AUTH_KEY_UNREGISTERED",
		"USER_DEACTIVATED",
	}
	for _, msg := range positives {
		if !IsInvalidBotTokenErr(errors.New(msg)) {
			t.Errorf("expected IsInvalidBotTokenErr=true for %q", msg)
		}
	}
	negatives := []string{
		"context deadline exceeded",
		"connection reset by peer",
		"EOF",
	}
	for _, msg := range negatives {
		if IsInvalidBotTokenErr(errors.New(msg)) {
			t.Errorf("expected IsInvalidBotTokenErr=false for transient error %q", msg)
		}
	}
}

func TestHumanizeTelegramSyncError(t *testing.T) {
	msg1 := humanizeTelegramSyncError("Main Bot", "picoclow118bot", errors.New("rpcDoRequest: rpc error code 403: CHAT_ADMIN_INVITE_REQUIRED"))
	if !strings.Contains(msg1, "Telegram does not allow a Bot") || !strings.Contains(msg1, "@picoclow118bot") {
		t.Errorf("unexpected humanized CHAT_ADMIN_INVITE_REQUIRED: %q", msg1)
	}
	msg2 := humanizeTelegramSyncError("Userbot", "picoclow118bot", errors.New("rpcDoRequest: rpc error code 400: CHANNEL_INVALID"))
	if !strings.Contains(msg2, "not a member") {
		t.Errorf("unexpected humanized CHANNEL_INVALID: %q", msg2)
	}
}

func TestEnsureBotInAllCourseGroups_MultiUserbotAutoSelectionAndUserAccess(t *testing.T) {
	oldList := courseSyncListTargetsFunc
	oldMain := courseSyncMainBotFunc
	oldUB := courseSyncUserbotFunc
	oldListUBs := listLiveUserbotsFunc
	oldSingleUB := trySingleUserbotFunc
	oldDelay := courseSyncDelay
	defer func() {
		courseSyncListTargetsFunc = oldList
		courseSyncMainBotFunc = oldMain
		courseSyncUserbotFunc = oldUB
		listLiveUserbotsFunc = oldListUBs
		trySingleUserbotFunc = oldSingleUB
		courseSyncDelay = oldDelay
	}()

	courseSyncDelay = 0
	// Use the REAL multi-userbot dispatcher (tryEnsureBotViaAnyUserbot) with mocked userbot sessions!
	courseSyncUserbotFunc = tryEnsureBotViaAnyUserbot

	courseSyncListTargetsFunc = func() ([]syncTargetChat, error) {
		return []syncTargetChat{
			{ChannelID: -1005001, Title: "Course 1 (Only Userbot #2 is Admin)"},
			{ChannelID: -1005002, Title: "Course 2 Supergroup (Userbot #3 Member Invite + MainBot Promote)"},
			{ChannelID: -1005003, Title: "Course 3 Broadcast Channel (Userbot #3 Subscriber Only)"},
			{ChannelID: -1005004, Title: "Course 4 (No Userbot is Member)"},
		}, nil
	}

	// Main Bot fails on all 4 with Telegram's bot-cannot-add-bot rule
	courseSyncMainBotFunc = func(ctx context.Context, channelID, botID int64, botUsername string) (bool, error) {
		return false, errors.New("Telegram does not allow a Bot (Main Bot) to add another bot")
	}

	// 3 available live userbot sessions
	listLiveUserbotsFunc = func() []commands.LiveUserbotAccount {
		return []commands.LiveUserbotAccount{
			{Key: "system", Label: "System Userbot (@sys)", UserID: 1001},
			{Key: "user_2", Label: "Userbot (@rahul)", UserID: 1002},
			{Key: "user_3", Label: "Userbot (@member_only)", UserID: 1003},
		}
	}

	trySingleUserbotFunc = func(ctx context.Context, acc commands.LiveUserbotAccount, channelID, botID int64, botUsername string) UserbotAttemptOutcome {
		switch channelID {
		case -1005001:
			// Only Userbot #2 (@rahul) is in this group as Admin!
			if acc.UserID == 1002 {
				return UserbotAttemptOutcome{InChat: true, Succeeded: true, AccountNote: acc.Label}
			}
			return UserbotAttemptOutcome{InChat: false}
		case -1005002:
			// Only Userbot #3 (@member_only) is in this supergroup (normal user access -> invites + Main Bot promotes!)
			if acc.UserID == 1003 {
				return UserbotAttemptOutcome{InChat: true, Succeeded: true, AccountNote: acc.Label + " (invited) + Main Bot (promoted to Admin)"}
			}
			return UserbotAttemptOutcome{InChat: false}
		case -1005003:
			// Broadcast channel: Userbot #3 is subscriber-only -> cannot add bot to Broadcast Channel
			if acc.UserID == 1003 {
				return UserbotAttemptOutcome{
					InChat: true,
					Err:    errors.New(acc.Label + " has only member/subscriber access in this Broadcast Channel — Telegram requires Admin ('Add New Admins') to add bots to channels"),
				}
			}
			return UserbotAttemptOutcome{InChat: false}
		case -1005004:
			// None of the 3 userbots are in this chat
			return UserbotAttemptOutcome{InChat: false}
		default:
			return UserbotAttemptOutcome{InChat: false}
		}
	}

	summary, err := EnsureBotInAllCourseGroups(context.Background(), 8776518214, "picoclow118bot")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if summary.TotalGroups != 4 || summary.AddedByUserbot != 2 || summary.ManualRequired != 2 {
		t.Fatalf("unexpected summary counts: %+v", summary)
	}
	if summary.Results[0].Status != SyncStatusAddedByUserbot || summary.Results[0].AddedByAccount != "Userbot (@rahul)" {
		t.Errorf("Course 1 should pick Userbot (@rahul), got: %+v", summary.Results[0])
	}
	if summary.Results[1].Status != SyncStatusAddedByUserbot || !strings.Contains(summary.Results[1].AddedByAccount, "invited") {
		t.Errorf("Course 2 should succeed via member invite + promote, got: %+v", summary.Results[1])
	}
	if summary.Results[2].Status != SyncStatusManualRequired || !strings.Contains(summary.Results[2].UserbotError, "Broadcast Channel") {
		t.Errorf("Course 3 should clearly report Broadcast Channel admin requirement, got: %+v", summary.Results[2])
	}
	if summary.Results[3].Status != SyncStatusManualRequired || !strings.Contains(summary.Results[3].UserbotError, "None of the 3 connected Userbot") {
		t.Errorf("Course 4 should clearly report 3 checked userbots, got: %+v", summary.Results[3])
	}
}

func TestStartWorkers_RecordsTimeoutAndMTProtoErrorsInDB(t *testing.T) {
	origWorkers := Workers
	origStart := startWorkerFunc
	origTimeout := workerStartTimeout
	origListDB := listStreamingBotsDBFunc
	origUpdDB := updateStreamingBotStatusFunc
	hangRelease := make(chan struct{})
	hangDone := make(chan struct{})
	defer func() {
		close(hangRelease)
		<-hangDone
		Workers = origWorkers
		startWorkerFunc = origStart
		workerStartTimeout = origTimeout
		listStreamingBotsDBFunc = origListDB
		updateStreamingBotStatusFunc = origUpdDB
	}()

	Workers = &BotWorkers{Bots: make([]*Worker, 0)}
	workerStartTimeout = 80 * time.Millisecond

	tokOK := "101010101:AAHokWorkerToken123456789012345678"
	tokFlood := "202020202:AAHfloodWorkerToken123456789012345"
	tokHang := "303030303:AAHhangWorkerToken1234567890123456"

	listStreamingBotsDBFunc = func() ([]*db.StreamingBot, error) {
		return []*db.StreamingBot{
			{BotID: 101010101, Username: "OkBot", Token: tokOK, AddedBy: "admin", Enabled: true},
			{BotID: 202020202, Username: "FloodBot", Token: tokFlood, AddedBy: "admin", Enabled: true},
			{BotID: 303030303, Username: "HangBot", Token: tokHang, AddedBy: "admin", Enabled: true},
		}, nil
	}

	var mu sync.Mutex
	statuses := map[int64]string{}
	errs := map[int64]string{}
	updateStreamingBotStatusFunc = func(botID int64, status, lastErr string) error {
		mu.Lock()
		defer mu.Unlock()
		statuses[botID] = status
		errs[botID] = lastErr
		return nil
	}

	startWorkerFunc = func(l *zap.Logger, botToken string, index int) (*gotgproto.Client, error) {
		switch botToken {
		case tokOK:
			return &gotgproto.Client{Self: &tg.User{ID: 101010101, Username: "OkBot"}}, nil
		case tokFlood:
			return nil, errors.New("rpc error code 420: FLOOD_WAIT (120)")
		case tokHang:
			<-hangRelease
			close(hangDone)
			return nil, errors.New("late finish")
		default:
			return nil, errors.New("unknown token")
		}
	}

	_, err := StartWorkers(zap.NewNop())
	if err != nil {
		t.Fatalf("StartWorkers failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if statuses[101010101] != db.TokenStatusValid || errs[101010101] != "" {
		t.Fatalf("expected OkBot valid with empty error, got status=%q err=%q", statuses[101010101], errs[101010101])
	}
	if statuses[202020202] == db.TokenStatusInvalid {
		t.Fatalf("transient FLOOD_WAIT must not mark FloodBot as invalid")
	}
	if !strings.Contains(errs[202020202], "FLOOD_WAIT (120)") {
		t.Fatalf("expected FloodBot last_error to contain FLOOD_WAIT (120), got %q", errs[202020202])
	}
	if !strings.Contains(errs[303030303], "MTProto startup timed out") {
		t.Fatalf("expected HangBot last_error to record startup timeout, got %q", errs[303030303])
	}

	// Only OkBot should be online in the worker pool
	snap := Workers.ListSnapshot()
	if len(snap) != 1 || snap[0].Self == nil || snap[0].Self.ID != 101010101 {
		t.Fatalf("expected only OkBot online in pool, got %d workers", len(snap))
	}
}
