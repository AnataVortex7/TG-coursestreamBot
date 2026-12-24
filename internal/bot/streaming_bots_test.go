package bot

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	courseSyncUserbotFunc = func(ctx context.Context, channelID, botID int64, botUsername string) (bool, error) {
		ubCalls[channelID]++
		switch channelID {
		case -1001003:
			return false, nil
		case -1001004:
			return false, errors.New("userbot account is not connected")
		default:
			return false, errors.New("unexpected userbot call")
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
