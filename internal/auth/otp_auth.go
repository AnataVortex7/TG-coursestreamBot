// internal/auth/otp_auth.go
// OTP-based Telegram login handlers + password fallback.
// OTP आता फक्त Telegram वरून पाठवला जातो — email OTP पूर्ण काढून टाकला आहे.
// These sit alongside the existing auth.go handlers in the same package.
package auth

import (
	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/internal/email"
	"crypto/rand"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const maxOTPAttempts = 3

var ist = time.FixedZone("IST", 5*60*60+30*60)

// SendTelegramOTP — bot ला telegram msg पाठवण्याचं actual काम करतो.
// इथून थेट "internal/bot" import केलं तर import cycle होतो
// (bot → commands → auth), म्हणून dependency injection वापरलं आहे —
// run.go मध्ये startup ला `auth.SendTelegramOTP = bot.SendOTPToTelegram` असं set होतं.
var SendTelegramOTP func(telegramID int64, otpPlain string) error

// GetBotUsername — live running bot cha @username (new BOT_TOKEN asla tari auto-detect).
var GetBotUsername func() string

func activeBotUsername() string {
	if GetBotUsername != nil {
		if u := strings.TrimPrefix(strings.TrimSpace(GetBotUsername()), "@"); u != "" {
			return u
		}
	}
	return strings.TrimPrefix(strings.TrimSpace(config.ValueOf.BotUsername), "@")
}

// ─── Send OTP ─────────────────────────────────────────────────────────────────

// SendOTPHandler — POST /login/otp/send
// Body (form): email=<mobile_or_email identifier>
//
// OTP आता फक्त Telegram वर पाठवला जातो, कधीच email वर नाही:
//   - Telegram आधीच linked (TelegramID != 0) असेल → OTP थेट त्या chat वर.
//   - Linked नसेल → एक deep-link token देतो, frontend "Telegram उघडा" बटण दाखवतो.
//     User bot मध्ये /start दाबताच auto-link होतो आणि लगेच OTP telegram वर जातो.
//
// Security notes:
//   - Identifier registered नसेल तरी generic success response (user enumeration टाळण्यासाठी).
//   - Rate-limited: 1 OTP / 60s (linked) किंवा 1 deep-link / 30s (not linked).
//   - OTP bcrypt hash म्हणूनच store होतो, कधीच plain text नाही.
func otpKeyForUser(user *db.User) string {
	if user == nil {
		return ""
	}
	return "uid:" + user.ID.Hex()
}

// CreateUserLoginOTP — bot (/weblogin) kiva web login sathi canonical key var 4-digit OTP tayar karto.
func CreateUserLoginOTP(user *db.User) (string, error) {
	otpPlain := generateOTP()
	otpHash, err := HashPassword(otpPlain)
	if err != nil {
		return "", err
	}
	if err := db.CreateOTP(otpKeyForUser(user), otpHash); err != nil {
		return "", err
	}
	return otpPlain, nil
}

func SendOTPHandler(c *gin.Context) {
	identifier := strings.ToLower(strings.TrimSpace(c.PostForm("email")))
	channel := strings.ToLower(strings.TrimSpace(c.PostForm("channel"))) // "" / "telegram" / "email"

	if identifier == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Mobile number or email is required."})
		return
	}

	// Verify user exists and is active (supports +91/10-digit mobile, email, username, or Telegram ID)
	user, err := db.GetUserByMobileOrEmail(identifier)
	if err != nil || user == nil {
		log.Printf("[OTP] User not found for identifier=%q err=%v", identifier, err)
		c.JSON(http.StatusOK, gin.H{"message": "If this account is registered, you will receive an OTP shortly."})
		return
	}
	if !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "Your account is disabled. Contact admin."})
		return
	}

	otpKey := otpKeyForUser(user)

	// ── Cumulative lockout check ──────────────────────────────────────────────
	if locked, until := db.CheckOTPLock(otpKey); locked {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": fmt.Sprintf(
				"Too many wrong OTP attempts. Try again after %s.",
				until.In(ist).Format("3:04 PM IST, 02 Jan"),
			),
		})
		return
	}

	sendViaEmail := func(fallbackNote bool) bool {
		if strings.TrimSpace(user.Email) == "" {
			return false
		}
		if !db.CanSendOTP(otpKey) {
			c.JSON(http.StatusTooManyRequests, gin.H{
				"error": "Please wait 60 seconds before requesting a new OTP.",
			})
			return true
		}
		otpPlain, err := CreateUserLoginOTP(user)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Server error. Try again."})
			return true
		}
		if err := email.SendOTP(user.Email, otpPlain); err != nil {
			log.Printf("[OTP] Email send FAILED for %s (%s): %v", identifier, user.Email, err)
			_ = db.DeleteOTP(otpKey)
			return false
		}
		msg := "OTP sent to your registered Email."
		if fallbackNote {
			msg = "Telegram OTP unavailable right now — OTP sent to your registered Email instead."
		}
		c.JSON(http.StatusOK, gin.H{
			"message": msg,
			"channel": "email",
		})
		return true
	}

	// ── Explicit Email OTP requested ──────────────────────────────────────────
	if channel == "email" {
		if strings.TrimSpace(user.Email) == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "No email address registered on this account. Use Telegram OTP, /weblogin in bot, or Password."})
			return
		}
		if sendViaEmail(false) {
			return
		}
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error": "Email OTP service unavailable right now. Please use /weblogin in Telegram bot or sign in with Password.",
		})
		return
	}

	// ── Case A: Telegram आधीच linked ──────────────────────────────────────────
	if user.TelegramID != 0 {
		if !db.CanSendOTP(otpKey) {
			c.JSON(http.StatusTooManyRequests, gin.H{
				"error": "Please wait 60 seconds before requesting a new OTP.",
			})
			return
		}

		otpPlain, err := CreateUserLoginOTP(user)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Server error. Try again."})
			return
		}

		if SendTelegramOTP == nil {
			_ = db.DeleteOTP(otpKey)
			if sendViaEmail(true) {
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Telegram bot not ready. Try Email OTP or Password login."})
			return
		}
		if err := SendTelegramOTP(user.TelegramID, otpPlain); err != nil {
			log.Printf("[OTP] Telegram send FAILED for %s (tg:%d): %v", identifier, user.TelegramID, err)
			_ = db.DeleteOTP(otpKey)
			// Navin BOT_TOKEN asel kiva user ne bot la ajun /start kela nasel → deep-link "Start Bot & Get OTP" button dya!
			if botUser := activeBotUsername(); botUser != "" {
				if tok, terr := db.CreateTGLoginToken(user.ID); terr == nil && tok != "" {
					deepLink := fmt.Sprintf("https://t.me/%s?start=totp_%s", botUser, tok)
					c.JSON(http.StatusOK, gin.H{
						"need_bot_start": true,
						"deep_link":      deepLink,
						"poll_token":     tok,
						"has_email":      strings.TrimSpace(user.Email) != "",
						"message":        "Bot la ajun Start kele nahi (kiva navin bot ahe). Khali 'Start Bot & Get OTP' button daba — Telegram madhe Start dabtacha background madhe instant auto-login hoil (aani optional OTP pan yeil)!",
					})
					return
				}
			}
			// Fallback to Email OTP if email + SMTP configured
			if sendViaEmail(true) {
				return
			}
			c.JSON(http.StatusServiceUnavailable, gin.H{
				"error": "Failed to send OTP on Telegram. Open the bot and send /weblogin for 1-click login, or sign in with Password.",
			})
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"message": "OTP sent to your Telegram account.",
			"channel": "telegram",
		})
		return
	}

	// ── Case B: Telegram अजून linked नाही → deep-link token (or Email OTP) ────
	if !db.CanCreateTGLoginToken(user.ID) {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": "Please wait a bit before requesting a new Telegram link.",
		})
		return
	}
	botUser := activeBotUsername()
	if botUser == "" {
		if sendViaEmail(true) {
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Server misconfigured (BOT_USERNAME not set). Contact admin."})
		return
	}

	token, err := db.CreateTGLoginToken(user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Server error. Try again."})
		return
	}

	deepLink := fmt.Sprintf("https://t.me/%s?start=totp_%s", botUser, token)

	c.JSON(http.StatusOK, gin.H{
		"need_telegram_link": true,
		"deep_link":          deepLink,
		"poll_token":         token,
		"has_email":          strings.TrimSpace(user.Email) != "",
		"message":            "Open Telegram and press Start. Complete the quick phone-number verification there, then come back here and request the OTP again.",
	})
}

// ─── Verify OTP ───────────────────────────────────────────────────────────────

// VerifyOTPHandler — POST /login/otp/verify
// Body (form): email=..., otp=1234
//
// On success: sets the session cookie and returns {"redirect": "/courses"}.
// On failure: returns {"error": "..."} with appropriate HTTP status.
func VerifyOTPHandler(c *gin.Context) {
	emailAddr := strings.ToLower(strings.TrimSpace(c.PostForm("email")))
	otpCode   := strings.TrimSpace(c.PostForm("otp"))

	if emailAddr == "" || otpCode == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Mobile/email and OTP are required."})
		return
	}
	if len(otpCode) != 4 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "OTP must be exactly 4 digits."})
		return
	}

	// Serialise attempts per identifier — parallel guesses must not all pass the
	// attempt-counter / lockout checks before the first failure is recorded.
	unlock := lockIdentifier(emailAddr)
	defer unlock()

	// ── Cumulative lockout check ──────────────────────────────────────────────
	// हे check per-OTP attempt limit (3) आधी येतो.
	// 4 cumulative wrong attempts → 3h lock, नवीन OTP request पण block.
	if locked, until := db.CheckOTPLock(emailAddr); locked {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": fmt.Sprintf(
				"Too many wrong OTP attempts. Try again after %s.",
				until.In(ist).Format("3:04 PM IST, 02 Jan"),
			),
		})
		return
	}

	// Resolve user first so +91/10-digit/email/TG-ID all check the same canonical OTP key
	matchedUser, _ := db.GetUserByMobileOrEmail(emailAddr)
	lockKey := emailAddr
	var rec *db.OTPRecord
	var err error
	if matchedUser != nil {
		lockKey = otpKeyForUser(matchedUser)
		if locked, until := db.CheckOTPLock(lockKey); locked {
			c.JSON(http.StatusTooManyRequests, gin.H{
				"error": fmt.Sprintf("Too many wrong OTP attempts. Try again after %s.", until.In(ist).Format("3:04 PM IST, 02 Jan")),
			})
			return
		}
		rec, err = db.GetValidOTP(lockKey)
	}
	if err == nil && rec == nil {
		rec, err = db.GetValidOTP(emailAddr)
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Server error. Try again."})
		return
	}
	if rec == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "OTP expired or not found. Request a new one."})
		return
	}

	// Per-OTP attempt limit (max 3 tries on this specific OTP)
	if rec.Attempts >= maxOTPAttempts {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": "Too many wrong attempts. Please request a new OTP.",
		})
		return
	}

	// Verify OTP (bcrypt compare)
	if !CheckPassword(otpCode, rec.OTPHash) {
		_ = db.IncrementOTPAttempts(rec.ID)

		// Cumulative failure count वाढवतो (cross-OTP tracking)
		nowLocked, lockMsg := db.RecordOTPLockFailure(lockKey)
		if nowLocked {
			c.JSON(http.StatusTooManyRequests, gin.H{"error": lockMsg})
			return
		}

		remaining := maxOTPAttempts - rec.Attempts - 1
		if remaining <= 0 {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": "Wrong OTP. No attempts left. Request a new OTP.",
			})
		} else {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": fmt.Sprintf("Wrong OTP. %d attempt(s) remaining.", remaining),
			})
		}
		return
	}

	// ✓ OTP correct — consume it and reset lockout
	_ = db.MarkOTPUsed(rec.ID)
	db.ResetOTPLock(lockKey)
	db.ResetOTPLock(emailAddr)

	// Fetch the user record to issue a session
	user, err := db.GetUserByMobileOrEmail(emailAddr)
	if err != nil || user == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Server error. Try again."})
		return
	}

	// ── Device fingerprint check ───────────────────────────────────────────────
	if CheckAndSetFingerprint(c, user, c.PostForm("fp_res"), c.PostForm("fp_tz"), true) {
		return // blocked — JSON redirect already sent
	}

	// Issue JWT
	tokenStr, expiresAt, err := issueToken(user.ID, user.Username)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Server error. Try again."})
		return
	}

	ip := clientIP(c)
	ua := c.GetHeader("User-Agent")
	if err := db.UpsertSession(user.ID, tokenStr, ip, ua, expiresAt); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Server error. Try again."})
		return
	}

	maxAge := int(sessionExpiry.Seconds())
	setCookie(c, tokenStr, maxAge)
	c.JSON(http.StatusOK, gin.H{"redirect": "/courses"})
}

// ─── Password fallback ────────────────────────────────────────────────────────

// DoPasswordLogin — POST /login/password
// Alternate login method — useful when Telegram OTP is not reachable
// (bot down, user hasn't opened Telegram, etc).
// Returns JSON so the frontend JS can handle the response uniformly.
func DoPasswordLogin(c *gin.Context) {
	identifier := strings.TrimSpace(c.PostForm("username"))
	password   := c.PostForm("password")

	if identifier == "" || password == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Email/mobile and password are required."})
		return
	}

	unlock := lockIdentifier(identifier)
	defer unlock()

	// ── Block check ─────────────────────────────────────────────────────────────
	if blocked, until := db.CheckLoginBlock(identifier); blocked {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"error": fmt.Sprintf(
				"Account locked until %s. Too many wrong attempts.",
				until.In(ist).Format("3:04 PM IST, 02 Jan"),
			),
		})
		return
	}

	user, err := db.GetUserByMobileOrEmail(identifier)
	if err != nil || user == nil {
		_ = CheckPassword(password, dummyHash) // equalise timing with the "user exists" path
		db.RecordFailedLogin(identifier)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid credentials. Please try again."})
		return
	}
	if user.PasswordHash == "" {
		_ = CheckPassword(password, dummyHash)
		c.JSON(http.StatusUnauthorized, gin.H{
			"error": "No password set for this account. Use OTP login.",
		})
		return
	}
	if !CheckPassword(password, user.PasswordHash) {
		_, msg := db.RecordFailedLogin(identifier)
		c.JSON(http.StatusUnauthorized, gin.H{"error": msg})
		return
	}
	// Status is revealed only AFTER the password is proven correct.
	if !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "Account disabled. Contact admin."})
		return
	}
	// ✓ Success — reset counter
	db.ResetLoginAttempts(identifier)

	// ── Device fingerprint check ───────────────────────────────────────────────
	if CheckAndSetFingerprint(c, user, c.PostForm("fp_res"), c.PostForm("fp_tz"), true) {
		return // blocked — JSON redirect already sent
	}

	tokenStr, expiresAt, err := issueToken(user.ID, user.Username)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Server error. Try again."})
		return
	}

	ip := clientIP(c)
	ua := c.GetHeader("User-Agent")
	if err := db.UpsertSession(user.ID, tokenStr, ip, ua, expiresAt); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Server error. Try again."})
		return
	}

	maxAge := int(sessionExpiry.Seconds())
	setCookie(c, tokenStr, maxAge)
	c.JSON(http.StatusOK, gin.H{"redirect": "/courses"})
}

// ─── Helpers ─────────────────────────────────────────────────────────────────

// generateOTP creates a cryptographically random 4-digit string (1000–9999).
func generateOTP() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(9000))
	return fmt.Sprintf("%d", 1000+n.Int64())
}

// MagicLoginHandler — GET /login/magic?token=magic_...
// Bot madhe /weblogin taklyavar milalelya 1-click link varun instant login (no OTP typing needed).
func MagicLoginHandler(c *gin.Context) {
	tok := strings.TrimSpace(c.Query("token"))
	rec, err := db.ConsumeMagicLoginToken(tok)
	if err != nil || rec == nil {
		c.HTML(http.StatusBadRequest, "login.html", gin.H{
			"tab":               "login",
			"error":             "Magic login link expired or already used. Send /weblogin in Telegram bot for a fresh link.",
			"registration_open": db.GetSettingBool(db.SettingRegistrationOpen, true),
		})
		return
	}
	user, err := db.GetUserByID(rec.UserID)
	if err != nil || user == nil || !user.IsActive {
		c.HTML(http.StatusForbidden, "login.html", gin.H{
			"tab":               "login",
			"error":             "Account not found or disabled. Contact admin.",
			"registration_open": db.GetSettingBool(db.SettingRegistrationOpen, true),
		})
		return
	}
	tokenStr, expiresAt, err := issueToken(user.ID, user.Username)
	if err != nil {
		c.Redirect(http.StatusFound, "/login")
		return
	}
	ip := clientIP(c)
	ua := c.GetHeader("User-Agent")
	if err := db.UpsertSession(user.ID, tokenStr, ip, ua, expiresAt); err != nil {
		c.Redirect(http.StatusFound, "/login")
		return
	}
	setCookie(c, tokenStr, int(sessionExpiry.Seconds()))
	c.Redirect(http.StatusFound, "/courses")
}

// PollTGLoginHandler — POST /login/tg/poll
// Background auto-login poller: user ne Telegram deep-link (/start totp_<token>) var Start
// dablyavar bot token la verified mark karto; ha endpoint tyala atomically consume karun
// without-OTP instant session cookie set karto (OTP optional fallback rahato).
func PollTGLoginHandler(c *gin.Context) {
	tok := strings.TrimSpace(c.PostForm("token"))
	if tok == "" {
		c.JSON(http.StatusBadRequest, gin.H{"status": "expired"})
		return
	}

	rec, status, err := db.PollTGLoginToken(tok)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "Server error."})
		return
	}
	if status != "logged_in" || rec == nil {
		c.JSON(http.StatusOK, gin.H{"status": status})
		return
	}

	user, err := db.GetUserByID(rec.UserID)
	if err != nil || user == nil || !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"status": "error", "error": "Account not found or disabled."})
		return
	}
	// Defense-in-depth: confirm the Telegram ID that tapped /start matches this user's linked TelegramID
	if user.TelegramID == 0 || rec.VerifiedBy != user.TelegramID {
		c.JSON(http.StatusForbidden, gin.H{"status": "error", "error": "Telegram account mismatch."})
		return
	}

	// Respect device fingerprint / lock rules
	if CheckAndSetFingerprint(c, user, c.PostForm("fp_res"), c.PostForm("fp_tz"), true) {
		return
	}

	tokenStr, expiresAt, err := issueToken(user.ID, user.Username)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "Server error."})
		return
	}

	ip := clientIP(c)
	ua := c.GetHeader("User-Agent")
	if err := db.UpsertSession(user.ID, tokenStr, ip, ua, expiresAt); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "error": "Server error."})
		return
	}

	// Clean up optional OTP once auto-login succeeds
	_ = db.DeleteOTP(otpKeyForUser(user))
	db.ResetOTPLock(otpKeyForUser(user))

	setCookie(c, tokenStr, int(sessionExpiry.Seconds()))
	c.JSON(http.StatusOK, gin.H{"status": "logged_in", "redirect": "/courses"})
}
