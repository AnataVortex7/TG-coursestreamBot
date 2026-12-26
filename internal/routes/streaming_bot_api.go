package routes

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/db"

	"github.com/gin-gonic/gin"
)

// Injectable hooks (default to live DB/bot functions; overridden in mock E2E tests).
var (
	sbotListDB          = db.GetAllStreamingBots
	sbotGetByIDDB       = db.GetStreamingBotByID
	sbotUpsertDB        = db.UpsertStreamingBot
	sbotUpdateStatusDB  = db.UpdateStreamingBotStatus
	sbotDeleteDB        = db.DeleteStreamingBot
	sbotDeleteInvalidDB = db.DeleteInvalidStreamingBots
	sbotVerifyToken     = bot.VerifyBotToken
	sbotEnsureCourses   = bot.EnsureBotInAllCourseGroups
	sbotAddToPool            = func(token, source string) (*bot.Worker, error) { return bot.Workers.AddWithSource(token, source) }
	sbotCheckConnectTimeout  = 30 * time.Second
)

// streamingBotSyncState tracks the latest background/sync course-group check for a bot
// so the Admin Panel never times out on slow HTTP proxies and always shows which
// course channels the bot is NOT added to (with exact channel names).
type streamingBotSyncState struct {
	BotID       int64                  `json:"bot_id"`
	Username    string                 `json:"username"`
	Running     bool                   `json:"running"`
	StartedAt   string                 `json:"started_at,omitempty"`
	CompletedAt string                 `json:"completed_at,omitempty"`
	Summary     *bot.CourseSyncSummary `json:"summary,omitempty"`
	Error       string                 `json:"error,omitempty"`
}

var (
	sbotSyncMu     sync.Mutex
	sbotSyncStates = map[int64]*streamingBotSyncState{}
)

func getSyncStateSnapshot(botID int64) *streamingBotSyncState {
	sbotSyncMu.Lock()
	defer sbotSyncMu.Unlock()
	st, ok := sbotSyncStates[botID]
	if !ok || st == nil {
		return nil
	}
	cp := *st
	return &cp
}

func saveSyncResult(botID int64, username string, summary *bot.CourseSyncSummary, errMsg string) {
	now := time.Now().UTC().Format("2006-01-02 15:04:05 UTC")
	sbotSyncMu.Lock()
	defer sbotSyncMu.Unlock()
	started := now
	if prev, ok := sbotSyncStates[botID]; ok && prev != nil && prev.StartedAt != "" {
		started = prev.StartedAt
	}
	sbotSyncStates[botID] = &streamingBotSyncState{
		BotID:       botID,
		Username:    username,
		Running:     false,
		StartedAt:   started,
		CompletedAt: now,
		Summary:     summary,
		Error:       errMsg,
	}
}

func startAsyncCourseSync(botID int64, username string) {
	now := time.Now().UTC().Format("2006-01-02 15:04:05 UTC")
	sbotSyncMu.Lock()
	if prev, ok := sbotSyncStates[botID]; ok && prev != nil && prev.Running {
		sbotSyncMu.Unlock()
		return
	}
	sbotSyncStates[botID] = &streamingBotSyncState{
		BotID:     botID,
		Username:  username,
		Running:   true,
		StartedAt: now,
	}
	sbotSyncMu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				saveSyncResult(botID, username, nil, fmt.Sprintf("course sync panic: %v", r))
			}
		}()
		syncCtx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
		defer cancel()
		summary, err := sbotEnsureCourses(syncCtx, botID, username)
		if err != nil {
			saveSyncResult(botID, username, nil, err.Error())
			return
		}
		saveSyncResult(botID, username, summary, "")
	}()
}

func extractMissingChannels(st *streamingBotSyncState) (running bool, missing []string) {
	if st == nil {
		return false, nil
	}
	if st.Running {
		return true, nil
	}
	if st.Summary == nil {
		return false, nil
	}
	for _, r := range st.Summary.Results {
		if r.Status == bot.SyncStatusManualRequired {
			name := strings.TrimSpace(r.Title)
			if name == "" {
				name = fmt.Sprintf("Chat %d", r.ChannelID)
			}
			missing = append(missing, fmt.Sprintf("%s (%d)", name, r.ChannelID))
		}
	}
	return false, missing
}

type streamingBotView struct {
	BotID           int64    `json:"bot_id"`
	Username        string   `json:"username"`
	FirstName       string   `json:"first_name"`
	MaskedToken     string   `json:"masked_token"`
	Source          string   `json:"source"` // "main" | "env" | "admin"
	IsDefault       bool     `json:"is_default"`
	Online          bool     `json:"online"`
	TokenStatus     string   `json:"token_status,omitempty"` // "valid" | "invalid" | ""
	LastError       string   `json:"last_error,omitempty"`
	LastCheckedAt   string   `json:"last_checked_at,omitempty"`
	CanRemove       bool     `json:"can_remove"`
	AddedAt         string   `json:"added_at,omitempty"`
	SyncRunning     bool     `json:"sync_running,omitempty"`
	MissingChannels []string `json:"missing_channels,omitempty"`
	MissingCount    int      `json:"missing_count,omitempty"`
}

// GET /api/admin/streaming-bots/list
func handleAdminStreamingBotList(c *gin.Context) {
	liveSnapshot := bot.Workers.ListSnapshot()
	liveByID := make(map[int64]*bot.Worker, len(liveSnapshot))
	for _, w := range liveSnapshot {
		if w != nil && w.Self != nil {
			liveByID[w.Self.ID] = w
		}
	}

	dbBots, err := sbotListDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "Failed to load saved streaming bots: " + err.Error()})
		return
	}

	seen := make(map[int64]bool)
	out := make([]streamingBotView, 0, len(liveSnapshot)+len(dbBots))

	// 1. Main bot first
	if mainW := bot.GetMainBot(); mainW != nil && mainW.Self != nil {
		seen[mainW.Self.ID] = true
		out = append(out, streamingBotView{
			BotID:       mainW.Self.ID,
			Username:    mainW.Self.Username,
			FirstName:   mainW.Self.FirstName,
			MaskedToken: db.MaskBotToken(mainW.BotToken),
			Source:      "main",
			IsDefault:   true,
			Online:      mainW.Client != nil,
			TokenStatus: db.TokenStatusValid,
			CanRemove:   false,
		})
	}

	// 2. Permanently saved DB bots (admin-added)
	for _, b := range dbBots {
		if b == nil || seen[b.BotID] {
			continue
		}
		seen[b.BotID] = true
		liveW := liveByID[b.BotID]
		username := b.Username
		firstName := b.FirstName
		if liveW != nil && liveW.Self != nil {
			if liveW.Self.Username != "" {
				username = liveW.Self.Username
			}
			if liveW.Self.FirstName != "" {
				firstName = liveW.Self.FirstName
			}
		}
		src := b.AddedBy
		if src == "" {
			src = "admin"
		}
		lastChecked := ""
		if b.LastCheckedAt != nil && !b.LastCheckedAt.IsZero() {
			lastChecked = b.LastCheckedAt.Format("2006-01-02 15:04:05 UTC")
		}
		tokStatus := b.TokenStatus
		if tokStatus == "" && liveW != nil && liveW.Client != nil {
			tokStatus = db.TokenStatusValid
		}
		out = append(out, streamingBotView{
			BotID:         b.BotID,
			Username:      username,
			FirstName:     firstName,
			MaskedToken:   db.MaskBotToken(b.Token),
			Source:        src,
			IsDefault:     false,
			Online:        liveW != nil && liveW.Client != nil,
			TokenStatus:   tokStatus,
			LastError:     b.LastError,
			LastCheckedAt: lastChecked,
			CanRemove:     src == "admin",
			AddedAt:       b.AddedAt.Format("2006-01-02 15:04:05 UTC"),
		})
	}

	// 3. Remaining live ENV MultiTokens bots (not in DB)
	for _, w := range liveSnapshot {
		if w == nil || w.Self == nil || seen[w.Self.ID] {
			continue
		}
		seen[w.Self.ID] = true
		src := w.AddedBy
		if src == "" {
			src = "env"
		}
		out = append(out, streamingBotView{
			BotID:       w.Self.ID,
			Username:    w.Self.Username,
			FirstName:   w.Self.FirstName,
			MaskedToken: db.MaskBotToken(w.BotToken),
			Source:      src,
			IsDefault:   w.IsDefault,
			Online:      w.Client != nil,
			TokenStatus: db.TokenStatusValid,
			CanRemove:   false,
		})
	}

	activeCount := 0
	invalidCount := 0
	for i := range out {
		if st := getSyncStateSnapshot(out[i].BotID); st != nil {
			running, missing := extractMissingChannels(st)
			out[i].SyncRunning = running
			out[i].MissingChannels = missing
			out[i].MissingCount = len(missing)
		}
		if out[i].Online {
			activeCount++
		}
		if out[i].TokenStatus == db.TokenStatusInvalid {
			invalidCount++
		}
	}

	ubCount := bot.CountAvailableUserbots()
	c.JSON(http.StatusOK, gin.H{
		"ok":             true,
		"bots":           out,
		"total_active":   activeCount,
		"invalid_count":  invalidCount,
		"userbot_online": ubCount > 0,
		"userbot_count":  ubCount,
	})
}

// POST /api/admin/streaming-bots/add
type streamingBotAddRequest struct {
	BotToken       string `json:"bot_token" binding:"required"`
	AutoAddCourses *bool  `json:"auto_add_courses"`
	AsyncSync      bool   `json:"async_sync"`
}

func handleAdminStreamingBotAdd(c *gin.Context) {
	var req streamingBotAddRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "bot_token is required"})
		return
	}

	tok := strings.TrimSpace(req.BotToken)
	if err := bot.ValidateBotTokenFormat(tok); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
		return
	}

	// 1. Verify bot token & real @username via Telegram getMe
	verified, err := sbotVerifyToken(c.Request.Context(), tok)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": err.Error()})
		return
	}

	// Guard against adding the Main Bot token again
	if tok == strings.TrimSpace(config.ValueOf.BotToken) {
		c.JSON(http.StatusBadRequest, gin.H{
			"ok":    false,
			"error": fmt.Sprintf("Main Bot (@%s) is already active in the streaming pool.", verified.Username),
		})
		return
	}
	if mainW := bot.GetMainBot(); mainW != nil && mainW.Self != nil && mainW.Self.ID == verified.BotID {
		c.JSON(http.StatusBadRequest, gin.H{
			"ok":    false,
			"error": fmt.Sprintf("Main Bot (@%s) is already active in the streaming pool.", verified.Username),
		})
		return
	}

	// 2. Start live MTProto streaming worker immediately (with timeout)
	type startRes struct {
		w   *bot.Worker
		err error
	}
	ch := make(chan startRes, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- startRes{err: fmt.Errorf("worker startup panic: %v", r)}
			}
		}()
		w, err := sbotAddToPool(tok, "admin")
		ch <- startRes{w: w, err: err}
	}()

	var liveWorker *bot.Worker
	select {
	case r := <-ch:
		if r.err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{
				"ok":    false,
				"error": fmt.Sprintf("Verified @%s, but failed to start MTProto streaming client: %v", verified.Username, r.err),
			})
			return
		}
		liveWorker = r.w
	case <-time.After(35 * time.Second):
		c.JSON(http.StatusGatewayTimeout, gin.H{
			"ok":    false,
			"error": fmt.Sprintf("Verified @%s, but MTProto connection timed out. Please retry.", verified.Username),
		})
		return
	}

	// 3. Save permanently in MongoDB so it survives restarts & redeploys
	record := &db.StreamingBot{
		BotID:       verified.BotID,
		Username:    verified.Username,
		FirstName:   verified.FirstName,
		Token:       tok,
		AddedBy:     "admin",
		Enabled:     true,
		TokenStatus: db.TokenStatusValid,
	}
	if err := sbotUpsertDB(record); err != nil {
		// Roll back live worker if persistence failed so state stays consistent
		_, _ = bot.Workers.RemoveByBotID(verified.BotID)
		c.JSON(http.StatusInternalServerError, gin.H{
			"ok":    false,
			"error": "Failed to save bot token permanently in database: " + err.Error(),
		})
		return
	}

	// 4. Verify & auto-add the bot to all course groups (Main Bot -> Userbot fallback -> Manual message)
	autoAdd := true
	if req.AutoAddCourses != nil {
		autoAdd = *req.AutoAddCourses
	}

	var syncSummary *bot.CourseSyncSummary
	var syncErrMsg string
	syncRunning := false
	if autoAdd {
		if req.AsyncSync {
			// Run course group verification/add in background so HTTP response
			// returns immediately without hitting reverse-proxy 502/504 timeouts.
			startAsyncCourseSync(verified.BotID, verified.Username)
			syncRunning = true
		} else {
			syncCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			s, syncErr := sbotEnsureCourses(syncCtx, verified.BotID, verified.Username)
			if syncErr != nil {
				syncErrMsg = syncErr.Error()
				saveSyncResult(verified.BotID, verified.Username, nil, syncErrMsg)
			} else {
				syncSummary = s
				saveSyncResult(verified.BotID, verified.Username, s, "")
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"ok": true,
		"bot": streamingBotView{
			BotID:       verified.BotID,
			Username:    verified.Username,
			FirstName:   verified.FirstName,
			MaskedToken: db.MaskBotToken(tok),
			Source:      "admin",
			IsDefault:   false,
			Online:      liveWorker != nil && liveWorker.Client != nil,
			TokenStatus: db.TokenStatusValid,
			CanRemove:   true,
			AddedAt:     time.Now().UTC().Format("2006-01-02 15:04:05 UTC"),
			SyncRunning: syncRunning,
		},
		"sync":         syncSummary,
		"sync_error":   syncErrMsg,
		"sync_running": syncRunning,
	})
}

// POST /api/admin/streaming-bots/check
// Verifies one (bot_id > 0) or all saved DB streaming bot tokens against Telegram getMe.
// Invalid/revoked tokens are marked "invalid" in DB and immediately ejected from the live
// streaming pool so they don't break streams, and the admin can remove them with one click.
type streamingBotCheckRequest struct {
	BotID int64 `json:"bot_id"`
}

type streamingBotCheckResult struct {
	BotID       int64  `json:"bot_id"`
	Username    string `json:"username"`
	Valid       bool   `json:"valid"`
	Online      bool   `json:"online"`
	TokenStatus string `json:"token_status"`
	Error       string `json:"error,omitempty"`
}

func handleAdminStreamingBotCheck(c *gin.Context) {
	var req streamingBotCheckRequest
	_ = c.ShouldBindJSON(&req) // optional body

	var targets []*db.StreamingBot
	if req.BotID > 0 {
		saved, err := sbotGetByIDDB(req.BotID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": err.Error()})
			return
		}
		if saved == nil {
			c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": "saved streaming bot not found"})
			return
		}
		targets = []*db.StreamingBot{saved}
	} else {
		all, err := sbotListDB()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": err.Error()})
			return
		}
		targets = all
	}

	results := make([]streamingBotCheckResult, 0, len(targets))
	invalidCount := 0
	validCount := 0
	offlineCount := 0

	for _, b := range targets {
		if b == nil {
			continue
		}
		info, err := sbotVerifyToken(c.Request.Context(), b.Token)
		if err != nil {
			status := db.TokenStatusInvalid
			if !bot.IsInvalidBotTokenErr(err) {
				// Transient network error — keep previous status unless explicitly invalid
				status = b.TokenStatus
			} else {
				// Revoked/invalid token — immediately stop & remove from live streaming pool
				_, _ = bot.Workers.RemoveByBotID(b.BotID)
				invalidCount++
			}
			_ = sbotUpdateStatusDB(b.BotID, status, err.Error())
			results = append(results, streamingBotCheckResult{
				BotID:       b.BotID,
				Username:    b.Username,
				Valid:       false,
				TokenStatus: status,
				Error:       err.Error(),
			})
			continue
		}

		validCount++
		// If valid but currently offline in pool, bring it back online synchronously (bounded timeout)
		// and surface any real MTProto connection error instead of silently swallowing it.
		var connectErr error
		if bot.ClientForToken(b.Token) == nil {
			errCh := make(chan error, 1)
			go func(tok, src string) {
				defer func() {
					if r := recover(); r != nil {
						errCh <- fmt.Errorf("worker startup panic: %v", r)
					}
				}()
				_, addErr := sbotAddToPool(tok, src)
				errCh <- addErr
			}(b.Token, b.AddedBy)
			select {
			case connectErr = <-errCh:
			case <-time.After(sbotCheckConnectTimeout):
				connectErr = fmt.Errorf("MTProto connect timed out after %s", sbotCheckConnectTimeout)
			}
		}

		isOnline := bot.ClientForToken(b.Token) != nil
		if connectErr != nil {
			offlineCount++
			errMsg := "MTProto offline: " + connectErr.Error()
			_ = sbotUpdateStatusDB(b.BotID, db.TokenStatusValid, errMsg)
			results = append(results, streamingBotCheckResult{
				BotID:       b.BotID,
				Username:    info.Username,
				Valid:       true,
				Online:      isOnline,
				TokenStatus: db.TokenStatusValid,
				Error:       errMsg,
			})
			continue
		}
		_ = sbotUpdateStatusDB(b.BotID, db.TokenStatusValid, "")
		results = append(results, streamingBotCheckResult{
			BotID:       b.BotID,
			Username:    info.Username,
			Valid:       true,
			Online:      isOnline,
			TokenStatus: db.TokenStatusValid,
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":            true,
		"checked":       len(results),
		"valid_count":   validCount,
		"invalid_count": invalidCount,
		"offline_count": offlineCount,
		"results":       results,
	})
}

// POST /api/admin/streaming-bots/sync
type streamingBotSyncRequest struct {
	BotID     int64 `json:"bot_id" binding:"required"`
	AsyncSync bool  `json:"async_sync"`
}

func handleAdminStreamingBotSync(c *gin.Context) {
	var req streamingBotSyncRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.BotID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "valid bot_id is required"})
		return
	}

	var username string
	for _, w := range bot.Workers.ListSnapshot() {
		if w != nil && w.Self != nil && w.Self.ID == req.BotID {
			username = w.Self.Username
			break
		}
	}
	if username == "" {
		if saved, err := sbotGetByIDDB(req.BotID); err == nil && saved != nil {
			username = saved.Username
		}
	}
	if username == "" {
		c.JSON(http.StatusNotFound, gin.H{"ok": false, "error": "streaming bot not found"})
		return
	}

	if req.AsyncSync {
		startAsyncCourseSync(req.BotID, username)
		c.JSON(http.StatusOK, gin.H{"ok": true, "sync_running": true, "bot_id": req.BotID, "username": username})
		return
	}

	syncCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	summary, err := sbotEnsureCourses(syncCtx, req.BotID, username)
	if err != nil {
		saveSyncResult(req.BotID, username, nil, err.Error())
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": err.Error()})
		return
	}
	saveSyncResult(req.BotID, username, summary, "")
	c.JSON(http.StatusOK, gin.H{"ok": true, "sync": summary})
}

// GET /api/admin/streaming-bots/sync-status?bot_id=<id>
func handleAdminStreamingBotSyncStatus(c *gin.Context) {
	rawID := strings.TrimSpace(c.Query("bot_id"))
	botID, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || botID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "valid bot_id query param is required"})
		return
	}
	st := getSyncStateSnapshot(botID)
	if st == nil {
		c.JSON(http.StatusOK, gin.H{"ok": true, "found": false, "running": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":      true,
		"found":   true,
		"running": st.Running,
		"status":  st,
	})
}

// DELETE /api/admin/streaming-bots/remove
type streamingBotRemoveRequest struct {
	BotID int64 `json:"bot_id" binding:"required"`
}

func handleAdminStreamingBotRemove(c *gin.Context) {
	var req streamingBotRemoveRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.BotID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "valid bot_id is required"})
		return
	}

	if mainW := bot.GetMainBot(); mainW != nil && mainW.Self != nil && mainW.Self.ID == req.BotID {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "Main Bot cannot be removed"})
		return
	}

	saved, err := sbotGetByIDDB(req.BotID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": err.Error()})
		return
	}
	if saved == nil {
		c.JSON(http.StatusBadRequest, gin.H{"ok": false, "error": "This bot is configured via ENV (MULTI_TOKEN) and cannot be removed from the panel"})
		return
	}

	if _, err := bot.Workers.RemoveByBotID(req.BotID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": err.Error()})
		return
	}
	if err := sbotDeleteDB(req.BotID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": "Removed from live pool, but failed to delete from DB: " + err.Error()})
		return
	}

	sbotSyncMu.Lock()
	delete(sbotSyncStates, req.BotID)
	sbotSyncMu.Unlock()
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// DELETE /api/admin/streaming-bots/remove-invalid
// Removes every saved streaming bot marked as token_status="invalid" from both
// the live pool and MongoDB in a single click.
func handleAdminStreamingBotRemoveInvalid(c *gin.Context) {
	all, err := sbotListDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": err.Error()})
		return
	}
	for _, b := range all {
		if b != nil && b.TokenStatus == db.TokenStatusInvalid {
			_, _ = bot.Workers.RemoveByBotID(b.BotID)
		}
	}
	deleted, err := sbotDeleteInvalidDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"ok": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "removed_count": deleted})
}
