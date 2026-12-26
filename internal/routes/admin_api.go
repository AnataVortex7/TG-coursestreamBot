// internal/routes/admin_api.go
package routes

import (
	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/auth"
	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/commands"
	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/email"
	"EverythingSuckz/fsb/internal/urlmonitor"
	"EverythingSuckz/fsb/internal/utils"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	fmt "fmt"
	golog "log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gotd/td/tg"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// ─── Admin credentials from env ──────────────────────────────────────────────
// Set ADMIN_USER and ADMIN_PASS in your .env file.
// Defaults to  if not set.

func adminUser() string {
	if v := os.Getenv("ADMIN_USER"); v != "" {
		return v
	}
	return ""
}

func adminPass() string {
	if v := os.Getenv("ADMIN_PASS"); v != "" {
		return v
	}
	return ""
}

// ─── Admin session store (in-memory, HttpOnly cookie) ────────────────────────

var (
	adminSessions   sync.Map // token(string) → true (persistent until explicit Logout)
	adminCookieName = "fsb_admin"
	adminSessionTTL = 365 * 24 * time.Hour
)

func hashAdminToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func isAdminTokenValid(tok string) bool {
	if tok == "" {
		return false
	}
	if _, ok := adminSessions.Load(tok); ok {
		return true
	}
	// Server restart/redeploy nantar DB madhun session restore kara (jo paryant Logout kela nahi).
	if stored := db.GetWebAdminSessionHash(); stored != "" && secureEqual(hashAdminToken(tok), stored) {
		adminSessions.Store(tok, true)
		return true
	}
	return false
}

func genAdminToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ─── Brute Force Limiter ──────────────────────────────────────────────────────
// Per-IP: max 5 attempts per 15 min → 30 min lockout.
// Attempts are counted BEFORE the credentials are checked and under a mutex, so
// a burst of parallel requests cannot slip past the limit (the old
// check-then-record flow was racy and mutated shared state without a lock).
// The IP comes from c.ClientIP(), which is only spoof-proof when TRUSTED_PROXIES
// is configured correctly (see cmd/fsb/run.go).

type loginAttempt struct {
	attempts int
	first    time.Time
	lockedAt time.Time
}

var (
	loginMu         sync.Mutex
	loginAttempts   = map[string]*loginAttempt{}
	maxFailures     = 5
	window          = 15 * time.Minute
	lockoutDuration = 30 * time.Minute
)

// beginLoginAttempt counts one attempt for ip. locked=true → reject the request.
func beginLoginAttempt(ip string) (locked bool, remaining time.Duration) {
	loginMu.Lock()
	defer loginMu.Unlock()
	now := time.Now()

	// keep the map bounded (spoofed / rotating IPs)
	if len(loginAttempts) > 5000 {
		for k, v := range loginAttempts {
			lockExpired := v.lockedAt.IsZero() || now.After(v.lockedAt.Add(lockoutDuration))
			if lockExpired && now.Sub(v.first) > window {
				delete(loginAttempts, k)
			}
		}
	}

	a := loginAttempts[ip]
	if a == nil {
		a = &loginAttempt{first: now}
		loginAttempts[ip] = a
	}
	if !a.lockedAt.IsZero() {
		unlockAt := a.lockedAt.Add(lockoutDuration)
		if now.Before(unlockAt) {
			return true, unlockAt.Sub(now)
		}
		*a = loginAttempt{first: now} // lockout expired
	}
	if now.Sub(a.first) > window {
		*a = loginAttempt{first: now} // window expired
	}
	a.attempts++
	if a.attempts > maxFailures {
		a.lockedAt = now
		log.Warn(fmt.Sprintf("Admin brute force lockout: IP %s (%d attempts)", ip, a.attempts))
		return true, lockoutDuration
	}
	return false, 0
}

// attemptsLeftAfterFailure — attempts remaining after a failed login; locks
// the IP immediately when it reaches 0.
func attemptsLeftAfterFailure(ip string) int {
	loginMu.Lock()
	defer loginMu.Unlock()
	a := loginAttempts[ip]
	if a == nil {
		return 0
	}
	left := maxFailures - a.attempts
	if left <= 0 && a.lockedAt.IsZero() {
		a.lockedAt = time.Now()
		log.Warn(fmt.Sprintf("Admin brute force lockout: IP %s (%d attempts)", ip, a.attempts))
	}
	if left < 0 {
		left = 0
	}
	return left
}

func recordSuccess(ip string) {
	loginMu.Lock()
	delete(loginAttempts, ip) // success → counter reset
	loginMu.Unlock()
}

// secureEqual compares two strings in constant time without leaking their length.
func secureEqual(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// ─── Admin IP whitelist (optional) ───────────────────────────────────────────
// ADMIN_ALLOWED_IPS="1.2.3.4,5.6.7.8" set केल्यास फक्त त्याच IPs ला login होतो.
// Not set = all IPs allowed.

func allowedAdminIPs() []string {
	v := os.Getenv("ADMIN_ALLOWED_IPS")
	if v == "" {
		return nil
	}
	var ips []string
	for _, ip := range strings.Split(v, ",") {
		if trimmed := strings.TrimSpace(ip); trimmed != "" {
			ips = append(ips, trimmed)
		}
	}
	return ips
}

func isIPAllowed(ip string) bool {
	allowed := allowedAdminIPs()
	if len(allowed) == 0 {
		return true // whitelist नाही — सर्व allow
	}
	for _, a := range allowed {
		if a == ip {
			return true
		}
	}
	return false
}

// isAdminLoggedIn — cookie check करतो, web.go मधून पण वापरता येतो
func isAdminLoggedIn(c *gin.Context) bool {
	tok, err := c.Cookie(adminCookieName)
	if err != nil || tok == "" {
		return false
	}
	return isAdminTokenValid(tok)
}

// adminLogin — POST /api/admin/login
func adminLogin(c *gin.Context) {
	ip := c.ClientIP()

	// ── 1. IP whitelist check ─────────────────────────────────────────────────
	if !isIPAllowed(ip) {
		log.Warn(fmt.Sprintf("Admin login blocked: IP %s not in whitelist", ip))
		c.JSON(http.StatusForbidden, gin.H{"error": "Access denied"})
		return
	}

	// ── 2. Brute force check (attempt is counted up-front) ────────────────────
	if locked, remaining := beginLoginAttempt(ip); locked {
		mins := int(remaining.Minutes()) + 1
		log.Warn(fmt.Sprintf("Admin login blocked (lockout): IP %s, %dm remaining", ip, mins))
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": fmt.Sprintf("Too many failed attempts. Try again in %d minutes.", mins),
		})
		return
	}

	// ── 3. Credentials ────────────────────────────────────────────────────────
	u := strings.TrimSpace(c.PostForm("user"))
	p := c.PostForm("pass")
	if u == "" || p == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "user ani pass required"})
		return
	}

	// Constant-time comparison — timing attack नाही
	configured := adminUser() != "" && adminPass() != ""
	uOK := secureEqual(u, adminUser())
	pOK := secureEqual(p, adminPass())

	if !configured || !uOK || !pOK {
		left := attemptsLeftAfterFailure(ip)
		log.Warn(fmt.Sprintf("Admin login failed: IP %s, user=%q, attempts_left=%d", ip, u, left))
		if left <= 0 {
			c.JSON(http.StatusTooManyRequests, gin.H{
				"error": fmt.Sprintf("Too many failed attempts. Locked for %d minutes.", int(lockoutDuration.Minutes())),
			})
		} else {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": fmt.Sprintf("Invalid credentials. %d attempts remaining.", left),
			})
		}
		return
	}

	// ── 4. Success ────────────────────────────────────────────────────────────
	recordSuccess(ip)

	// Single active session — जुने sessions invalidate करतो
	adminSessions.Range(func(k, _ any) bool {
		adminSessions.Delete(k)
		return true
	})

	tok := genAdminToken()
	adminSessions.Store(tok, true)
	_ = db.SetWebAdminSessionHash(hashAdminToken(tok))

	// Secure=true in production (HTTPS), false in dev
	secure := !config.ValueOf.Dev
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(adminCookieName, tok, int(adminSessionTTL.Seconds()), "/", "", secure, true)

	log.Info(fmt.Sprintf("Admin login success: IP %s", ip))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// adminLogout — POST /api/admin/logout
func adminLogout(c *gin.Context) {
	if tok, err := c.Cookie(adminCookieName); err == nil {
		adminSessions.Delete(tok)
	}
	_ = db.ClearWebAdminSession()
	c.SetCookie(adminCookieName, "", -1, "/", "", false, true)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// adminAuthMiddleware — session check + Origin validation + CSRF (for mutating requests).
func adminAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		// ── 1. Session cookie check ───────────────────────────────────────────
		tok, err := c.Cookie(adminCookieName)
		if err != nil || tok == "" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			c.Abort()
			return
		}
		if !isAdminTokenValid(tok) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Session expired"})
			c.Abort()
			return
		}

		// ── 2. Origin header validation (#6) ──────────────────────────────────
		// Browser cross-origin requests मध्ये Origin header येतो.
		// Same-origin requests किंवा non-browser clients मध्ये Origin नसतो — allow.
		if origin := c.GetHeader("Origin"); origin != "" {
			if !isAllowedOrigin(origin) {
				c.JSON(http.StatusForbidden, gin.H{"error": "Invalid origin"})
				c.Abort()
				return
			}
		}

		// ── 3. CSRF check for mutating methods (#2) ───────────────────────────
		// CSRFRequired middleware इथे delegate केला —
		// admin group च्या सर्व POST/DELETE/PUT/PATCH requests validate होतात.
		auth.CSRFRequired(c)
		if c.IsAborted() {
			return
		}

		c.Next()
	}
}

// isAllowedOrigin — Origin header config च्या host शी match करतो.
// Dev mode मध्ये localhost/127.0.0.1 पण allow करतो.
func isAllowedOrigin(origin string) bool {
	host := strings.TrimRight(config.ValueOf.Host, "/")
	if strings.EqualFold(origin, host) {
		return true
	}
	// Dev mode — localhost allow
	if config.ValueOf.Dev {
		return strings.HasPrefix(origin, "http://localhost") ||
			strings.HasPrefix(origin, "http://127.0.0.1")
	}
	return false
}

// ─── Register all admin API routes ───────────────────────────────────────────

func (e *allRoutes) LoadAdminAPI(r *Route) {
	// Public endpoints — no auth required
	r.Engine.POST("/api/admin/login", adminLogin)
	r.Engine.POST("/api/admin/logout", adminAuthMiddleware(), adminLogout)

	api := r.Engine.Group("/api/admin", adminAuthMiddleware())

	// Health ping — used by frontend to verify login
	api.GET("/ping", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	// Stats
	api.GET("/stats", adminStats)

	// Users
	api.GET("/users", adminListUsers)
	api.POST("/users", adminAddUser)
	api.DELETE("/users/:id", adminDeleteUser)
	api.POST("/users/:id/send-course", adminSendCourseToUser)

	// Courses
	api.GET("/courses", adminListCourses)
	api.POST("/courses", adminAddCourse)
	api.PUT("/courses/:id", adminEditCourse)
	api.POST("/courses/:id/bulk-rename", adminBulkRenameFiles)
	api.DELETE("/courses/:id", adminDeleteCourse)

	// Sync — background goroutine using bot's Telegram client
	api.POST("/sync", adminSyncChannel)

	// Sessions
	api.GET("/sessions", adminListSessions)
	api.POST("/sessions/kill", adminKillSession)

	// Access — accepts user_id directly from dropdown
	api.POST("/access/grant", adminGrantAccess)
	api.POST("/access/revoke", adminRevokeAccess)

	// Messaging — admin user la message pathavto
	api.POST("/send-message", adminSendMessageToUser)

	registerAdminInboxAPI(api) // Admin Inbox

	// ─── Broadcast ───────────────────────────────────────────────────────────
	api.POST("/broadcast", adminBroadcast)
	api.GET("/announcements", adminListAnnouncements)
	api.DELETE("/announcements/:id", adminDeleteAnnouncement)

	// ─── URL Monitor ─────────────────────────────────────────────────────────
	api.GET("/urlmonitor", adminURLMonitorList)
	api.POST("/urlmonitor", adminURLMonitorAdd)
	api.DELETE("/urlmonitor/:id", adminURLMonitorRemove)
	api.GET("/urlmonitor/:id/history", adminURLMonitorHistory)
	api.POST("/urlmonitor/:id/check", adminURLMonitorCheck)

	// ── Workers (admin panel) ─────────────────────────────────────────────────
	// adminAuthMiddleware() automatically applied via the api group above.
	// Normal users cannot reach these — admin session + CSRF + Origin required.
	api.GET("/worker/list", handleAdminWorkerList)
	api.POST("/worker/add", handleAdminWorkerAdd)
	api.DELETE("/worker/remove", handleAdminWorkerRemove)

	// ── Streaming Bot Tokens (permanent admin-added Telegram worker bots) ────
	api.GET("/streaming-bots/list", handleAdminStreamingBotList)
	api.POST("/streaming-bots/add", handleAdminStreamingBotAdd)
	api.POST("/streaming-bots/check", handleAdminStreamingBotCheck)
	api.POST("/streaming-bots/sync", handleAdminStreamingBotSync)
	api.GET("/streaming-bots/sync-status", handleAdminStreamingBotSyncStatus)
	api.DELETE("/streaming-bots/remove", handleAdminStreamingBotRemove)
	api.DELETE("/streaming-bots/remove-invalid", handleAdminStreamingBotRemoveInvalid)

	// ── Live streams — admin panel real-time stream tracking ──────────────
	api.GET("/stream/live", handleAdminLiveStreams)

	// ── User password change & impersonate ────────────────────────────────
	api.PUT("/users/:id/password", adminChangeUserPassword)
	api.POST("/users/:id/impersonate", adminImpersonateUser)
	api.PUT("/users/:id/special", adminToggleSpecialUser)
	api.GET("/users/:id/watch-summary", adminGetUserWatchSummary)
	api.GET("/users/:id/watch-history/:course_id", adminGetUserWatchHistoryForCourse)
	api.GET("/users/:id/messages", adminGetUserMessages)

	// ── Settings ─────────────────────────────────────────────────────────
	api.GET("/settings/telegram-contact", adminGetTelegramContact)
	api.POST("/settings/telegram-contact", adminSetTelegramContact)

	// ── Colab selective disable toggles ─────────────────────────────────
	api.GET("/settings/colab", adminGetColabToggles)
	api.POST("/settings/colab", adminSetColabToggles)

	registerAdminCommandsAPI(api)
}

// GET /api/admin/settings/colab
func adminGetColabToggles(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"ok":              true,
		"disable_userbot": db.GetSettingBool(db.SettingColabDisableUserbotDL, false),
		"disable_non_wm":  db.GetSettingBool(db.SettingColabDisableNonWM, false),
	})
}

// POST /api/admin/settings/colab  { "disable_userbot": bool?, "disable_non_wm": bool? }
// फक्त पाठवलेली fields बदलतात.
func adminSetColabToggles(c *gin.Context) {
	var req struct {
		DisableUserbot *bool `json:"disable_userbot"`
		DisableNonWM   *bool `json:"disable_non_wm"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	if req.DisableUserbot != nil {
		if err := db.SetSettingBool(db.SettingColabDisableUserbotDL, *req.DisableUserbot); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}
	if req.DisableNonWM != nil {
		if err := db.SetSettingBool(db.SettingColabDisableNonWM, *req.DisableNonWM); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}
	adminGetColabToggles(c)
}

// ═══════════════════════════════════════════════════════════════════════════════
// STATS
// ═══════════════════════════════════════════════════════════════════════════════

func adminStats(c *gin.Context) {
	users, _ := db.ListUsers()
	courses, _ := db.ListAllCourses()
	sessions, _ := db.ListActiveSessions()

	activeUsers := 0
	for _, u := range users {
		if u.IsActive {
			activeUsers++
		}
	}

	totalFiles := int64(0)
	for _, co := range courses {
		n, _ := db.CountCachedFiles(co.ID)
		totalFiles += n
	}

	c.JSON(http.StatusOK, gin.H{
		"users":        len(users),
		"active_users": activeUsers,
		"courses":      len(courses),
		"files":        totalFiles,
		"sessions":     len(sessions),
	})
}

// ═══════════════════════════════════════════════════════════════════════════════
// USERS
// ═══════════════════════════════════════════════════════════════════════════════

// userWithStats — adminListUsers cha response, User struct + derived stats
// (videos watched) — User struct la touch na karता.
type userWithStats struct {
	db.User
	VideosWatched int64 `json:"videos_watched"`
}

func adminListUsers(c *gin.Context) {
	users, err := db.ListUsers()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// EKACH aggregation call madhe SAGLYA users cha watched-videos count
	// (N+1 query टाळण्यासाठी — free-tier DB var efficient rahaव).
	countMap, cErr := db.CountDistinctVideosWatchedBulk()
	if cErr != nil {
		countMap = map[string]int64{} // fail-soft — count 0 dakhवेल, list tutणार nahi
	}

	result := make([]userWithStats, 0, len(users))
	for _, u := range users {
		result = append(result, userWithStats{
			User:          u,
			VideosWatched: countMap[u.ID.Hex()],
		})
	}
	c.JSON(http.StatusOK, result)
}

// GET /api/admin/users/:id/watch-summary
// User ne ज्या-ज्या courses madhe kahi baghitले aahe, tyanchi list +
// pratyekat kiti vegळी lectures (drill-down sathi pahila step).
func adminGetUserWatchSummary(c *gin.Context) {
	userID, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}
	summary, err := db.GetUserWatchedCoursesSummary(userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, summary)
}

// watchHistoryEntry — admin drill-down response, WatchHistory + lecture title
// (CachedFile var join karून).
type watchHistoryEntry struct {
	Title        string    `json:"title"`
	ViewCount    int       `json:"view_count"`
	LastViewedAt time.Time `json:"last_viewed_at"`
}

// GET /api/admin/users/:id/watch-history/:course_id
// User ne ya specific course madhe konte lectures kevha baghitले (last-viewed
// vel, repeat-view count sकट).
func adminGetUserWatchHistoryForCourse(c *gin.Context) {
	userID, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}
	courseID, err := primitive.ObjectIDFromHex(c.Param("course_id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course ID"})
		return
	}

	history, err := db.GetWatchHistoryForCourse(userID, courseID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// message_id -> title lookup, ekaच query madhe (N+1 टाळण्यासाठी)
	files, _ := db.FilesForCourse(courseID)
	titleByMsgID := make(map[int]string, len(files))
	for _, f := range files {
		titleByMsgID[f.MessageID] = f.Title
	}

	result := make([]watchHistoryEntry, 0, len(history))
	for _, h := range history {
		title := titleByMsgID[h.MessageID]
		if title == "" {
			title = "(deleted file)"
		}
		result = append(result, watchHistoryEntry{
			Title:        title,
			ViewCount:    h.ViewCount,
			LastViewedAt: h.LastViewedAt,
		})
	}
	c.JSON(http.StatusOK, result)
}

// GET /api/admin/users/:id/messages
// Admin ne ya user la pathवलेले sagle messages + read status.
func adminGetUserMessages(c *gin.Context) {
	userID, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}
	msgs, err := db.ListUserMessages(userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, msgs)
}

func adminAddUser(c *gin.Context) {
	var req struct {
		FullName string `json:"full_name"`
		Mobile   string `json:"mobile"`
		Email    string `json:"email"`
		Password string `json:"password"`
		Confirm  string `json:"confirm_password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}

	req.FullName = strings.TrimSpace(req.FullName)
	req.Mobile = strings.TrimSpace(req.Mobile)
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))

	if req.FullName == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Full name is required"})
		return
	}
	if req.Mobile == "" && req.Email == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Mobile number or email is required"})
		return
	}
	if len(req.Password) < 6 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password must be at least 6 characters"})
		return
	}
	if req.Password != req.Confirm {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Passwords do not match"})
		return
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to process password"})
		return
	}

	user, err := db.CreateUserFull("", req.FullName, req.Mobile, req.Email, hash)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, user)
}

// DELETE /api/admin/users/:id
//
// PERMANENT delete — "disable" nahi. User cha sarva data DB madhun kayamcha jato:
// users, access, sessions, watch history, delivered cache, sent-lecture tracking,
// auto-delivery state, offline tokens, guard, messages, OTP/login-attempt/pending
// registration records, relay map, pending course sends ... (db.PurgeUserCompletely).
//
// Tyaaadhi (best-effort) bot ne tyachya Telegram chat madhe pathavlele lectures
// delete karto. Nantar bot cha in-memory "linked" cache pusto, mhanje user parat bot
// var msg takla ki tyala nava (unregistered) user mhanun Verification popup yeto.
func adminDeleteUser(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}
	user, err := db.GetUserByID(id)
	if err != nil || user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User sapadla nahi (aadhich delete zala asel)"})
		return
	}

	res, err := commands.DeleteUserPermanently(user)
	if err != nil {
		status := http.StatusInternalServerError
		if err == db.ErrProtectedUser {
			status = http.StatusForbidden
		}
		golog.Printf("[admin] delete user %s FAILED: %v", id.Hex(), err)
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok":               true,
		"deleted":          res.DB,
		"telegram_deleted": res.TelegramDeleted,
		"telegram_failed":  res.TelegramFailed,
	})
}

// POST /api/admin/users/:id/send-course   body: {"course_id":"..."}
//
// User la tyacha course Telegram var pathavto. User ne ajun bot var msg kela nasel /
// link nasel tar queue hoto ani user ne bot var msg takun Verification (number share)
// purna kela ki apoaap jato (commands.StartPendingCourseSend).
func adminSendCourseToUser(c *gin.Context) {
	userID, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}
	var req struct {
		CourseID string `json:"course_id"`
		From     int    `json:"from"`
		To       int    `json:"to"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.CourseID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Course select kara"})
		return
	}
	courseID, err := primitive.ObjectIDFromHex(req.CourseID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course ID"})
		return
	}
	var res *commands.SendCourseResult
	if req.From > 0 || req.To > 0 {
		res, err = commands.SendCourseRange(userID, courseID, req.From, req.To)
	} else {
		res, err = commands.SendCourseToUser(userID, courseID)
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "queued": res.Queued, "lectures": res.Lectures})
}

// ═══════════════════════════════════════════════════════════════════════════════
// COURSES
// ═══════════════════════════════════════════════════════════════════════════════

type courseWithFiles struct {
	db.Course
	Files int64 `json:"files"`
}

func adminListCourses(c *gin.Context) {
	courses, err := db.ListAllCourses()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	result := make([]courseWithFiles, 0, len(courses))
	for _, co := range courses {
		n, _ := db.CountCachedFiles(co.ID)
		result = append(result, courseWithFiles{Course: co, Files: n})
	}
	c.JSON(http.StatusOK, result)
}

func adminAddCourse(c *gin.Context) {
	var req struct {
		Title       string `json:"title"`
		Description string `json:"description"`
		Thumbnail   string `json:"thumbnail"`
		Price       string `json:"price"`
		BuyLink     string `json:"buy_link"`
		ChannelID   int64  `json:"channel_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}
	if strings.TrimSpace(req.Title) == "" || req.ChannelID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Title and Channel ID are required"})
		return
	}
	course, err := db.CreateCourse(req.Title, req.Description, req.Thumbnail, req.Price, req.BuyLink, req.ChannelID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// Channel madhe userbot admin/owner असेल tar sagle bots (main bot + worker
	// bots) automatic admin karaychा प्रयत्न background madhe होतो — /addcourse
	// Telegram command madhe je already hote, tech ata admin panel varun
	// course add kelyavar pn hoईल.
	if commands.SyncChannelAdmins != nil {
		go commands.SyncChannelAdmins(req.ChannelID)
	}

	// Background goroutine: sarv registered users la "New Course" email pathav
	go func(courseTitle, courseBuyLink, coursePrice string) {
		users, err := db.ListUsers()
		if err != nil {
			golog.Printf("[NewCourse] ListUsers error: %v", err)
			return
		}
		appName := os.Getenv("BREVO_FROM_NAME")
		if appName == "" {
			appName = "ONLINE COURSE"
		}
		sent, skipped := 0, 0
		for _, u := range users {
			if u.Email == "" {
				skipped++
				continue
			}
			if err := email.SendNewCourseNotification(u.Email, u.FullName, courseTitle, courseBuyLink, coursePrice, appName); err != nil {
				golog.Printf("[NewCourse] Email to %s failed: %v", u.Email, err)
			} else {
				sent++
			}
		}
		golog.Printf("[NewCourse] '%s' — email pathavla: %d, skipped (no email): %d", courseTitle, sent, skipped)
	}(course.Title, course.BuyLink, course.Price)

	c.JSON(http.StatusOK, course)
}

// PUT /api/admin/courses/:id
// Partial update — jevdhe fields body madhe pathavle teвdheच update hotat
// (title, description, thumbnail, price, buy_link). channel_id ithun
// badalता yet nahi (worker-bot admin sync shi tied aahe, course create
// kelyavar fix raहायla pahije).
func adminEditCourse(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course ID"})
		return
	}

	existing, err := db.GetCourseByID(id)
	if err != nil || existing == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Course not found"})
		return
	}

	var req struct {
		Title       *string `json:"title"`
		Description *string `json:"description"`
		Thumbnail   *string `json:"thumbnail"`
		Price       *string `json:"price"`
		BuyLink     *string `json:"buy_link"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}

	fields := bson.M{}
	if req.Title != nil {
		if strings.TrimSpace(*req.Title) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Title cannot be empty"})
			return
		}
		fields["title"] = *req.Title
	}
	if req.Description != nil {
		fields["description"] = *req.Description
	}
	if req.Thumbnail != nil {
		fields["thumbnail"] = *req.Thumbnail
	}
	if req.Price != nil {
		fields["price"] = *req.Price
	}
	if req.BuyLink != nil {
		fields["buy_link"] = *req.BuyLink
	}

	if len(fields) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No fields to update"})
		return
	}

	if err := db.UpdateCourse(id, fields); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	updated, _ := db.GetCourseByID(id)
	c.JSON(http.StatusOK, gin.H{"ok": true, "course": updated})
}

// POST /api/admin/courses/:id/bulk-rename
// Body: { "find": "...", "replace": "...", "fields": ["title","caption"], "case_sensitive": false, "dry_run": true }
// dry_run=true -> kahihi save hot nahi, fakt kiti files match होतील ani 5
// examples (before → after) return hotat (preview sathi). dry_run=false ->
// prत्यक्ष update hoто, sagle matching files EKACH call madhe.
func adminBulkRenameFiles(c *gin.Context) {
	courseID, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course ID"})
		return
	}

	var req struct {
		Find          string   `json:"find"`
		Replace       string   `json:"replace"`
		Fields        []string `json:"fields"`
		CaseSensitive bool     `json:"case_sensitive"`
		DryRun        bool     `json:"dry_run"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}
	if strings.TrimSpace(req.Find) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Find text required"})
		return
	}
	validFields := map[string]bool{"title": true, "caption": true, "file_name": true}
	for _, f := range req.Fields {
		if !validFields[f] {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid field: " + f})
			return
		}
	}
	if len(req.Fields) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Select at least one field (title/caption/file_name)"})
		return
	}

	matched, modified, examples, err := db.BulkReplaceInCachedFiles(
		courseID, req.Find, req.Replace, req.Fields, req.CaseSensitive, req.DryRun,
	)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":             true,
		"dry_run":        req.DryRun,
		"matched_count":  matched,
		"modified_count": modified,
		"examples":       examples,
	})
}

func adminDeleteCourse(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course ID"})
		return
	}
	if err := db.DeleteCourse(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	_ = db.DeleteCachedFilesForCourse(id)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// ═══════════════════════════════════════════════════════════════════════════════
// SYNC CHANNEL — background goroutine, bot's Telegram client directly
// ═══════════════════════════════════════════════════════════════════════════════

func adminSyncChannel(c *gin.Context) {
	var req struct {
		CourseID string `json:"course_id"`
		Start    int    `json:"start"`
		End      int    `json:"end"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}
	if req.CourseID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Course ID required"})
		return
	}
	if req.Start < 1 || req.End < req.Start {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Start ≥ 1 ani End ≥ Start pahije"})
		return
	}

	courseID, err := primitive.ObjectIDFromHex(req.CourseID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course ID"})
		return
	}

	course, err := db.GetCourseByID(courseID)
	if err != nil || course == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Course not found"})
		return
	}
	if course.ChannelID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Ya course la Telegram channel set nahi"})
		return
	}

	client := commands.MainBotClient
	if client == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Bot client ready nahi — bot started aahe ka check kara"})
		return
	}

	startID := req.Start
	endID := req.End

	// Background goroutine — API immediately return karto
	go func() {
		defer recoverGo()
		ctx := context.Background()
		const batchSize = 100

		channel, err := utils.GetChannelPeer(ctx, client.API(), client.PeerStorage, course.ChannelID)
		if err != nil {
			golog.Printf("[AdminSync] GetChannelPeer failed for %s: %v", course.Title, err)
			return
		}

		total := 0
		skipped := 0

		for batchStart := startID; batchStart <= endID; batchStart += batchSize {
			batchEnd := batchStart + batchSize - 1
			if batchEnd > endID {
				batchEnd = endID
			}

			ids := make([]tg.InputMessageClass, 0, batchEnd-batchStart+1)
			for id := batchStart; id <= batchEnd; id++ {
				ids = append(ids, &tg.InputMessageID{ID: id})
			}

			res, fetchErr := client.API().ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
				Channel: channel,
				ID:      ids,
			})
			if fetchErr != nil {
				golog.Printf("[AdminSync] Fetch failed: %v", fetchErr)
				break
			}

			messages, ok := res.(*tg.MessagesChannelMessages)
			if !ok {
				golog.Printf("[AdminSync] Unexpected Telegram response type")
				break
			}

			for _, rawMsg := range messages.Messages {
				msg, ok := rawMsg.(*tg.Message)
				if !ok || msg.Media == nil {
					skipped++
					continue
				}

				file, err := utils.FileFromMedia(msg.Media)
				if err != nil {
					skipped++
					continue
				}

				caption := strings.TrimSpace(msg.Message)
				title := caption
				if title == "" {
					title = adminStripExt(file.FileName)
				}

				sortOrder, _ := db.HighestSortOrder(courseID)
				cached := &db.CachedFile{
					MessageID: msg.ID,
					ChannelID: course.ChannelID,
					CourseID:  courseID,
					Title:     title,
					Caption:   caption,
					FileName:  file.FileName,
					MimeType:  file.MimeType,
					FileSize:  file.FileSize,
					SortOrder: sortOrder + 1,
					CreatedAt: time.Now(),
				}
				if err := db.UpsertCachedFile(cached); err != nil {
					skipped++
					continue
				}
				total++
			}

			// Rate limit टाळण्यासाठी pause
			time.Sleep(200 * time.Millisecond)
		}

		golog.Printf("[AdminSync] ✅ Done — Course: %s | Range: %d→%d | Cached: %d | Skipped: %d",
			course.Title, startID, endID, total, skipped)
	}()

	c.JSON(http.StatusOK, gin.H{
		"status":  "started",
		"message": "Sync background madhe chalu zali! Thodyach velat files count update hoil.",
		"course":  course.Title,
	})
}

// adminStripExt — filename madhun extension kadhto
func adminStripExt(name string) string {
	for i := len(name) - 1; i >= 0; i-- {
		if name[i] == '.' {
			return name[:i]
		}
	}
	return name
}

// ═══════════════════════════════════════════════════════════════════════════════
// SESSIONS
// ═══════════════════════════════════════════════════════════════════════════════

type sessionRow struct {
	ID        string `json:"id"`
	Username  string `json:"username"`
	FullName  string `json:"full_name"`
	Mobile    string `json:"mobile"`
	Email     string `json:"email"`
	IP        string `json:"ip"`
	UserAgent string `json:"user_agent"`
	ExpiresAt string `json:"expires_at"`
	Token     string `json:"token"`      // full token — for kill
	TokenHint string `json:"token_hint"` // last 8 chars — display only
}

func adminListSessions(c *gin.Context) {
	sessions, err := db.ListActiveSessions()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	rows := make([]sessionRow, 0, len(sessions))
	for _, s := range sessions {
		u, _ := db.GetUserByID(s.UserID)
		username, fullName, mobile, email := s.UserID.Hex()[:8]+"...", "", "", ""
		if u != nil {
			username = u.Username
			fullName = u.FullName
			mobile = u.Mobile
			email = u.Email
		}
		hint := s.Token
		if len(hint) > 8 {
			hint = "..." + hint[len(hint)-8:]
		}
		rows = append(rows, sessionRow{
			ID:        s.ID.Hex(),
			Username:  username,
			FullName:  fullName,
			Mobile:    mobile,
			Email:     email,
			IP:        s.IP,
			UserAgent: s.UserAgent,
			ExpiresAt: s.ExpiresAt.Format("02 Jan 2006 15:04"),
			Token:     s.Token,
			TokenHint: hint,
		})
	}
	c.JSON(http.StatusOK, rows)
}

func adminKillSession(c *gin.Context) {
	var req struct {
		Token string `json:"token"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Token == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Token required"})
		return
	}

	// Token cha owner shodhun device-lock fingerprint pn clear karto —
	// nahitar session kill zali tari user navin device varun login karu
	// shakat nahi (fingerprint vegla store hoto, session var depend nasto).
	if sess, err := db.GetSessionByToken(req.Token); err == nil && sess != nil {
		_ = db.ClearUserDevice(sess.UserID)
	}

	if err := db.DeleteSession(req.Token); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// ═══════════════════════════════════════════════════════════════════════════════
// ACCESS CONTROL — user_id aani course_id dropdown madhuun directly येतात
// ═══════════════════════════════════════════════════════════════════════════════

func adminGrantAccess(c *gin.Context) {
	var req struct {
		UserID   string `json:"user_id"`
		CourseID string `json:"course_id"`
		Months   int    `json:"months"` // 0 = permanent
		// SendToTelegram — true asel tar grant nantar course lagech user chya Telegram var
		// pathavto (user ne ajun bot var msg kela nasel tar queue hoto).
		SendToTelegram bool `json:"send_to_telegram"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}
	if req.UserID == "" || req.CourseID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "User ani Course select kara"})
		return
	}

	userID, err := primitive.ObjectIDFromHex(req.UserID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}
	courseID, err := primitive.ObjectIDFromHex(req.CourseID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course ID"})
		return
	}

	user, err := db.GetUserByID(userID)
	if err != nil || user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}

	if err := db.GrantAccess(userID, courseID, 0, req.Months); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// User la email — course detail (title + expiry) tyachya email var
	go func() {
		defer recoverGo()
		if user.Email == "" {
			return
		}
		course, err := db.GetCourseByID(courseID)
		if err != nil || course == nil {
			return
		}
		expiryMsg := "♾️ Permanent (no expiry)"
		if req.Months > 0 {
			expDate := time.Now().AddDate(0, req.Months, 0)
			expiryMsg = fmt.Sprintf("⏳ %d month(s) → expires on %s", req.Months, expDate.Format("02 Jan 2006"))
		}
		appName := os.Getenv("BREVO_FROM_NAME")
		if appName == "" {
			appName = "ONLINE COURSE"
		}
		if err := email.SendAccessGrantedEmail(user.Email, user.FullName, course.Title, expiryMsg, appName); err != nil {
			golog.Printf("[admin] access-granted mail failed for %s: %v", user.Email, err)
		}
	}()

	resp := gin.H{"ok": true, "username": user.Username, "full_name": user.FullName}
	if req.SendToTelegram {
		if res, sErr := commands.SendCourseToUser(userID, courseID); sErr != nil {
			resp["send_error"] = sErr.Error()
		} else {
			resp["send_queued"] = res.Queued
			resp["send_lectures"] = res.Lectures
		}
	}
	c.JSON(http.StatusOK, resp)
}

func adminRevokeAccess(c *gin.Context) {
	var req struct {
		UserID   string `json:"user_id"`
		CourseID string `json:"course_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}
	if req.UserID == "" || req.CourseID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "User ani Course select kara"})
		return
	}

	userID, err := primitive.ObjectIDFromHex(req.UserID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}
	courseID, err := primitive.ObjectIDFromHex(req.CourseID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course ID"})
		return
	}

	user, err := db.GetUserByID(userID)
	if err != nil || user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}

	if err := db.RevokeAccess(userID, courseID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "username": user.Username, "full_name": user.FullName})
}

// ═══════════════════════════════════════════════════════════════════════════════
// URL MONITOR
// ═══════════════════════════════════════════════════════════════════════════════

// adminURLMonitorList — GET /api/admin/urlmonitor
// Returns live status of all monitored URLs
func adminURLMonitorList(c *gin.Context) {
	statuses := urlmonitor.ListAllStatus()
	if statuses == nil {
		statuses = []urlmonitor.URLStatus{}
	}
	c.JSON(http.StatusOK, statuses)
}

// adminURLMonitorAdd — POST /api/admin/urlmonitor
// Body: { "url": "https://...", "label": "My Site", "interval_seconds": 10, "hf_token": "hf_xxx" }
// hf_token optional aahe — fakt private/gated Hugging Face Space monitor
// karnyasathi lagto, normal URLs sathi rikama theva.
func adminURLMonitorAdd(c *gin.Context) {
	var req struct {
		URL             string `json:"url"`
		Label           string `json:"label"`
		IntervalSeconds int    `json:"interval_seconds"`
		HFToken         string `json:"hf_token"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}
	req.URL = strings.TrimSpace(req.URL)
	req.HFToken = strings.TrimSpace(req.HFToken)
	if req.URL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "URL required"})
		return
	}
	if !strings.HasPrefix(req.URL, "http://") && !strings.HasPrefix(req.URL, "https://") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "URL must start with http:// or https://"})
		return
	}
	if req.IntervalSeconds < 2 {
		req.IntervalSeconds = 2
	}

	doc, err := urlmonitor.AddURL(req.URL, req.Label, req.IntervalSeconds, req.HFToken)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "monitor": doc})
}

// adminURLMonitorRemove — DELETE /api/admin/urlmonitor/:id
func adminURLMonitorRemove(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}
	if err := urlmonitor.RemoveURL(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// adminURLMonitorHistory — GET /api/admin/urlmonitor/:id/history
func adminURLMonitorHistory(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}
	history, err := urlmonitor.GetHistory(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, history)
}

// adminURLMonitorCheck — POST /api/admin/urlmonitor/:id/check
// Triggers one immediate ping and returns the result
func adminURLMonitorCheck(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return
	}
	result, err := urlmonitor.ManualCheck(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, result)
}

// ═══════════════════════════════════════════════════════════════════════════════
// MESSAGING — Admin → User email
// POST /api/admin/send-message
// Body: { "user_id": "...", "subject": "...", "message": "..." }
// ═══════════════════════════════════════════════════════════════════════════════

func adminSendMessageToUser(c *gin.Context) {
	var req struct {
		UserID  string `json:"user_id"`
		Subject string `json:"subject"`
		Message string `json:"message"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}
	req.Subject = strings.TrimSpace(req.Subject)
	req.Message = strings.TrimSpace(req.Message)
	if req.UserID == "" || req.Subject == "" || req.Message == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "User, subject ani message sagale bharave"})
		return
	}

	userID, err := primitive.ObjectIDFromHex(req.UserID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}

	user, err := db.GetUserByID(userID)
	if err != nil || user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}

	// In-app message — user chya "Your Messages" tab madhe disel. He core
	// delivery aahe, email asो va nasो — nehmi save karto.
	if err := db.CreateUserMessage(userID, req.Subject, req.Message); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Message save karta ala nahi: " + err.Error()})
		return
	}

	// Email — best-effort, fakt user kade email asel tarच. Email fail zali
	// tarी in-app message already save zaला aahe, request fail karत nahi.
	emailSent := false
	emailErr := ""
	if user.Email != "" {
		appName := os.Getenv("BREVO_FROM_NAME")
		if appName == "" {
			appName = "ONLINE COURSE"
		}
		if err := email.SendAdminToUserMessage(user.Email, user.FullName, req.Subject, req.Message, appName); err != nil {
			emailErr = err.Error()
		} else {
			emailSent = true
		}
	}

	// Telegram — best-effort, fakt user cha TelegramID linked asel tarच.
	// Peer cache aagodarच WarmUserPeerCache ne warm kelela aste (startup +
	// periodic), tyamule user la punha bot la message karaychi garaj nahi.
	telegramSent := false
	telegramErr := ""
	if user.TelegramID != 0 {
		tgText := fmt.Sprintf("📩 %s\n\n%s", req.Subject, req.Message)
		if err := bot.SendTelegramDM(user.TelegramID, tgText); err != nil {
			telegramErr = err.Error()
			golog.Printf("[AdminMessage] Telegram DM to user %s (tg:%d) failed: %v", user.Username, user.TelegramID, err)
		} else {
			telegramSent = true
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":             true,
		"username":       user.Username,
		"email":          user.Email,
		"email_sent":     emailSent,
		"email_error":    emailErr,
		"telegram_sent":  telegramSent,
		"telegram_error": telegramErr,
	})
}

// ═══════════════════════════════════════════════════════════════════════════════
// BROADCAST — admin announcement + bulk email
// ═══════════════════════════════════════════════════════════════════════════════

// adminBroadcast creates an announcement in DB and sends emails in background goroutine.
// POST /api/admin/broadcast
// Body: { "title": "...", "subject": "...", "message": "...", "target": "all"|"course", "course_id": "..." }
func adminBroadcast(c *gin.Context) {
	var req struct {
		Title    string `json:"title"`
		Subject  string `json:"subject"`
		Message  string `json:"message"`
		Target   string `json:"target"`    // "all" or "course"
		CourseID string `json:"course_id"` // required when target="course"
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	req.Subject = strings.TrimSpace(req.Subject)
	req.Message = strings.TrimSpace(req.Message)

	if req.Title == "" || req.Subject == "" || req.Message == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Title, subject ani message sagale bharave"})
		return
	}
	if req.Target != "all" && req.Target != "course" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Target 'all' kinva 'course' pahije"})
		return
	}

	appName := os.Getenv("BREVO_FROM_NAME")
	if appName == "" {
		appName = "ONLINE COURSE"
	}

	// ── Global broadcast ──────────────────────────────────────────────────────
	if req.Target == "all" {
		// Save announcement (CourseID = nil → global popup)
		announcement, err := db.CreateAnnouncement(req.Title, req.Message, nil)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Announcement save zala nahi: " + err.Error()})
			return
		}

		// Fetch all users (quick — just IDs + emails needed)
		users, err := db.ListUsers()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Users load zale nahi: " + err.Error()})
			return
		}

		// Count email + telegram eligible users before launching goroutine
		emailCount := 0
		telegramCount := 0
		for _, u := range users {
			if u.Email != "" {
				emailCount++
			}
			if u.TelegramID != 0 {
				telegramCount++
			}
		}

		// Fire-and-forget: send each email + telegram DM independently — don't wait
		go func(users []db.User, subject, message, title, app string) {
			sent, failed, skipped := 0, 0, 0
			tgSent, tgFailed := 0, 0
			tgText := fmt.Sprintf("📢 %s\n\n%s", title, message)
			for _, u := range users {
				if u.Email == "" {
					skipped++
				} else if err := email.SendAdminToUserMessage(u.Email, u.FullName, subject, message, app); err != nil {
					golog.Printf("[Broadcast/All] Email to %s failed: %v", u.Email, err)
					failed++
				} else {
					sent++
				}

				if u.TelegramID != 0 {
					if err := bot.SendTelegramDM(u.TelegramID, tgText); err != nil {
						golog.Printf("[Broadcast/All] Telegram DM to %s (tg:%d) failed: %v", u.Username, u.TelegramID, err)
						tgFailed++
					} else {
						tgSent++
					}
				}
			}
			golog.Printf("[Broadcast/All] '%s' — email sent: %d, failed: %d, skipped(no email): %d | telegram sent: %d, failed: %d",
				title, sent, failed, skipped, tgSent, tgFailed)
		}(users, req.Subject, req.Message, req.Title, appName)

		c.JSON(http.StatusOK, gin.H{
			"ok":              true,
			"announcement_id": announcement.ID.Hex(),
			"target":          "all",
			"email_queued":    emailCount,
			"telegram_queued": telegramCount,
			"message":         "Broadcast suru zala — emails + telegram DMs background madhe jaat aahet",
		})
		return
	}

	// ── Course-specific broadcast ─────────────────────────────────────────────
	courseID, err := primitive.ObjectIDFromHex(req.CourseID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid course ID"})
		return
	}

	course, err := db.GetCourseByID(courseID)
	if err != nil || course == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Course not found"})
		return
	}

	// Save announcement (CourseID set → course-specific banner)
	announcement, err := db.CreateAnnouncement(req.Title, req.Message, &courseID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Announcement save zala nahi: " + err.Error()})
		return
	}

	// Fetch only users who have access to this course
	users, err := db.GetUsersForCourse(courseID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Course users load zale nahi: " + err.Error()})
		return
	}

	emailCount := 0
	telegramCount := 0
	for _, u := range users {
		if u.Email != "" {
			emailCount++
		}
		if u.TelegramID != 0 {
			telegramCount++
		}
	}

	// Fire-and-forget per user — email + telegram DM
	go func(users []db.User, subject, message, title, courseName, app string) {
		sent, failed, skipped := 0, 0, 0
		tgSent, tgFailed := 0, 0
		tgText := fmt.Sprintf("📢 %s\n\n%s", title, message)
		for _, u := range users {
			if u.Email == "" {
				skipped++
			} else if err := email.SendAdminToUserMessage(u.Email, u.FullName, subject, message, app); err != nil {
				golog.Printf("[Broadcast/Course:%s] Email to %s failed: %v", courseName, u.Email, err)
				failed++
			} else {
				sent++
			}

			if u.TelegramID != 0 {
				if err := bot.SendTelegramDM(u.TelegramID, tgText); err != nil {
					golog.Printf("[Broadcast/Course:%s] Telegram DM to %s (tg:%d) failed: %v", courseName, u.Username, u.TelegramID, err)
					tgFailed++
				} else {
					tgSent++
				}
			}
		}
		golog.Printf("[Broadcast/Course:%s] '%s' — email sent: %d, failed: %d, skipped: %d | telegram sent: %d, failed: %d",
			courseName, title, sent, failed, skipped, tgSent, tgFailed)
	}(users, req.Subject, req.Message, req.Title, course.Title, appName)

	c.JSON(http.StatusOK, gin.H{
		"ok":              true,
		"announcement_id": announcement.ID.Hex(),
		"target":          "course",
		"course":          course.Title,
		"email_queued":    emailCount,
		"telegram_queued": telegramCount,
		"message":         "Course broadcast suru zala — emails + telegram DMs background madhe jaat aahet",
	})
}

// adminListAnnouncements returns all announcements for admin panel management.
// GET /api/admin/announcements
func adminListAnnouncements(c *gin.Context) {
	list, err := db.ListAllAnnouncements()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, list)
}

// adminDeleteAnnouncement soft-deletes an announcement.
// DELETE /api/admin/announcements/:id
func adminDeleteAnnouncement(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid announcement ID"})
		return
	}
	if err := db.DeleteAnnouncement(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// ═══════════════════════════════════════════════════════════════════════════════
// LIVE STREAMS — Admin panel real-time stream tracking
// GET /api/admin/stream/live
// ═══════════════════════════════════════════════════════════════════════════════

type liveStreamView struct {
	UserID    string `json:"user_id"`
	UserEmail string `json:"user_email"`
	UserName  string `json:"user_name"`
	FileName  string `json:"file_name"`
	WorkerURL string `json:"worker_url"`
	IsLocal   bool   `json:"is_local"`
	StartedAt string `json:"started_at"`
	StreamKey string `json:"stream_key_hint"` // last 8 chars only — for debug
}

type replacedStreamView struct {
	UserEmail    string `json:"user_email"`
	UserName     string `json:"user_name"`
	OldWorkerURL string `json:"old_worker_url"`
	WasLocal     bool   `json:"was_local"`
	FileName     string `json:"file_name"`
	ReplacedAt   string `json:"replaced_at"`
}

// handleAdminLiveStreams — सध्या चालू असलेल्या सर्व streams ची list देतो.
// active: current live streams (प्रत्येक user एक)
// recently_replaced: 2 min आधी kill झालेले streams (new stream ने replace केले)
func handleAdminLiveStreams(c *gin.Context) {
	// Active streams
	active := liveStreamsList()
	activeOut := make([]liveStreamView, 0, len(active))
	for _, e := range active {
		hint := e.StreamKey
		if len(hint) > 8 {
			hint = "…" + hint[len(hint)-8:]
		}
		activeOut = append(activeOut, liveStreamView{
			UserID:    e.UserID,
			UserEmail: e.UserEmail,
			UserName:  e.UserName,
			FileName:  e.FileName,
			WorkerURL: e.WorkerURL,
			IsLocal:   e.WorkerURL == "",
			StartedAt: e.StartedAt.UTC().Format("2006-01-02 15:04:05 UTC"),
			StreamKey: hint,
		})
	}

	// Recently replaced (killed) streams — visible 2 min
	replaced := replacedStreamsList()
	replacedOut := make([]replacedStreamView, 0, len(replaced))
	for _, r := range replaced {
		replacedOut = append(replacedOut, replacedStreamView{
			UserEmail:    r.UserEmail,
			UserName:     r.UserName,
			OldWorkerURL: r.OldWorkerURL,
			WasLocal:     r.OldWorkerURL == "",
			FileName:     r.FileName,
			ReplacedAt:   r.ReplacedAt.UTC().Format("2006-01-02 15:04:05 UTC"),
		})
	}

	c.JSON(http.StatusOK, gin.H{
		"ok":                true,
		"active":            activeOut,
		"recently_replaced": replacedOut,
		"active_count":      len(activeOut),
	})
}

// ═══════════════════════════════════════════════════════════════════════════════
// ADMIN: CHANGE USER PASSWORD
// ═══════════════════════════════════════════════════════════════════════════════

// PUT /api/admin/users/:id/password
// Body: { "password": "newpass123" }
// - Password hash update करतो
// - User ला email notification जातो (email असल्यास)
// - User चा existing session kill होत नाही
func adminChangeUserPassword(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}

	var req struct {
		Password string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Password) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password required"})
		return
	}
	if len(req.Password) < 6 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Password must be at least 6 characters"})
		return
	}

	// User fetch — email notification साठी
	user, err := db.GetUserByID(id)
	if err != nil || user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}

	// Hash
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to hash password"})
		return
	}

	// DB update
	if err := db.UpdateUserPassword(id, hash); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "DB update failed: " + err.Error()})
		return
	}

	// [SECURITY] A password reset must also end every existing session —
	// otherwise someone already logged in on a compromised account stays in.
	_ = db.DeleteAllSessionsForUser(id)

	// Email notification — email असल्यासच, silently fail if email down
	if user.Email != "" {
		go func() {
			defer recoverGo()
			if err := email.SendPasswordChangedEmail(user.Email, user.FullName, req.Password); err != nil {
				golog.Printf("[admin] password change mail failed for %s: %v", user.Email, err)
			}
		}()
	}

	c.JSON(http.StatusOK, gin.H{"ok": true, "email_sent": user.Email != ""})
}

// ═══════════════════════════════════════════════════════════════════════════════
// ADMIN: TOGGLE SPECIAL USER
// ═══════════════════════════════════════════════════════════════════════════════

// PUT /api/admin/users/:id/special
// Body: { "special": true }
// ON kelyavar - tya user la not-buyed courses cha content list (titles)
// disel (fakt baghane, play/download nahi - te purvichyach HasAccess/purchase
// var depend aahe, ithun touch hot nahi).
func adminToggleSpecialUser(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}

	var req struct {
		Special bool `json:"special"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid body"})
		return
	}

	user, err := db.GetUserByID(id)
	if err != nil || user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}

	if err := db.SetUserSpecial(id, req.Special); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "DB update failed: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"ok": true, "is_special_user": req.Special})
}

// ═══════════════════════════════════════════════════════════════════════════════
// ADMIN: IMPERSONATE USER (Login As)
// ═══════════════════════════════════════════════════════════════════════════════

// POST /api/admin/users/:id/impersonate
// - त्या user साठी JWT issue करतो
// - Admin च्या browser मध्ये त्या user चा session cookie set होतो
// - User ला कळत नाही; त्याचा session alive राहतो
func adminImpersonateUser(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid user ID"})
		return
	}

	user, err := db.GetUserByID(id)
	if err != nil || user == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "User is disabled"})
		return
	}

	// Issue JWT + parallel session (user चा existing session untouched)
	if err := auth.IssueTokenForUser(c, user.ID, user.Username); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create session: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"ok": true, "redirect": "/courses"})
}

// ═══════════════════════════════════════════════════════════════════════════════
// SETTINGS
// ═══════════════════════════════════════════════════════════════════════════════

// GET /api/admin/settings/telegram-contact
func adminGetTelegramContact(c *gin.Context) {
	enabled := db.GetSettingBool(db.SettingTelegramContact, false)
	c.JSON(http.StatusOK, gin.H{"enabled": enabled})
}

// POST /api/admin/settings/telegram-contact  { "enabled": true/false }
func adminSetTelegramContact(c *gin.Context) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	if err := db.SetSettingBool(db.SettingTelegramContact, req.Enabled); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "enabled": req.Enabled})
}
