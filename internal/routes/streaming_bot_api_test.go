package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/db"

	"github.com/celestix/gotgproto"
	"github.com/gin-gonic/gin"
	"github.com/gotd/td/tg"
)

func TestStreamingBotAdminHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)

	oldWorkers := bot.Workers
	bot.Workers = &bot.BotWorkers{
		Bots: []*bot.Worker{
			{
				ID:        1,
				Self:      &tg.User{ID: 777001, Username: "MainCourseBot", FirstName: "Main Bot"},
				BotToken:  "777001:AAHmainSecretToken1234567890",
				IsDefault: true,
				AddedBy:   "main",
			},
		},
	}
	defer func() { bot.Workers = oldWorkers }()

	r := gin.New()
	r.GET("/list", handleAdminStreamingBotList)
	r.POST("/add", handleAdminStreamingBotAdd)
	r.DELETE("/remove", handleAdminStreamingBotRemove)

	// 1. GET /list returns main bot with masked token (never raw secret)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/list", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /list status = %d, body = %s", w.Code, w.Body.String())
	}
	var listResp struct {
		OK   bool               `json:"ok"`
		Bots []streamingBotView `json:"bots"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("failed to decode /list: %v", err)
	}
	if !listResp.OK || len(listResp.Bots) != 1 || listResp.Bots[0].Username != "MainCourseBot" {
		t.Fatalf("unexpected /list response: %+v", listResp)
	}
	if listResp.Bots[0].MaskedToken == "777001:AAHmainSecretToken1234567890" {
		t.Fatal("raw bot token must never be returned by /list")
	}

	// 2. POST /add rejects malformed bot token
	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/add", bytes.NewBufferString(`{"bot_token":"not-a-valid-token"}`))
	req2.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid token, got %d (%s)", w2.Code, w2.Body.String())
	}

	// 3. DELETE /remove refuses to remove main bot
	w3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodDelete, "/remove", bytes.NewBufferString(`{"bot_id":777001}`))
	req3.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w3, req3)
	if w3.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when removing main bot, got %d (%s)", w3.Code, w3.Body.String())
	}
}

// TestStreamingBotFullMockLifecycle runs a complete end-to-end simulation on mock data:
// Add Bot 1 & Bot 2 -> Verify -> Save permanently -> Sync across 4 courses (Already Admin,
// Main Bot, Userbot fallback, Manual Add) -> Round-robin streaming -> Revoke Bot 2 token ->
// Check Tokens (auto-ejects Bot 2 from pool & marks invalid) -> Remove All Invalid ->
// Manual Re-sync Bot 1 -> Remove Bot 1 -> Guard Main Bot removal.
func TestStreamingBotFullMockLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// Save & restore global hooks
	origWorkers := bot.Workers
	origListDB := sbotListDB
	origGetDB := sbotGetByIDDB
	origUpsertDB := sbotUpsertDB
	origStatusDB := sbotUpdateStatusDB
	origDeleteDB := sbotDeleteDB
	origDeleteInvDB := sbotDeleteInvalidDB
	origVerify := sbotVerifyToken
	origEnsure := sbotEnsureCourses
	origAddPool := sbotAddToPool
	defer func() {
		bot.Workers = origWorkers
		sbotListDB = origListDB
		sbotGetByIDDB = origGetDB
		sbotUpsertDB = origUpsertDB
		sbotUpdateStatusDB = origStatusDB
		sbotDeleteDB = origDeleteDB
		sbotDeleteInvalidDB = origDeleteInvDB
		sbotVerifyToken = origVerify
		sbotEnsureCourses = origEnsure
		sbotAddToPool = origAddPool
	}()

	// Mock in-memory MongoDB store
	var dbMu sync.Mutex
	mockDB := map[int64]*db.StreamingBot{}

	sbotListDB = func() ([]*db.StreamingBot, error) {
		dbMu.Lock()
		defer dbMu.Unlock()
		out := make([]*db.StreamingBot, 0, len(mockDB))
		for _, b := range mockDB {
			cp := *b
			out = append(out, &cp)
		}
		return out, nil
	}
	sbotGetByIDDB = func(botID int64) (*db.StreamingBot, error) {
		dbMu.Lock()
		defer dbMu.Unlock()
		if b, ok := mockDB[botID]; ok {
			cp := *b
			return &cp, nil
		}
		return nil, nil
	}
	sbotUpsertDB = func(b *db.StreamingBot) error {
		dbMu.Lock()
		defer dbMu.Unlock()
		cp := *b
		if cp.AddedAt.IsZero() {
			cp.AddedAt = time.Now().UTC()
		}
		mockDB[cp.BotID] = &cp
		return nil
	}
	sbotUpdateStatusDB = func(botID int64, status, lastErr string) error {
		dbMu.Lock()
		defer dbMu.Unlock()
		if b, ok := mockDB[botID]; ok {
			b.TokenStatus = status
			b.LastError = lastErr
			now := time.Now().UTC()
			b.LastCheckedAt = &now
		}
		return nil
	}
	sbotDeleteDB = func(botID int64) error {
		dbMu.Lock()
		defer dbMu.Unlock()
		delete(mockDB, botID)
		return nil
	}
	sbotDeleteInvalidDB = func() (int64, error) {
		dbMu.Lock()
		defer dbMu.Unlock()
		var n int64
		for id, b := range mockDB {
			if b.TokenStatus == db.TokenStatusInvalid {
				delete(mockDB, id)
				n++
			}
		}
		return n, nil
	}

	// Mock Telegram tokens state (Bot 2 will be revoked mid-test!)
	tok1 := "111111111:AAHstreamWorkerOneToken1234567890"
	tok2 := "222222222:AAHstreamWorkerTwoToken1234567890"
	tokMain := "777001000:AAHmainBotToken123456789012345678"
	bot2Revoked := false

	sbotVerifyToken = func(ctx context.Context, token string) (*bot.VerifiedBotInfo, error) {
		switch token {
		case tokMain:
			return &bot.VerifiedBotInfo{BotID: 777001000, Username: "MainCourseBot", FirstName: "Main Bot"}, nil
		case tok1:
			return &bot.VerifiedBotInfo{BotID: 111111111, Username: "StreamBot1", FirstName: "Stream Bot 1"}, nil
		case tok2:
			if bot2Revoked {
				return nil, errors.New("bot token verification failed (HTTP 401): Unauthorized")
			}
			return &bot.VerifiedBotInfo{BotID: 222222222, Username: "StreamBot2", FirstName: "Stream Bot 2"}, nil
		default:
			return nil, errors.New("bot token verification failed (HTTP 404): Not Found")
		}
	}

	// Mock live MTProto pool (Main Bot already loaded)
	dummyMainClient := &gotgproto.Client{}
	bot.Workers = &bot.BotWorkers{
		Bots: []*bot.Worker{
			{
				ID:        1,
				Client:    dummyMainClient,
				Self:      &tg.User{ID: 777001000, Username: "MainCourseBot", FirstName: "Main Bot"},
				BotToken:  tokMain,
				IsDefault: true,
				AddedBy:   "main",
			},
		},
	}

	nextPoolID := 2
	sbotAddToPool = func(token, source string) (*bot.Worker, error) {
		info, err := sbotVerifyToken(context.Background(), token)
		if err != nil {
			return nil, err
		}
		for _, existing := range bot.Workers.ListSnapshot() {
			if existing != nil && existing.Self != nil && existing.Self.ID == info.BotID {
				return existing, nil
			}
		}
		w := &bot.Worker{
			ID:        nextPoolID,
			Client:    nil, // nil so RemoveByBotID won't call nil-internals Stop()
			Self:      &tg.User{ID: info.BotID, Username: info.Username, FirstName: info.FirstName},
			BotToken:  token,
			IsDefault: false,
			AddedBy:   source,
		}
		nextPoolID++
		bot.Workers.Bots = append(bot.Workers.Bots, w)
		return w, nil
	}

	// Mock course sync covering all 4 outcomes
	sbotEnsureCourses = func(ctx context.Context, botID int64, botUsername string) (*bot.CourseSyncSummary, error) {
		return &bot.CourseSyncSummary{
			BotID:                botID,
			BotUsername:          botUsername,
			TotalGroups:          4,
			AlreadyAdmin:         1,
			AddedByMainBot:       1,
			AddedByUserbot:       1,
			ManualRequired:       1,
			ManualActionRequired: true,
			ManualMessage:        "Could not auto-add @" + botUsername + " to 1 group(s) via Main Bot or Userbot fallback. Please add @" + botUsername + " manually as Admin in: Polity Batch (-1009994)",
			Results: []bot.CourseGroupSyncResult{
				{ChannelID: -1009991, Title: "History Batch", Status: bot.SyncStatusAlreadyAdmin},
				{ChannelID: -1009992, Title: "Geography Batch", Status: bot.SyncStatusAddedByMainBot},
				{ChannelID: -1009993, Title: "Economics Batch", Status: bot.SyncStatusAddedByUserbot, MainBotError: "BOT_METHOD_INVALID"},
				{ChannelID: -1009994, Title: "Polity Batch", Status: bot.SyncStatusManualRequired, MainBotError: "CHAT_ADMIN_REQUIRED", UserbotError: "userbot not connected", ManualInstruction: "Please add @" + botUsername + " manually as Admin"},
			},
		}, nil
	}

	r := gin.New()
	r.GET("/list", handleAdminStreamingBotList)
	r.POST("/add", handleAdminStreamingBotAdd)
	r.POST("/check", handleAdminStreamingBotCheck)
	r.POST("/sync", handleAdminStreamingBotSync)
	r.DELETE("/remove", handleAdminStreamingBotRemove)
	r.DELETE("/remove-invalid", handleAdminStreamingBotRemoveInvalid)

	doReq := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)
		return rec
	}

	// Step 1: Add Bot 1 -> verified, saved in DB, added to pool, synced across 4 courses
	res1 := doReq(http.MethodPost, "/add", `{"bot_token":"`+tok1+`","auto_add_courses":true}`)
	if res1.Code != http.StatusOK {
		t.Fatalf("Step 1 Add Bot 1 failed: %d %s", res1.Code, res1.Body.String())
	}
	var add1 struct {
		OK   bool                   `json:"ok"`
		Bot  streamingBotView       `json:"bot"`
		Sync *bot.CourseSyncSummary `json:"sync"`
	}
	if err := json.Unmarshal(res1.Body.Bytes(), &add1); err != nil || !add1.OK {
		t.Fatalf("Step 1 decode failed: %v %s", err, res1.Body.String())
	}
	if add1.Bot.Username != "StreamBot1" || !add1.Sync.ManualActionRequired || add1.Sync.AddedByUserbot != 1 {
		t.Fatalf("Step 1 unexpected add response: %+v / %+v", add1.Bot, add1.Sync)
	}
	if strings.Contains(res1.Body.String(), tok1) {
		t.Fatal("Step 1 leaked raw bot token in JSON response")
	}

	// Step 2: Add Bot 2 -> verified & saved
	res2 := doReq(http.MethodPost, "/add", `{"bot_token":"`+tok2+`","auto_add_courses":true}`)
	if res2.Code != http.StatusOK {
		t.Fatalf("Step 2 Add Bot 2 failed: %d %s", res2.Code, res2.Body.String())
	}

	// Step 3: Verify round-robin uses all 3 bots (Main + Bot 1 + Bot 2)
	seenRR := map[int64]bool{}
	for i := 0; i < 6; i++ {
		w := bot.GetNextWorker()
		if w == nil || w.Self == nil {
			t.Fatal("Step 3 GetNextWorker returned nil")
		}
		seenRR[w.Self.ID] = true
	}
	if !seenRR[777001000] || !seenRR[111111111] || !seenRR[222222222] {
		t.Fatalf("Step 3 round-robin missed bots: %+v", seenRR)
	}

	// Step 4: Reject Main Bot duplicate token
	resDup := doReq(http.MethodPost, "/add", `{"bot_token":"`+tokMain+`"}`)
	if resDup.Code != http.StatusBadRequest {
		t.Fatalf("Step 4 expected 400 for Main Bot duplicate, got %d", resDup.Code)
	}

	// Step 5: Simulate Bot 2 token getting revoked -> call POST /check
	bot2Revoked = true
	resCheck := doReq(http.MethodPost, "/check", `{}`)
	if resCheck.Code != http.StatusOK {
		t.Fatalf("Step 5 POST /check failed: %d %s", resCheck.Code, resCheck.Body.String())
	}
	var chk struct {
		OK           bool `json:"ok"`
		Checked      int  `json:"checked"`
		ValidCount   int  `json:"valid_count"`
		InvalidCount int  `json:"invalid_count"`
	}
	_ = json.Unmarshal(resCheck.Body.Bytes(), &chk)
	if !chk.OK || chk.Checked != 2 || chk.ValidCount != 1 || chk.InvalidCount != 1 {
		t.Fatalf("Step 5 unexpected check counts: %+v (%s)", chk, resCheck.Body.String())
	}
	// Bot 2 must have been automatically ejected from live streaming pool!
	for _, w := range bot.Workers.ListSnapshot() {
		if w.Self != nil && w.Self.ID == 222222222 {
			t.Fatal("Step 5 invalid Bot 2 was NOT ejected from live streaming pool")
		}
	}

	// Step 6: GET /list reflects invalid_count = 1 and Bot 2 status = "invalid"
	resList := doReq(http.MethodGet, "/list", "")
	var lst struct {
		OK           bool               `json:"ok"`
		InvalidCount int                `json:"invalid_count"`
		Bots         []streamingBotView `json:"bots"`
	}
	_ = json.Unmarshal(resList.Body.Bytes(), &lst)
	if !lst.OK || lst.InvalidCount != 1 {
		t.Fatalf("Step 6 expected invalid_count=1, got %+v", lst)
	}

	// Step 7: DELETE /remove-invalid purges Bot 2 while keeping Bot 1
	resPurge := doReq(http.MethodDelete, "/remove-invalid", "")
	if resPurge.Code != http.StatusOK {
		t.Fatalf("Step 7 remove-invalid failed: %d %s", resPurge.Code, resPurge.Body.String())
	}
	var purgeResp struct {
		OK           bool  `json:"ok"`
		RemovedCount int64 `json:"removed_count"`
	}
	_ = json.Unmarshal(resPurge.Body.Bytes(), &purgeResp)
	if !purgeResp.OK || purgeResp.RemovedCount != 1 {
		t.Fatalf("Step 7 expected removed_count=1, got %+v", purgeResp)
	}
	if _, stillInDB := mockDB[222222222]; stillInDB {
		t.Fatal("Step 7 Bot 2 still present in DB after remove-invalid")
	}
	if _, ok := mockDB[111111111]; !ok {
		t.Fatal("Step 7 valid Bot 1 was wrongly deleted by remove-invalid")
	}

	// Step 8: POST /sync re-syncs Bot 1 cleanly
	resSync := doReq(http.MethodPost, "/sync", `{"bot_id":111111111}`)
	if resSync.Code != http.StatusOK {
		t.Fatalf("Step 8 POST /sync failed: %d %s", resSync.Code, resSync.Body.String())
	}

	// Step 9: DELETE /remove removes Bot 1 cleanly
	resRm := doReq(http.MethodDelete, "/remove", `{"bot_id":111111111}`)
	if resRm.Code != http.StatusOK {
		t.Fatalf("Step 9 DELETE /remove failed: %d %s", resRm.Code, resRm.Body.String())
	}
	if len(mockDB) != 0 || len(bot.Workers.ListSnapshot()) != 1 {
		t.Fatalf("Step 9 expected empty DB and only Main Bot in pool, got db=%d pool=%d", len(mockDB), len(bot.Workers.ListSnapshot()))
	}
}

func TestStreamingBotAsyncSyncAndMissingChannels(t *testing.T) {
	gin.SetMode(gin.TestMode)

	origWorkers := bot.Workers
	origListDB := sbotListDB
	origGetDB := sbotGetByIDDB
	origUpsertDB := sbotUpsertDB
	origVerify := sbotVerifyToken
	origEnsure := sbotEnsureCourses
	origAddPool := sbotAddToPool
	defer func() {
		bot.Workers = origWorkers
		sbotListDB = origListDB
		sbotGetByIDDB = origGetDB
		sbotUpsertDB = origUpsertDB
		sbotVerifyToken = origVerify
		sbotEnsureCourses = origEnsure
		sbotAddToPool = origAddPool
		sbotSyncMu.Lock()
		sbotSyncStates = map[int64]*streamingBotSyncState{}
		sbotSyncMu.Unlock()
	}()

	bot.Workers = &bot.BotWorkers{
		Bots: []*bot.Worker{
			{ID: 1, Client: &gotgproto.Client{}, Self: &tg.User{ID: 777001000, Username: "MainCourseBot"}, BotToken: "777001000:AAHmainTokenSecret1234567890", IsDefault: true, AddedBy: "main"},
		},
	}

	var dbMu sync.Mutex
	mockDB := map[int64]*db.StreamingBot{}
	sbotListDB = func() ([]*db.StreamingBot, error) {
		dbMu.Lock()
		defer dbMu.Unlock()
		var out []*db.StreamingBot
		for _, b := range mockDB {
			cp := *b
			out = append(out, &cp)
		}
		return out, nil
	}
	sbotGetByIDDB = func(id int64) (*db.StreamingBot, error) {
		dbMu.Lock()
		defer dbMu.Unlock()
		if b, ok := mockDB[id]; ok {
			cp := *b
			return &cp, nil
		}
		return nil, nil
	}
	sbotUpsertDB = func(b *db.StreamingBot) error {
		dbMu.Lock()
		defer dbMu.Unlock()
		cp := *b
		mockDB[b.BotID] = &cp
		return nil
	}
	sbotVerifyToken = func(ctx context.Context, tok string) (*bot.VerifiedBotInfo, error) {
		return &bot.VerifiedBotInfo{BotID: 333333333, Username: "AsyncStreamBot", FirstName: "Async Bot"}, nil
	}
	sbotAddToPool = func(tok, source string) (*bot.Worker, error) {
		w := &bot.Worker{ID: 2, Client: &gotgproto.Client{}, Self: &tg.User{ID: 333333333, Username: "AsyncStreamBot", FirstName: "Async Bot"}, BotToken: tok, AddedBy: source}
		bot.Workers.Bots = append(bot.Workers.Bots, w)
		return w, nil
	}
	sbotEnsureCourses = func(ctx context.Context, botID int64, botUsername string) (*bot.CourseSyncSummary, error) {
		time.Sleep(40 * time.Millisecond)
		return &bot.CourseSyncSummary{
			BotID:                botID,
			BotUsername:          botUsername,
			TotalGroups:          3,
			AlreadyAdmin:         1,
			ManualRequired:       2,
			ManualActionRequired: true,
			Results: []bot.CourseGroupSyncResult{
				{ChannelID: -100101, Title: "History Batch", Status: bot.SyncStatusAlreadyAdmin},
				{ChannelID: -100102, Title: "Polity Batch", Status: bot.SyncStatusManualRequired, ManualInstruction: "Add manually"},
				{ChannelID: -100103, Title: "Science Batch", Status: bot.SyncStatusManualRequired, ManualInstruction: "Add manually"},
			},
		}, nil
	}

	r := gin.New()
	r.GET("/list", handleAdminStreamingBotList)
	r.POST("/add", handleAdminStreamingBotAdd)
	r.GET("/sync-status", handleAdminStreamingBotSyncStatus)

	// 1. Add with async_sync: true returns 200 OK immediately with sync_running: true
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/add", bytes.NewBufferString(`{"bot_token":"333333333:AAHasyncBotSecretToken1234567","auto_add_courses":true,"async_sync":true}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("async add failed: %d %s", rec.Code, rec.Body.String())
	}
	var addResp struct {
		OK          bool `json:"ok"`
		SyncRunning bool `json:"sync_running"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &addResp); err != nil || !addResp.OK || !addResp.SyncRunning {
		t.Fatalf("expected ok=true, sync_running=true, got %s", rec.Body.String())
	}

	// 2. Poll /sync-status until background sync completes
	var done bool
	for i := 0; i < 30; i++ {
		stRec := httptest.NewRecorder()
		stReq := httptest.NewRequest(http.MethodGet, "/sync-status?bot_id=333333333", nil)
		r.ServeHTTP(stRec, stReq)
		var stResp struct {
			OK      bool                   `json:"ok"`
			Running bool                   `json:"running"`
			Status  *streamingBotSyncState `json:"status"`
		}
		if err := json.Unmarshal(stRec.Body.Bytes(), &stResp); err != nil || !stResp.OK {
			t.Fatalf("sync-status error: %v %s", err, stRec.Body.String())
		}
		if !stResp.Running && stResp.Status != nil && stResp.Status.Summary != nil {
			if stResp.Status.Summary.ManualRequired != 2 {
				t.Fatalf("expected 2 missing channels, got %d", stResp.Status.Summary.ManualRequired)
			}
			done = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !done {
		t.Fatal("async course sync did not complete in time")
	}

	// 3. GET /list now surfaces missing_channels with exact channel names for the bot
	listRec := httptest.NewRecorder()
	listReq := httptest.NewRequest(http.MethodGet, "/list", nil)
	r.ServeHTTP(listRec, listReq)
	var listResp struct {
		OK   bool               `json:"ok"`
		Bots []streamingBotView `json:"bots"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil || !listResp.OK {
		t.Fatalf("list error: %v", err)
	}
	found := false
	for _, b := range listResp.Bots {
		if b.BotID == 333333333 {
			found = true
			if b.MissingCount != 2 || len(b.MissingChannels) != 2 {
				t.Fatalf("expected 2 missing_channels on bot view, got %+v", b)
			}
			joined := strings.Join(b.MissingChannels, ",")
			if !strings.Contains(joined, "Polity Batch") || !strings.Contains(joined, "Science Batch") {
				t.Fatalf("missing channel names not shown: %s", joined)
			}
		}
	}
	if !found {
		t.Fatal("added bot not found in /list")
	}
}

// TestStreamingBotCheck_SurfacesMTProtoErrorAndRecovers verifies that when a saved
// bot has a valid Telegram token but fails/times out connecting MTProto:
//  1. POST /check reports offline_count and exact real error (never silently swallowed),
//  2. GET /list exposes last_error while online=false so the Admin Panel displays it,
//  3. Once MTProto succeeds on retry, POST /check clears last_error, brings the bot online,
//     and bot.GetWorkerOrder() spreads load across both Main Bot and the recovered bot.
func TestStreamingBotCheck_SurfacesMTProtoErrorAndRecovers(t *testing.T) {
	gin.SetMode(gin.TestMode)

	origWorkers := bot.Workers
	origListDB := sbotListDB
	origGetDB := sbotGetByIDDB
	origStatusDB := sbotUpdateStatusDB
	origVerify := sbotVerifyToken
	origAddPool := sbotAddToPool
	origCheckTimeout := sbotCheckConnectTimeout
	defer func() {
		bot.Workers = origWorkers
		sbotListDB = origListDB
		sbotGetByIDDB = origGetDB
		sbotUpdateStatusDB = origStatusDB
		sbotVerifyToken = origVerify
		sbotAddToPool = origAddPool
		sbotCheckConnectTimeout = origCheckTimeout
	}()

	sbotCheckConnectTimeout = 80 * time.Millisecond

	tokMain := "777001000:AAHmainBotToken123456789012345678"
	tokA := "8813228483:AAHcourse3WorkerToken123456789012"
	tokB := "8942658618:AAFcourse2WorkerToken123456789012"

	var dbMu sync.Mutex
	mockDB := map[int64]*db.StreamingBot{
		8813228483: {
			BotID:     8813228483,
			Username:  "Course989803bot",
			FirstName: "Course3",
			Token:     tokA,
			AddedBy:   "admin",
			Enabled:   true,
			AddedAt:   time.Now().UTC(),
		},
		8942658618: {
			BotID:     8942658618,
			Username:  "Course989802bot",
			FirstName: "Course2",
			Token:     tokB,
			AddedBy:   "admin",
			Enabled:   true,
			AddedAt:   time.Now().UTC(),
		},
	}

	sbotListDB = func() ([]*db.StreamingBot, error) {
		dbMu.Lock()
		defer dbMu.Unlock()
		out := make([]*db.StreamingBot, 0, len(mockDB))
		for _, b := range mockDB {
			cp := *b
			out = append(out, &cp)
		}
		return out, nil
	}
	sbotGetByIDDB = func(botID int64) (*db.StreamingBot, error) {
		dbMu.Lock()
		defer dbMu.Unlock()
		if b, ok := mockDB[botID]; ok {
			cp := *b
			return &cp, nil
		}
		return nil, nil
	}
	sbotUpdateStatusDB = func(botID int64, status, lastErr string) error {
		dbMu.Lock()
		defer dbMu.Unlock()
		if b, ok := mockDB[botID]; ok {
			b.TokenStatus = status
			b.LastError = lastErr
			now := time.Now().UTC()
			b.LastCheckedAt = &now
		}
		return nil
	}
	sbotVerifyToken = func(ctx context.Context, token string) (*bot.VerifiedBotInfo, error) {
		switch token {
		case tokA:
			return &bot.VerifiedBotInfo{BotID: 8813228483, Username: "Course989803bot", FirstName: "Course3"}, nil
		case tokB:
			return &bot.VerifiedBotInfo{BotID: 8942658618, Username: "Course989802bot", FirstName: "Course2"}, nil
		default:
			return nil, errors.New("HTTP 401: Unauthorized")
		}
	}

	bot.Workers = &bot.BotWorkers{
		Bots: []*bot.Worker{
			{
				ID:        1,
				Client:    &gotgproto.Client{},
				Self:      &tg.User{ID: 777001000, Username: "Course989804bot", FirstName: "Course4"},
				BotToken:  tokMain,
				IsDefault: true,
				AddedBy:   "main",
			},
		},
	}

	botAShouldRecover := false
	sbotAddToPool = func(token, source string) (*bot.Worker, error) {
		if token == tokA {
			if !botAShouldRecover {
				return nil, errors.New("rpc error code 406: AUTH_KEY_DUPLICATED")
			}
			w := &bot.Worker{
				ID:       2,
				Client:   &gotgproto.Client{},
				Self:     &tg.User{ID: 8813228483, Username: "Course989803bot", FirstName: "Course3"},
				BotToken: tokA,
				AddedBy:  source,
			}
			bot.Workers.Bots = append(bot.Workers.Bots, w)
			return w, nil
		}
		if token == tokB {
			time.Sleep(250 * time.Millisecond)
			return nil, errors.New("late timeout")
		}
		return nil, errors.New("unexpected token")
	}

	r := gin.New()
	r.GET("/list", handleAdminStreamingBotList)
	r.POST("/check", handleAdminStreamingBotCheck)

	// Step 1: Check all bots — both tokens are valid, but MTProto fails/times out
	w1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodPost, "/check", bytes.NewBufferString(`{}`))
	req1.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w1, req1)
	if w1.Code != http.StatusOK {
		t.Fatalf("POST /check status = %d, body = %s", w1.Code, w1.Body.String())
	}
	var chkResp struct {
		OK           bool                      `json:"ok"`
		ValidCount   int                       `json:"valid_count"`
		InvalidCount int                       `json:"invalid_count"`
		OfflineCount int                       `json:"offline_count"`
		Results      []streamingBotCheckResult `json:"results"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &chkResp); err != nil {
		t.Fatalf("decode /check failed: %v", err)
	}
	if !chkResp.OK || chkResp.ValidCount != 2 || chkResp.InvalidCount != 0 || chkResp.OfflineCount != 2 {
		t.Fatalf("unexpected /check counts: %+v", chkResp)
	}

	// Step 2: Verify GET /list exposes last_error for offline bots
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/list", nil))
	var listResp struct {
		OK          bool               `json:"ok"`
		TotalActive int                `json:"total_active"`
		Bots        []streamingBotView `json:"bots"`
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode /list failed: %v", err)
	}
	if listResp.TotalActive != 1 {
		t.Fatalf("expected 1 active bot before recovery, got %d", listResp.TotalActive)
	}
	byID := map[int64]streamingBotView{}
	for _, b := range listResp.Bots {
		byID[b.BotID] = b
	}
	if byID[8813228483].Online || !strings.Contains(byID[8813228483].LastError, "AUTH_KEY_DUPLICATED") {
		t.Fatalf("expected Course989803bot offline with AUTH_KEY_DUPLICATED error, got %+v", byID[8813228483])
	}
	if byID[8942658618].Online || !strings.Contains(byID[8942658618].LastError, "timed out") {
		t.Fatalf("expected Course989802bot offline with timeout error, got %+v", byID[8942658618])
	}

	// Step 3: Recover Bot A and re-check it -> comes online, clears last_error, enters worker pool
	botAShouldRecover = true
	w3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodPost, "/check", bytes.NewBufferString(`{"bot_id":8813228483}`))
	req3.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w3, req3)
	var chkResp2 struct {
		OK           bool                      `json:"ok"`
		OfflineCount int                       `json:"offline_count"`
		Results      []streamingBotCheckResult `json:"results"`
	}
	if err := json.Unmarshal(w3.Body.Bytes(), &chkResp2); err != nil {
		t.Fatalf("decode recovery /check failed: %v", err)
	}
	if !chkResp2.OK || chkResp2.OfflineCount != 0 || len(chkResp2.Results) != 1 || !chkResp2.Results[0].Online || chkResp2.Results[0].Error != "" {
		t.Fatalf("expected Bot A online after recovery, got %+v", chkResp2)
	}

	// Step 4: Verify GetWorkerOrder now includes both Main Bot and Course989803bot for predownload/streaming
	order1 := bot.GetWorkerOrder()
	order2 := bot.GetWorkerOrder()
	if len(order1) != 2 || len(order2) != 2 {
		t.Fatalf("expected 2 online bots in GetWorkerOrder, got %d and %d", len(order1), len(order2))
	}
	if order1[0].BotToken == order2[0].BotToken {
		t.Fatalf("expected round-robin across Main Bot and Course989803bot, got same first bot %s twice", order1[0].BotToken)
	}
}
