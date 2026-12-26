package bot

import (
	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/db"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/celestix/gotgproto"
	"github.com/celestix/gotgproto/sessionMaker"
	"github.com/glebarez/sqlite"
	"github.com/gotd/td/tg"
	"go.uber.org/zap"
)

type Worker struct {
	ID        int
	Client    *gotgproto.Client
	Self      *tg.User
	BotToken  string // raw token — needed when building worker-stream JWT payloads
	IsDefault bool   // true for the main bot
	AddedBy   string // "main" | "env" | "admin"
	log       *zap.Logger
}

func (w *Worker) String() string {
	if w == nil || w.Self == nil {
		return "{Worker (nil)}"
	}
	return fmt.Sprintf("{Worker (%d|@%s)}", w.ID, w.Self.Username)
}

type BotWorkers struct {
	Bots     []*Worker
	starting int
	index    int
	mut      sync.Mutex
	log      *zap.Logger
}

var Workers *BotWorkers = &BotWorkers{
	log:  nil,
	Bots: make([]*Worker, 0),
}

func (w *BotWorkers) Init(log *zap.Logger) {
	w.mut.Lock()
	defer w.mut.Unlock()
	w.log = log.Named("Workers")
}

func (w *BotWorkers) logger() *zap.Logger {
	if w.log != nil {
		return w.log
	}
	return zap.NewNop()
}

func (w *BotWorkers) AddDefaultClient(client *gotgproto.Client, self *tg.User) {
	w.mut.Lock()
	defer w.mut.Unlock()
	if w.Bots == nil {
		w.Bots = make([]*Worker, 0)
	}
	w.starting++
	w.Bots = append(w.Bots, &Worker{
		Client:    client,
		ID:        w.starting,
		Self:      self,
		BotToken:  config.ValueOf.BotToken, // main bot token
		IsDefault: true,
		AddedBy:   "main",
		log:       w.logger(),
	})
	w.logger().Sugar().Info("Default bot loaded")
}

func (w *BotWorkers) nextID() int {
	w.mut.Lock()
	defer w.mut.Unlock()
	w.starting++
	return w.starting
}

func (w *BotWorkers) Add(token string) error {
	_, err := w.AddWithSource(token, "env")
	return err
}

// AddWithSource starts an MTProto worker client for the given bot token and
// adds it to the live streaming pool (thread-safe, deduplicated by token/botID).
func (w *BotWorkers) AddWithSource(token, addedBy string) (*Worker, error) {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return nil, errors.New("empty bot token")
	}
	if addedBy == "" {
		addedBy = "admin"
	}

	// Fast check: already running with this token?
	w.mut.Lock()
	for _, existing := range w.Bots {
		if existing != nil && existing.BotToken == tok && existing.Client != nil {
			w.mut.Unlock()
			return existing, nil
		}
	}
	w.mut.Unlock()

	if config.ValueOf.UseSessionFile {
		_ = os.MkdirAll(filepath.Join(".", "sessions"), os.ModePerm)
	}

	botID := w.nextID()
	client, err := startWorkerFunc(w.logger(), tok, botID)
	if err != nil {
		return nil, err
	}

	newWorker := &Worker{
		Client:    client,
		ID:        botID,
		Self:      client.Self,
		BotToken:  tok, // store raw token for worker-stream payloads
		IsDefault: false,
		AddedBy:   addedBy,
		log:       w.logger(),
	}

	var replaced *gotgproto.Client
	w.mut.Lock()
	// Check if another worker with the same token or Telegram bot ID was added concurrently.
	for i, existing := range w.Bots {
		if existing == nil {
			continue
		}
		if existing.BotToken == tok {
			// Concurrent duplicate — keep existing, stop the newly created client.
			w.mut.Unlock()
			client.Stop()
			return existing, nil
		}
		if existing.Self != nil && client.Self != nil && existing.Self.ID == client.Self.ID {
			if existing.IsDefault {
				// Never replace the main bot.
				w.mut.Unlock()
				client.Stop()
				return existing, nil
			}
			replaced = existing.Client
			w.Bots[i] = newWorker
			w.mut.Unlock()
			if replaced != nil {
				replaced.Stop()
			}
			w.logger().Sugar().Infof("Bot @%s updated in pool with ID %d (source=%s)", client.Self.Username, botID, addedBy)
			return newWorker, nil
		}
	}
	w.Bots = append(w.Bots, newWorker)
	w.mut.Unlock()

	w.logger().Sugar().Infof("Bot @%s loaded with ID %d (source=%s)", client.Self.Username, botID, addedBy)
	return newWorker, nil
}

// RemoveByBotID removes a non-default worker bot from the live streaming pool
// and stops its MTProto client.
func (w *BotWorkers) RemoveByBotID(tgBotID int64) (bool, error) {
	if tgBotID <= 0 {
		return false, errors.New("invalid bot_id")
	}
	var toStop *gotgproto.Client
	w.mut.Lock()
	idx := -1
	for i, b := range w.Bots {
		if b != nil && b.Self != nil && b.Self.ID == tgBotID {
			if b.IsDefault {
				w.mut.Unlock()
				return false, errors.New("cannot remove main bot from streaming pool")
			}
			idx = i
			toStop = b.Client
			break
		}
	}
	if idx == -1 {
		w.mut.Unlock()
		return false, nil
	}
	removedToken := w.Bots[idx].BotToken
	w.Bots = append(w.Bots[:idx], w.Bots[idx+1:]...)
	if len(w.Bots) == 0 {
		w.index = 0
	} else if w.index >= len(w.Bots) {
		w.index = w.index % len(w.Bots)
	}
	w.mut.Unlock()
	if removedToken != "" {
		clearStickyToken(removedToken)
	}

	if toStop != nil {
		toStop.Stop()
	}
	w.logger().Sugar().Infof("Removed streaming worker bot_id=%d from live pool", tgBotID)
	return true, nil
}

// ListSnapshot returns a thread-safe shallow copy of the current active worker pool.
func (w *BotWorkers) ListSnapshot() []*Worker {
	w.mut.Lock()
	defer w.mut.Unlock()
	out := make([]*Worker, len(w.Bots))
	copy(out, w.Bots)
	return out
}

// GetMainBot returns the default/main bot worker from the pool, or nil if not started.
func GetMainBot() *Worker {
	if Workers != nil {
		Workers.mut.Lock()
		var fallback *Worker
		for _, w := range Workers.Bots {
			if w != nil && w.IsDefault {
				if w.Client != nil {
					Workers.mut.Unlock()
					return w
				}
				fallback = w
			}
		}
		Workers.mut.Unlock()
		if fallback != nil {
			return fallback
		}
	}
	if Bot != nil {
		return &Worker{
			Client:    Bot,
			Self:      Bot.Self,
			BotToken:  config.ValueOf.BotToken,
			IsDefault: true,
			AddedBy:   "main",
		}
	}
	return nil
}

// ClientForToken — दिलेल्या raw bot token शी match होणारा already-running
// MTProto client (Worker) शोधतो — main bot असो किंवा MultiTokens/DB pool मधला
// worker bot. सापडला नाही तर nil. wmqueue.MTProtoEdit साठी वापरतो (जिथे
// job.BotToken एक string आहे, direct client reference नाही).
func ClientForToken(token string) *gotgproto.Client {
	if token == "" {
		return nil
	}
	Workers.mut.Lock()
	defer Workers.mut.Unlock()
	for _, w := range Workers.Bots {
		if w != nil && w.BotToken == token && w.Client != nil {
			return w.Client
		}
	}
	return nil
}

func GetNextWorker() *Worker {
	Workers.mut.Lock()
	defer Workers.mut.Unlock()
	if len(Workers.Bots) == 0 {
		return nil
	}
	index := (Workers.index + 1) % len(Workers.Bots)
	Workers.index = index
	worker := Workers.Bots[index]
	Workers.logger().Sugar().Debugf("Using worker %d", worker.ID)
	return worker
}

// GetWorkerOrder advances the round-robin index and returns all active workers
// (starting with the selected worker, followed by the remaining workers in order).
// This lets streaming routes load-balance across worker bots while automatically
// falling back to another bot (such as the Main Bot) if a newly added worker bot
// is not yet an admin in a particular course channel.
func GetWorkerOrder() []*Worker {
	if Workers == nil {
		if mainBot := GetMainBot(); mainBot != nil && mainBot.Client != nil {
			return []*Worker{mainBot}
		}
		return nil
	}
	Workers.mut.Lock()
	defer Workers.mut.Unlock()
	n := len(Workers.Bots)
	if n == 0 {
		if Bot != nil {
			return []*Worker{{
				Client:    Bot,
				Self:      Bot.Self,
				BotToken:  config.ValueOf.BotToken,
				IsDefault: true,
				AddedBy:   "main",
			}}
		}
		return nil
	}
	start := (Workers.index + 1) % n
	Workers.index = start
	out := make([]*Worker, 0, n)
	for i := 0; i < n; i++ {
		w := Workers.Bots[(start+i)%n]
		if w != nil && w.Client != nil {
			out = append(out, w)
		}
	}
	return out
}

// stickyWorkerBots maps an external Colab worker_id -> assigned Telegram bot token
// so each Colab worker consistently uses the same bot token (stable Pyrogram/Telethon
// session without repeated session switching) while spreading multiple Colab workers
// evenly across all available bots in the pool.
var (
	stickyWorkerMu   sync.Mutex
	stickyWorkerBots = make(map[string]string)
)

func clearStickyToken(token string) {
	stickyWorkerMu.Lock()
	defer stickyWorkerMu.Unlock()
	for wk, tok := range stickyWorkerBots {
		if tok == token {
			delete(stickyWorkerBots, wk)
		}
	}
}

// ResetStickyWorkerBots clears all worker->bot sticky assignments (used in tests).
func ResetStickyWorkerBots() {
	stickyWorkerMu.Lock()
	defer stickyWorkerMu.Unlock()
	stickyWorkerBots = make(map[string]string)
}

// GetWorkerOrderForKey returns all online bots in the pool with the sticky bot
// assigned to workerKey placed FIRST, followed by the remaining online bots as
// fallbacks (in case the sticky bot is not in a specific channel).
// If workerKey is empty, falls back to standard round-robin GetWorkerOrder().
func GetWorkerOrderForKey(workerKey string) []*Worker {
	key := strings.TrimSpace(workerKey)
	if key == "" {
		return GetWorkerOrder()
	}
	all := GetWorkerOrder()
	if len(all) <= 1 {
		if len(all) == 1 && all[0] != nil && all[0].BotToken != "" {
			stickyWorkerMu.Lock()
			stickyWorkerBots[key] = all[0].BotToken
			stickyWorkerMu.Unlock()
		}
		return all
	}

	onlineByToken := make(map[string]*Worker, len(all))
	for _, w := range all {
		if w != nil && w.BotToken != "" {
			onlineByToken[w.BotToken] = w
		}
	}

	stickyWorkerMu.Lock()
	// Prune stale mappings pointing to offline/removed tokens
	for wk, tok := range stickyWorkerBots {
		if _, ok := onlineByToken[tok]; !ok {
			delete(stickyWorkerBots, wk)
		}
	}

	chosenToken := stickyWorkerBots[key]
	if chosenToken == "" || onlineByToken[chosenToken] == nil {
		// Count current worker assignments per online bot token and pick least-loaded
		counts := make(map[string]int, len(all))
		for _, tok := range stickyWorkerBots {
			counts[tok]++
		}
		bestIdx := 0
		bestCount := -1
		for i, w := range all {
			if w == nil || w.BotToken == "" {
				continue
			}
			c := counts[w.BotToken]
			if bestCount == -1 || c < bestCount {
				bestCount = c
				bestIdx = i
			}
		}
		if all[bestIdx] != nil {
			chosenToken = all[bestIdx].BotToken
			stickyWorkerBots[key] = chosenToken
		}
	}
	stickyWorkerMu.Unlock()

	chosen := onlineByToken[chosenToken]
	if chosen == nil {
		return all
	}
	out := make([]*Worker, 0, len(all))
	out = append(out, chosen)
	for _, w := range all {
		if w != nil && w.BotToken != chosen.BotToken {
			out = append(out, w)
		}
	}
	return out
}

type tokenSource struct {
	Token   string
	AddedBy string
	DBBotID int64 // non-zero for permanently saved DB streaming bots
}

func StartWorkers(log *zap.Logger) (*BotWorkers, error) {
	Workers.Init(log)

	// Merge ENV MultiTokens + permanently saved MongoDB streaming_bots (deduplicated).
	seen := make(map[string]bool)
	if mainTok := strings.TrimSpace(config.ValueOf.BotToken); mainTok != "" {
		seen[mainTok] = true
	}

	var toStart []tokenSource
	for _, t := range config.ValueOf.MultiTokens {
		tok := strings.TrimSpace(t)
		if tok == "" || seen[tok] {
			continue
		}
		seen[tok] = true
		toStart = append(toStart, tokenSource{Token: tok, AddedBy: "env"})
	}

	if dbBots, err := listStreamingBotsDBFunc(); err != nil {
		Workers.logger().Warn("Failed to load persisted streaming bots from DB", zap.Error(err))
	} else {
		for _, b := range dbBots {
			if b == nil || !b.Enabled {
				continue
			}
			tok := strings.TrimSpace(b.Token)
			if tok == "" || seen[tok] {
				continue
			}
			seen[tok] = true
			src := b.AddedBy
			if src == "" {
				src = "admin"
			}
			toStart = append(toStart, tokenSource{Token: tok, AddedBy: src, DBBotID: b.BotID})
		}
	}

	if len(toStart) == 0 {
		Workers.logger().Sugar().Info("No worker bot tokens provided (env or DB), skipping worker initialization")
		return Workers, nil
	}
	Workers.logger().Sugar().Infof("Starting %d streaming worker bots (env + saved DB)", len(toStart))
	if config.ValueOf.UseSessionFile {
		Workers.logger().Sugar().Info("Using session file for workers")
		newpath := filepath.Join(".", "sessions")
		if err := os.MkdirAll(newpath, os.ModePerm); err != nil {
			Workers.logger().Error("Failed to create sessions directory", zap.Error(err))
			return nil, err
		}
	}

	var wg sync.WaitGroup
	var successfulStarts int32
	totalBots := len(toStart)

	for i := 0; i < totalBots; i++ {
		wg.Add(1)
		go func(i int, ts tokenSource) {
			defer wg.Done()

			ctx, cancel := context.WithTimeout(context.Background(), workerStartTimeout)
			defer cancel()

			done := make(chan error, 1)
			go func() {
				defer recoverGo()
				_, err := Workers.AddWithSource(ts.Token, ts.AddedBy)
				done <- err
			}()

			select {
			case err := <-done:
				if err != nil {
					Workers.logger().Error("Failed to start worker", zap.Int("index", i), zap.String("source", ts.AddedBy), zap.Error(err))
					if ts.DBBotID > 0 {
						status := ""
						if IsInvalidBotTokenErr(err) {
							status = db.TokenStatusInvalid
						}
						_ = updateStreamingBotStatusFunc(ts.DBBotID, status, err.Error())
					}
				} else {
					atomic.AddInt32(&successfulStarts, 1)
					if ts.DBBotID > 0 {
						_ = updateStreamingBotStatusFunc(ts.DBBotID, db.TokenStatusValid, "")
					}
				}
			case <-ctx.Done():
				Workers.logger().Error("Timed out starting worker", zap.Int("index", i), zap.String("source", ts.AddedBy))
				if ts.DBBotID > 0 {
					_ = updateStreamingBotStatusFunc(ts.DBBotID, "", fmt.Sprintf("MTProto startup timed out (%s)", workerStartTimeout))
				}
			}
		}(i, toStart[i])
	}

	wg.Wait() // Wait for all goroutines to finish
	Workers.logger().Sugar().Infof("Successfully started %d/%d worker bots", successfulStarts, totalBots)
	return Workers, nil
}

var (
	startWorkerFunc              = startWorker
	workerStartTimeout           = 90 * time.Second
	listStreamingBotsDBFunc      = db.GetAllStreamingBots
	updateStreamingBotStatusFunc = db.UpdateStreamingBotStatus
)

// sessionKeyForBotToken returns a stable identifier (Telegram bot_id prefix before ':')
// so SQLite session files never collide when bots are removed or reordered.
func sessionKeyForBotToken(botToken string, fallbackIndex int) string {
	if parts := strings.SplitN(strings.TrimSpace(botToken), ":", 2); len(parts) == 2 && parts[0] != "" {
		return parts[0]
	}
	return fmt.Sprintf("%d", fallbackIndex)
}

func startWorker(l *zap.Logger, botToken string, index int) (*gotgproto.Client, error) {
	log := l.Named("Worker").Sugar()
	sessKey := sessionKeyForBotToken(botToken, index)
	log.Infof("Starting worker with index - %d (session=%s)", index, sessKey)
	var sessionType sessionMaker.SessionConstructor
	if config.ValueOf.UseSessionFile {
		sessionType = sessionMaker.SqlSession(sqlite.Open(fmt.Sprintf("sessions/worker-%s.session", sessKey)))
	} else {
		sessionType = sessionMaker.SimpleSession()
	}
	client, err := gotgproto.NewClient(
		int(config.ValueOf.ApiID),
		config.ValueOf.ApiHash,
		gotgproto.ClientTypeBot(botToken),
		&gotgproto.ClientOpts{
			Session:          sessionType,
			DisableCopyright: true,
			Middlewares:      GetFloodMiddleware(log.Desugar()),
		},
	)
	if err != nil {
		return nil, err
	}
	return client, nil
}
