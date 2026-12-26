package main

import (
	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/auth"
	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/cache"
	"EverythingSuckz/fsb/internal/commands"
	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/instancelock"
	"EverythingSuckz/fsb/internal/routes"
	"EverythingSuckz/fsb/internal/types"
	"EverythingSuckz/fsb/internal/urlmonitor"
	"EverythingSuckz/fsb/internal/utils"
	"EverythingSuckz/fsb/internal/wmqueue"
	workerreg "EverythingSuckz/fsb/internal/worker"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/gin-gonic/gin"
	"github.com/gotd/td/tg"
	"go.uber.org/zap"
)

var runCmd = &cobra.Command{
	Use:                "run",
	Short:              "Run the bot with the given configuration.",
	DisableSuggestions: false,
	Run:                runApp,
}

var startTime time.Time = time.Now()

func runApp(cmd *cobra.Command, args []string) {
	setupMemory()
	utils.InitLogger(false)
	config.Load(utils.Logger, cmd)
	utils.InitLogger(config.ValueOf.Dev)
	log := utils.Logger
	mainLogger := log.Named("Main")
	mainLogger.Info("Starting server")

	// ── Connect to MongoDB ────────────────────────────────────────────────────
	db.Connect()
	defer db.Disconnect()
	mainLogger.Info("MongoDB connected")

	// ── Single-active-instance lease ──────────────────────────────────────────
	// Redeploy var jaruna + navin instance ekach vela chalu asle tar doghe ek-ch
	// userbot session / bot token vaparatat => AUTH_KEY_DUPLICATED, session kharab.
	// Mhanun Telegram la touch karnyaadhi lease milepryant thamblo (STANDBY).
	// Standby madhe fakt /ping uttar deto (platform health-check pass hoto).
	setupGracefulShutdown(mainLogger)
	waitForPrimary(log, mainLogger)

	// ── Start URL Monitor (standalone — no dependency on bot or stream) ───────
	urlmonitor.Init(log)
	defer urlmonitor.StopAll()

	// ── Build router (loads HTML templates) ──────────────────────────────────
	router := getRouter(log)

	// ── Start Telegram bot ────────────────────────────────────────────────────
	mainBot, err := bot.StartClient(log)
	if err != nil {
		log.Sugar().Fatalf("Failed to start main bot: %v", err)
	}
	commands.MainBotClient = mainBot
	auth.SendTelegramOTP = bot.SendOTPToTelegram
	auth.GetBotUsername = bot.ActiveBotUsername // OTP-via-telegram wiring (import cycle टाळण्यासाठी DI)
	cache.InitCache(log)

	// Wire all commands hooks BEFORE starting background workers (avoids startup data race)
	commands.GetUserbotClient = bot.UserBot.GetClient
	commands.SyncChannelAdmins = bot.UserBot.AddBotsAsAdminsForChannel
	commands.UserbotStatus = func() (bool, string, string, string, string, int64) {
		info := bot.UserBot.Status()
		return info.Running, info.FirstName, info.LastName, info.Username, info.Phone, info.UserID
	}
	commands.UserbotSendCode = bot.UserBot.SendCode
	commands.UserbotVerifyCode = func(phone, phoneHash, code, password string) (string, string, string, string, string, int64, error) {
		sessionStr, info, err := bot.UserBot.VerifyCode(phone, phoneHash, code, password)
		return sessionStr, info.FirstName, info.LastName, info.Username, info.Phone, info.UserID, err
	}
	commands.UserbotStop = bot.UserBot.Stop
	commands.UserbotStartFromSession = bot.UserBot.StartFromSession
	commands.GetLiveUserbotClient = bot.UserBot.GetClient
	commands.ReconnectSystemUserbot = bot.UserBot.Reconnect
	commands.NotifyAdmins = bot.NotifyAllowedUsers
	commands.SendTelegramDMWithMarkup = func(userID int64, text string, markup interface{}) error {
		if m, ok := markup.(tg.ReplyMarkupClass); ok {
			return bot.SendTelegramDMWithMarkup(userID, text, m)
		}
		return bot.SendTelegramDM(userID, text)
	}

	// ── Start background janitor (auto-delete + cleanup) ──────────────────────
	janitorCtx, janitorCancel := context.WithCancel(context.Background())
	defer janitorCancel()
	go commands.StartJanitor(janitorCtx, mainBot, log)
	go commands.StartExpiryCleanup(janitorCtx, mainBot, log)
	go commands.StartAutoDelivery(janitorCtx, mainBot, log)
	go commands.StartMembershipWorker(janitorCtx, mainBot, log) // member validity: reminder + auto remove
	go commands.StartInviteTracker(janitorCtx, mainBot, log) // course invite links: vaparla ka te track (60s)
	go commands.StartAutoSync(janitorCtx, mainBot, log) // AutoSync: source → destination scheduled copy (bot madhun control)
	go commands.StartPendingCourseSend(janitorCtx, mainBot, log) // admin panel varun queue kelele course sends (user link zalyavar)
	go db.StartTGIDSweeper(janitorCtx, []int64(config.ValueOf.AllowedUsers), log) // old bot ला users दिसू नयेत

	workers, err := bot.StartWorkers(log)
	if err != nil {
		log.Sugar().Fatalf("Failed to start workers: %v", err)
	}
	workers.AddDefaultClient(mainBot, mainBot.Self)
	go bot.StartUserBotFromDB(log)
	go func() {
		defer recoverGo()
		time.Sleep(2 * time.Second)
		bot.NotifyAllowedUsers("🟢 Service restarted successfully!")
	}()
	// Watermark worker (course offline-download flow) साठी — download-bot token
	// आणि त्याच bot च्या स्वतःच्या client मधून resolve केलेला access_hash, दोन्ही
	// एकत्र (mismatch टाळायला — access_hash प्रत्येक bot साठी वेगळा असतो).
	commands.WorkerBotsList = func() []commands.WorkerBotInfo {
		var out []commands.WorkerBotInfo
		for _, w := range bot.Workers.ListSnapshot() {
			if w != nil && w.Self != nil {
				out = append(out, commands.WorkerBotInfo{ID: w.Self.ID, Username: w.Self.Username})
			}
		}
		return out
	}
	commands.GetDownloadBotForChannel = func(ctx context.Context, channelID int64) (string, int64, error) {
		workers := bot.GetWorkerOrder()
		if len(workers) == 0 {
			return "", 0, fmt.Errorf("no worker bots configured")
		}
		var lastErr error
		for _, w := range workers {
			if w == nil || w.Client == nil {
				continue
			}
			inputChannel, err := utils.GetChannelPeer(ctx, w.Client.API(), w.Client.PeerStorage, channelID)
			if err == nil {
				return w.BotToken, inputChannel.AccessHash, nil
			}
			lastErr = err
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("no worker available")
		}
		return "", 0, lastErr
	}
	// Silent pre-download (/predownload) साठी — upload सुद्धा त्याच bot-pool
	// मधून round-robin करतो (access_hash लागत नाही, फक्त token हवा).
	commands.GetNextUploadBotToken = func() (string, error) {
		workers := bot.GetWorkerOrder()
		if len(workers) == 0 {
			return "", fmt.Errorf("no worker bots configured")
		}
		return workers[0].BotToken, nil
	}
	// Sticky per-Colab-worker bot token resolver:
	// Each Colab worker_id consistently gets the SAME bot token (stable session,
	// no repeated reconnects) while spreading multiple Colab workers across all
	// available bots in the pool.
	// - Download: uses the worker's sticky bot (if it can access channelID, else fallback).
	// - Upload:
	//   * logOnly == true (silent /predownload): uses the SAME sticky bot for upload too
	//     (if it can access logChatID, else fallback to another bot / Main Bot) so all
	//     available bots share the pre-download load at full speed!
	//   * logOnly == false (private user delivery): UploadBotToken stays empty so Main Bot
	//     is always used for private user chats.
	wmqueue.ResolveWorkerTokens = func(ctx context.Context, workerID string, channelID, logChatID int64, logOnly bool) *wmqueue.WorkerTokenAssignment {
		workers := bot.GetWorkerOrderForKey(workerID)
		if len(workers) == 0 {
			return nil
		}
		out := &wmqueue.WorkerTokenAssignment{}
		var chosenDownloadWorker *bot.Worker

		if channelID != 0 {
			for _, w := range workers {
				if w == nil || w.Client == nil || w.BotToken == "" {
					continue
				}
				inputChannel, err := utils.GetChannelPeer(ctx, w.Client.API(), w.Client.PeerStorage, channelID)
				if err == nil && inputChannel != nil {
					out.DownloadBotToken = w.BotToken
					out.ChannelAccessHash = inputChannel.AccessHash
					chosenDownloadWorker = w
					break
				}
			}
		}

		if logOnly {
			// Prefer the same bot chosen for download so the Colab worker keeps ONE session
			// for both download and upload.
			candidates := make([]*bot.Worker, 0, len(workers)+1)
			if chosenDownloadWorker != nil {
				candidates = append(candidates, chosenDownloadWorker)
			}
			for _, w := range workers {
				if w == nil || w.Client == nil || w.BotToken == "" {
					continue
				}
				if chosenDownloadWorker != nil && w.BotToken == chosenDownloadWorker.BotToken {
					continue
				}
				candidates = append(candidates, w)
			}
			for _, w := range candidates {
				if logChatID != 0 {
					logPeer, err := utils.GetChannelPeer(ctx, w.Client.API(), w.Client.PeerStorage, logChatID)
					if err != nil || logPeer == nil {
						continue
					}
					out.UploadBotToken = w.BotToken
					out.LogAccessHash = logPeer.AccessHash
					break
				}
				out.UploadBotToken = w.BotToken
				break
			}
		}
		return out
	}
	// Watermark progress edits — HTTP Bot API ऐवजी आधी already-चालू असलेल्या
	// persistent MTProto connection वापरून बघतो (जास्त reliable — विशेषतः
	// Hugging Face सारख्या hosting वर जिथे नवीन outbound HTTPS connections
	// अधूनमधून वेळ जास्त लागतो/timeout होतो — "context deadline exceeded").
	// bot.ClientForToken ला client न सापडल्यास किंवा edit error आल्यास false
	// return होतो, आणि wmqueue.EditTgMessage आपोआप जुन्या HTTP मार्गावर
	// fallback होतो — त्यामुळे हे पूर्णपणे safe addition आहे.
	wmqueue.MTProtoEdit = func(botToken string, chatID int64, msgID int, text string) bool {
		client := bot.ClientForToken(botToken)
		if client == nil {
			return false
		}
		peer := client.PeerStorage.GetInputPeerById(chatID)
		if peer == nil {
			return false
		}
		editCtx, editCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer editCancel()
		_, err := client.API().MessagesEditMessage(editCtx, &tg.MessagesEditMessageRequest{
			Peer:    peer,
			ID:      msgID,
			Message: text,
		})
		if err != nil {
			// "message is not modified" निरुपद्रवी आहे — तेच text परत पाठवलं
			// गेलं, actual failure नाही. बाकी कुठलाही error असेल तर HTTP
			// fallback ला संधी द्यायला false return करतो.
			if strings.Contains(err.Error(), "MESSAGE_NOT_MODIFIED") {
				return true
			}
			// [FIX] FLOOD_WAIT (rpc 420) आधी फक्त log होऊन HTTP fallback कडे
			// जायचं — पण HTTP fallback सुद्धा त्याच बॉट session साठी अनेकदा
			// अयशस्वी होतो, आणि पुढच्या progress tick ला परत हेच घडायचं —
			// परिणाम: तासनतास (FLOOD_WAIT कधी कधी 50000+ सेकंद देतो) दर काही
			// सेकंदाला निष्फळ MTProto + HTTP दोन्ही प्रयत्न. आता FLOOD_WAIT
			// सेकंद parse करून wmqueue ला कळवतो — तोपर्यंत EditTgMessage हा
			// botToken साठी दोन्ही मार्ग (network ला हातही न लावता) skip करतो.
			if wait, ok := parseFloodWaitSeconds(err.Error()); ok {
				wmqueue.SetEditFloodWait(botToken, time.Now().Add(wait))
				log.Sugar().Warnw("wmqueue.MTProtoEdit: FLOOD_WAIT — pausing edits for this bot",
					"chatID", chatID, "msgID", msgID, "waitSeconds", wait.Seconds())
				return false
			}
			log.Sugar().Warnw("wmqueue.MTProtoEdit failed — falling back to HTTP", "chatID", chatID, "msgID", msgID, "err", err)
			return false
		}
		return true
	}
	// Registration Telegram notification hook (import cycle टाळायला — auth ← bot direct import karu shakat nahi)
	auth.NotifyAdmins = bot.NotifyAllowedUsers
	wmqueue.MTProtoNotify = func(text string) bool {
		bot.NotifyAllowedUsers(text)
		return true
	}
	// Bot cha PeerStorage redeploy nantar empty asto (fsb.session ephemeral
	// container madhe reset hoто) — LOG_CHANNEL members varun ALLOWED_USERS
	// cha access_hash automatic warm karto, manual "ek message pathवा" lागत nahi.
	bot.WarmAdminPeerCacheDelayed(log, 3*time.Second)
	bot.WarmUserPeerCacheDelayed(log, 5*time.Second) // सगळ्या linked users चा peer cache warm करतो
	bot.SetAttractiveBotMenuCommands(config.ValueOf.BotToken) // Telegram chat bar menu buttons register करतो

	// नवीन deploy असेल तरच (versionString बदलला असेल तरच) सर्व admins + linked
	// users ला "bug fixed, services working" announcement — crash-restart वर
	// परत परत spam होऊ नये म्हणून version-gate. Peer cache warm व्हायला वेळ
	// द्यायला 12 सेकंद उशिरा (वरच्या दोन्ही warm-calls नंतर).
	go func() {
		defer recoverGo()
		time.Sleep(12 * time.Second)
		announceDeployIfNewVersion(mainBot, log)
	}()

	// ── Init external worker pool (Koyeb workers) ─────────────────────────────
	// workerreg.Init reads WORKER_URLS / WORKER_URL1..N from config,
	// pings each worker, and starts background health checks.
	// Must run AFTER config.Load and bot startup.
	workerreg.Init(log)

	mainLogger.Info("Server started", zap.Int("port", config.ValueOf.Port))
	mainLogger.Info("File Stream Bot", zap.String("version", versionString))
	mainLogger.Sugar().Infof("Server is running at %s", config.ValueOf.Host)
	mainLogger.Sugar().Infof("External workers: %d healthy", workerreg.HealthyCount())

	srv := &http.Server{
		Addr:    fmt.Sprintf(":%d", config.ValueOf.Port),
		Handler: router,
		// Slowloris protection. No Read/WriteTimeout on purpose: video streams are long-lived.
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	err = srv.ListenAndServe()
	if err != nil {
		mainLogger.Sugar().Fatalf("Server failed to start: %v", err)
	}
}

// waitForPrimary — standby /ping server chalvun lease cha wait karto, lease
// milali ki standby server band karto (port real router la mokla hoto).
func waitForPrimary(log *zap.Logger, mainLogger *zap.Logger) {
	if !instancelock.Enabled() {
		return
	}
	standby := &http.Server{
		Addr:              fmt.Sprintf(":%d", config.ValueOf.Port),
		ReadHeaderTimeout: 15 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true,"message":"standby — waiting for previous instance to stop"}`))
		}),
	}
	standbyErr := make(chan error, 1)
	go func() { standbyErr <- standby.ListenAndServe() }()

	if err := instancelock.Acquire(context.Background(), log); err != nil {
		mainLogger.Sugar().Fatalf("instance lease acquire failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = standby.Shutdown(ctx)
	select {
	case <-standbyErr:
	case <-time.After(time.Second):
	}
}

// setupGracefulShutdown — SIGTERM/SIGINT (redeploy) var lease release karto,
// mhanje navin instance la 30s wait karava lagat nahi. Telegram clients cancel
// hotat, mhanun auth key doghanchya connection varun ek-ch veli vaparla jat nahi.
func setupGracefulShutdown(mainLogger *zap.Logger) {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		defer recoverGo()
		sig := <-sigCh
		mainLogger.Sugar().Infof("Shutdown signal %v — Telegram clients thambvun lease release karto", sig)
		bot.ShutdownAll()
		// Telegram connections properly close hoyla thoda vel
		time.Sleep(1500 * time.Millisecond)
		instancelock.Release()
		db.Disconnect()
		os.Exit(0)
	}()
}

// floodWaitRe — gotd चा rpc error text असा असतो:
// "rpc error code 420: FLOOD_WAIT (56374)" — कंसातला आकडा seconds आहे.
var floodWaitRe = regexp.MustCompile(`FLOOD_WAIT\s*\((\d+)\)`)

// parseFloodWaitSeconds — error text मधून FLOOD_WAIT चा seconds काढतो.
// सापडला नाही तर ok=false (सामान्य error, FLOOD_WAIT नाही).
func parseFloodWaitSeconds(errText string) (time.Duration, bool) {
	m := floodWaitRe.FindStringSubmatch(errText)
	if m == nil {
		return 0, false
	}
	secs, err := strconv.Atoi(m[1])
	if err != nil || secs <= 0 {
		return 0, false
	}
	return time.Duration(secs) * time.Second, true
}

// globalSecurityHeaders — सर्व routes वर security headers लावतो.
// XSS, clickjacking, MIME sniffing, info leak पासून protect करतो.
func globalSecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Clickjacking — page iframe मध्ये embed होणार नाही
		c.Header("X-Frame-Options", "DENY")

		// MIME sniffing — browser Content-Type ignore करणार नाही
		c.Header("X-Content-Type-Options", "nosniff")

		// XSS filter (older browsers साठी)
		c.Header("X-XSS-Protection", "1; mode=block")

		// Referrer — दुसऱ्या site वर URL leak होणार नाही
		c.Header("Referrer-Policy", "strict-origin-when-cross-origin")

		// HSTS — HTTPS वरच येणे force करतो (production only)
		if os.Getenv("DEV") != "true" {
			c.Header("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}

		// Server info hide करा
		c.Header("Server", "")

		// ── Content Security Policy ───────────────────────────────────────────
		// XSS attacks आणि malicious script injection रोखतो.
		// 'unsafe-inline' हे inline <script> / <style> tags साठी आवश्यक आहे.
		// object-src 'none': Flash/plugins block करतो.
		// base-uri 'self': base tag injection रोखतो.
		c.Header("Content-Security-Policy",
			"default-src 'self'; "+
				"script-src 'self' 'unsafe-inline' 'unsafe-eval'; "+
				"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; "+
				"font-src 'self' https://fonts.gstatic.com data:; "+
				"img-src 'self' data: https: blob:; "+
				"media-src 'self' blob:; "+
				"connect-src 'self'; "+
				"frame-src 'none'; "+
				"object-src 'none'; "+
				"base-uri 'self'",
		)

		// Permissions Policy — camera/mic/location access block करतो
		c.Header("Permissions-Policy", "camera=(), microphone=(), geolocation=()")

		c.Next()
	}
}

// trustedProxyList — reverse proxies whose X-Forwarded-For header is believed.
// TRUSTED_PROXIES=comma separated IPs/CIDRs. "*" = trust everyone (old, spoofable
// behaviour). Default = loopback + private ranges, which covers the usual PaaS
// load balancers (Koyeb/Render/HF/Docker). Behind Cloudflare or any proxy with
// PUBLIC addresses, add that proxy's CIDRs here, otherwise every client appears
// to come from the proxy IP.
func trustedProxyList(log *zap.Logger) []string {
	raw := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES"))
	if raw == "*" {
		log.Sugar().Warn("TRUSTED_PROXIES=* — client IPs can be spoofed via X-Forwarded-For")
		return []string{"0.0.0.0/0", "::/0"}
	}
	if raw == "" {
		return []string{
			"127.0.0.0/8", "::1/128",
			"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
			"100.64.0.0/10", "fc00::/7",
		}
	}
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// redactPath hides secret tokens that are carried in the URL path, so they do
// not end up in access logs.
func redactPath(p string) string {
	for _, prefix := range []string{
		"/stream/", "/watch/", "/watch-stream/", "/pdf-download/", "/pdf-view/",
		"/worker-stream/", "/api/colab/tempfile/", "/api/watch/position/",
	} {
		if strings.HasPrefix(p, prefix) {
			return prefix + "<redacted>"
		}
	}
	return p
}

func getRouter(log *zap.Logger) *gin.Engine {
	if config.ValueOf.Dev {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}

	router := gin.New()
	// [SECURITY] Without this gin trusts X-Forwarded-For from EVERYONE, so any
	// client could fake its IP (bypassing the admin brute-force limiter and
	// ADMIN_ALLOWED_IPS). Only the proxies listed here may set it.
	if err := router.SetTrustedProxies(trustedProxyList(log)); err != nil {
		log.Sugar().Warnf("TRUSTED_PROXIES invalid (%v) — trusting no proxy headers", err)
		_ = router.SetTrustedProxies(nil)
	}
	router.Use(gin.Recovery())
	router.Use(prefixAwareLogger())
	router.Use(gin.ErrorLogger())
	router.Use(globalSecurityHeaders())

	router.LoadHTMLGlob("web/*.html")
	router.Static("/static", "web/static")

	router.GET("/ping", func(ctx *gin.Context) {
		ctx.JSON(http.StatusOK, types.RootResponse{
			Message: "Server is running.",
			Ok:      true,
			Uptime:  utils.TimeFormat(uint64(time.Since(startTime).Seconds())),
		})
	})

	router.StaticFile("/1713b039-f83f-40fd-936c-7225cf5ba339.txt", "web/1713b039-f83f-40fd-936c-7225cf5ba339.txt")

	routes.Load(log, router)

	return router
}

// prefixAwareLogger — Gin v1.9 compatible custom logger middleware.
// SkipPaths exact match करतो, पण /api/watch/position/<token> सारखे
// dynamic paths skip करायला prefix check लागतो.
func prefixAwareLogger() gin.HandlerFunc {
	skipExact := map[string]bool{
		"/": true, "/courses": true, "/login": true, "/ping": true,
	}
	skipPrefixes := []string{
		"/api/watch/position/",
		"/api/worker/stream-check",
		"/api/presence/ping",
		"/api/colab/poll",
		"/api/colab/progress",
		"/api/admin/stream/live",
	}
	logger := gin.LoggerWithConfig(gin.LoggerConfig{
		Formatter: func(p gin.LogFormatterParams) string {
			return fmt.Sprintf("[GIN] %s | %3d | %13v | %15s | %-7s %q\n",
				p.TimeStamp.Format("2006/01/02 - 15:04:05"), p.StatusCode, p.Latency,
				p.ClientIP, p.Method, redactPath(p.Path))
		},
	})
	return func(c *gin.Context) {
		p := c.Request.URL.Path
		if skipExact[p] {
			c.Next()
			return
		}
		for _, prefix := range skipPrefixes {
			if strings.HasPrefix(p, prefix) {
				c.Next()
				return
			}
		}
		logger(c)
	}
}

