package routes

import (
	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/types"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/celestix/gotgproto"
	"github.com/gin-gonic/gin"
	"github.com/gotd/td/tg"
	"go.uber.org/zap"
)

func TestFetchFileWithWorkerFallback_SecondaryBotNotInChannelFallsBackToMainBot(t *testing.T) {
	origLog := log
	origOrder := getStreamingWorkerOrder
	origFetch := fetchFileFromChannelFn
	defer func() {
		log = origLog
		getStreamingWorkerOrder = origOrder
		fetchFileFromChannelFn = origFetch
	}()
	log = zap.NewNop()

	workerBot := &bot.Worker{
		ID:       2,
		BotToken: "8776518214:WORKER_TOKEN",
		Self:     &tg.User{ID: 8776518214, Username: "picoclow118bot"},
	}
	mainBot := &bot.Worker{
		ID:        1,
		BotToken:  "8897486399:MAIN_TOKEN",
		Self:      &tg.User{ID: 8897486399, Username: "Course989804bot"},
		IsDefault: true,
	}

	getStreamingWorkerOrder = func() []*bot.Worker {
		return []*bot.Worker{workerBot, mainBot}
	}

	var tried []string
	fetchFileFromChannelFn = func(ctx context.Context, w *bot.Worker, messageID int, channelID int64) (*types.File, error) {
		tried = append(tried, w.Self.Username)
		if w.Self.Username == "picoclow118bot" {
			return nil, errors.New("rpcDoRequest: rpc error code 400: CHANNEL_INVALID")
		}
		return &types.File{
			FileName: "lecture01.mp4",
			FileSize: 121828180,
			MimeType: "video/mp4",
		}, nil
	}

	chosen, file, err := fetchFileWithWorkerFallback(context.Background(), "test-watch", 42, -1005925296566)
	if err != nil {
		t.Fatalf("expected fallback to succeed, got err: %v", err)
	}
	if chosen == nil || chosen.Self.Username != "Course989804bot" {
		t.Fatalf("expected Main Bot @Course989804bot to be chosen, got %+v", chosen)
	}
	if chosen.BotToken != "8897486399:MAIN_TOKEN" {
		t.Fatalf("expected Main Bot token for worker payload, got %q", chosen.BotToken)
	}
	if file == nil || file.FileName != "lecture01.mp4" {
		t.Fatalf("unexpected file returned: %+v", file)
	}
	if len(tried) != 2 || tried[0] != "picoclow118bot" || tried[1] != "Course989804bot" {
		t.Fatalf("expected order [picoclow118bot, Course989804bot], got %v", tried)
	}
}

func TestFetchFileWithWorkerFallback_FirstBotSucceedsNoExtraCalls(t *testing.T) {
	origLog := log
	origOrder := getStreamingWorkerOrder
	origFetch := fetchFileFromChannelFn
	defer func() {
		log = origLog
		getStreamingWorkerOrder = origOrder
		fetchFileFromChannelFn = origFetch
	}()
	log = zap.NewNop()

	workerBot := &bot.Worker{
		ID:       2,
		BotToken: "8776518214:WORKER_TOKEN",
		Self:     &tg.User{ID: 8776518214, Username: "picoclow118bot"},
	}
	mainBot := &bot.Worker{
		ID:        1,
		BotToken:  "8897486399:MAIN_TOKEN",
		Self:      &tg.User{ID: 8897486399, Username: "Course989804bot"},
		IsDefault: true,
	}

	getStreamingWorkerOrder = func() []*bot.Worker {
		return []*bot.Worker{workerBot, mainBot}
	}

	calls := 0
	fetchFileFromChannelFn = func(ctx context.Context, w *bot.Worker, messageID int, channelID int64) (*types.File, error) {
		calls++
		return &types.File{FileName: "ok.mp4", FileSize: 1024}, nil
	}

	chosen, _, err := fetchFileWithWorkerFallback(context.Background(), "test-watch", 10, -1001234)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chosen.Self.Username != "picoclow118bot" || calls != 1 {
		t.Fatalf("expected first bot to win in 1 call, got %s in %d calls", chosen.Self.Username, calls)
	}
}

func TestFetchFileWithWorkerFallback_AllBotsFailReturnsError(t *testing.T) {
	origLog := log
	origOrder := getStreamingWorkerOrder
	origFetch := fetchFileFromChannelFn
	defer func() {
		log = origLog
		getStreamingWorkerOrder = origOrder
		fetchFileFromChannelFn = origFetch
	}()
	log = zap.NewNop()

	getStreamingWorkerOrder = func() []*bot.Worker {
		return []*bot.Worker{
			{ID: 1, Self: &tg.User{ID: 1, Username: "bot1"}},
			{ID: 2, Self: &tg.User{ID: 2, Username: "bot2"}},
		}
	}
	fetchFileFromChannelFn = func(ctx context.Context, w *bot.Worker, messageID int, channelID int64) (*types.File, error) {
		return nil, errors.New("CHANNEL_PRIVATE")
	}

	_, _, err := fetchFileWithWorkerFallback(context.Background(), "test-watch", 10, -100999)
	if err == nil {
		t.Fatal("expected error when all bots fail")
	}
}

func TestGetWorkerOrder_RoundRobinAndIncludesFallback(t *testing.T) {
	origWorkers := bot.Workers
	defer func() { bot.Workers = origWorkers }()

	c1 := &gotgproto.Client{}
	c2 := &gotgproto.Client{}
	bot.Workers = &bot.BotWorkers{
		Bots: []*bot.Worker{
			{ID: 1, Client: c1, Self: &tg.User{ID: 1, Username: "mainbot"}, IsDefault: true},
			{ID: 2, Client: c2, Self: &tg.User{ID: 2, Username: "workerbot"}},
		},
	}

	order1 := bot.GetWorkerOrder()
	order2 := bot.GetWorkerOrder()
	if len(order1) != 2 || len(order2) != 2 {
		t.Fatalf("expected 2 workers in each order, got %d and %d", len(order1), len(order2))
	}
	if order1[0].ID == order2[0].ID {
		t.Fatalf("expected round-robin rotation across calls, got first=%d then %d", order1[0].ID, order2[0].ID)
	}
	if order1[0].ID == order1[1].ID || order2[0].ID == order2[1].ID {
		t.Fatalf("expected distinct fallback worker in order")
	}
}

func TestHandleWorkerStreamCheck_ActiveAndInactive(t *testing.T) {
	gin.SetMode(gin.TestMode)
	origLog := log
	log = zap.NewNop()
	defer func() { log = origLog }()

	secret := os.Getenv("STREAM_SECRET")
	uid := "6b2ac9c253cb7629e8272b5d"
	activeStreamKeys.Delete(uid)
	defer activeStreamKeys.Delete(uid)

	r := gin.New()
	r.GET("/api/worker/stream-check", handleWorkerStreamCheck)

	check := func(key string) bool {
		req := httptest.NewRequest(http.MethodGet, "/api/worker/stream-check?uid="+uid+"&key="+key, nil)
		req.Header.Set("X-Worker-Secret", secret)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
		}
		var body struct {
			Active bool `json:"active"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode error: %v", err)
		}
		return body.Active
	}

	// 1. Not registered yet -> inactive
	if check("key1") {
		t.Fatal("expected inactive when no key in memory")
	}
	// 2. Registered -> matching key is active, wrong key is inactive
	activeStreamKeys.Store(uid, "key1")
	if !check("key1") {
		t.Fatal("expected active for matching key1")
	}
	if check("old-key") {
		t.Fatal("expected inactive for mismatched key")
	}
}
