package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joho/godotenv"
	"github.com/kelseyhightower/envconfig"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

var ValueOf = &config{}

// ── Runtime admins (ADMIN_PASSWORD ne milalele) ──────────────────────────────
var (
	adminMu       sync.RWMutex
	dynamicAdmins = map[int64]time.Time{} // tgID -> expiry (zero = kadhich expire hot nahi)
)

func sessionExpiry() time.Time {
	if ValueOf.AdminSessionHours <= 0 {
		return time.Time{}
	}
	return time.Now().Add(time.Duration(ValueOf.AdminSessionHours) * time.Hour)
}

// Admins — aata KHARECH admin asnare users (thread-safe copy).
//   ADMIN_PASSWORD set nasel: ALLOWED_USERS (jasa pahile).
//   ADMIN_PASSWORD set asel : ALLOWED_USERS paiki fakt te jyani password pathavun admin mode ON kela
//                             ani session sampli nahi. Baki saglya velela te normal user astat.
func Admins() []int64 {
	adminMu.RLock()
	defer adminMu.RUnlock()
	if ValueOf.AdminPassword == "" {
		return append([]int64(nil), ValueOf.AllowedUsers...)
	}
	out := make([]int64, 0, len(dynamicAdmins))
	now := time.Now()
	for _, id := range ValueOf.AllowedUsers {
		if exp, ok := dynamicAdmins[id]; ok && (exp.IsZero() || now.Before(exp)) {
			out = append(out, id)
		}
	}
	return out
}

// RevokeAllPasswordAdmins — saglya password-admin sessions band (panel cha OFF button).
func RevokeAllPasswordAdmins() []int64 {
	adminMu.Lock()
	defer adminMu.Unlock()
	ids := make([]int64, 0, len(dynamicAdmins))
	for id := range dynamicAdmins {
		ids = append(ids, id)
	}
	dynamicAdmins = map[int64]time.Time{}
	return ids
}

// ActiveAdminIDs — aata active password-admins.
func ActiveAdminIDs() []int64 { return Admins() }

// InboxHook — admin panel Inbox madhe save karaycha hook (run.go set karto).
// kind: "message" (student cha msg) / "notification" (bot update).
var InboxHook func(kind, name, username string, tgID int64, text string)

func Inbox(kind, name, username string, tgID int64, text string) {
	if h := InboxHook; h != nil {
		h(kind, name, username, tgID, text)
	}
}

// CanUnlockAdmin — password ne admin hou shakto ka (fakt ALLOWED_USERS madhla Telegram ID).
func CanUnlockAdmin(id int64) bool {
	for _, a := range ValueOf.AllowedUsers {
		if a == id {
			return true
		}
	}
	return false
}

// GrantAdmin — password takla ki admin mode ON (expiry ASEL tar navin session suru).
func GrantAdmin(id int64) {
	adminMu.Lock()
	defer adminMu.Unlock()
	dynamicAdmins[id] = sessionExpiry()
}

// RevokeAdmin — admin mode BAND. true = to password-admin hota ani aata band zala.
func RevokeAdmin(id int64) bool {
	adminMu.Lock()
	defer adminMu.Unlock()
	exp, ok := dynamicAdmins[id]
	if !ok {
		return false
	}
	delete(dynamicAdmins, id)
	return exp.IsZero() || time.Now().Before(exp)
}

// IsPasswordAdmin — to aata password-admin mode madhe active ahe ka.
func IsPasswordAdmin(id int64) bool {
	adminMu.RLock()
	defer adminMu.RUnlock()
	exp, ok := dynamicAdmins[id]
	return ok && (exp.IsZero() || time.Now().Before(exp))
}

// SetDynamicAdmins — startup la DB madhun load kelele (id -> expiry).
func SetDynamicAdmins(m map[int64]time.Time) {
	adminMu.Lock()
	defer adminMu.Unlock()
	dynamicAdmins = map[int64]time.Time{}
	for id, exp := range m {
		dynamicAdmins[id] = exp
	}
}

// AdminSessionExpiry — startup load sathi: granted_at pasun expiry kadhto.
func AdminSessionExpiry(grantedAt time.Time) time.Time {
	if ValueOf.AdminSessionHours <= 0 {
		return time.Time{}
	}
	return grantedAt.Add(time.Duration(ValueOf.AdminSessionHours) * time.Hour)
}

// AdminPasswordHash — password cha sha256 (DB madhe grant sobat save hoto;
// password badalla ki juney grants match hot nahit => radd).
func AdminPasswordHash() string {
	if ValueOf.AdminPassword == "" {
		return ""
	}
	h := sha256.Sum256([]byte(ValueOf.AdminPassword))
	return hex.EncodeToString(h[:])
}

type allowedUsers []int64

func (au *allowedUsers) Decode(value string) error {
	if value == "" {
		return nil
	}
	ids := strings.Split(string(value), ",")
	for _, id := range ids {
		idInt, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			return err
		}
		*au = append(*au, idInt)
	}
	return nil
}

type config struct {
	ApiID          int32        `envconfig:"API_ID" required:"true"`
	ApiHash        string       `envconfig:"API_HASH" required:"true"`
	BotToken       string       `envconfig:"BOT_TOKEN" required:"true"`
	LogChannelID   int64        `envconfig:"LOG_CHANNEL" required:"true"`
	Dev            bool         `envconfig:"DEV" default:"false"`
	Port           int          `envconfig:"PORT" default:"8080"`
	Host           string       `envconfig:"HOST" default:""`
	HashLength     int          `envconfig:"HASH_LENGTH" default:"6"`
	UseSessionFile bool         `envconfig:"USE_SESSION_FILE" default:"true"`
	UserSession    string       `envconfig:"USER_SESSION"`
	UsePublicIP    bool         `envconfig:"USE_PUBLIC_IP" default:"false"`
	AllowedUsers   allowedUsers `envconfig:"ALLOWED_USERS"`
	MultiTokens    []string

	// AdminPassword — ADMIN_PASS (Web Admin Panel cha tochi password) — bot madhe (private chat) hach text pathavla ki to user silently
	// ADMIN banto (ALLOWED_USERS madhe nasla tari). Message delete hoto, kuthlahi reply nahi.
	// Khup lamb random password thev. Password badalla ki junye saglye password-admins apoaap radd.
	AdminPassword string `envconfig:"ADMIN_PASS" default:""`

	// AdminSessionHours — password-admin mode kiti tasanni apoaap band hoto (default 0 = manually off karepryant chalu).
	AdminSessionHours int `envconfig:"ADMIN_SESSION_HOURS" default:"0"`

	// Admin notification email — registration requests येथे येतात
	AdminEmail  string `envconfig:"ADMIN_EMAIL" default:""`
	BotUsername string `envconfig:"BOT_USERNAME" default:""`
	StreamConcurrency int `envconfig:"STREAM_CONCURRENCY" default:"6"`
	StreamBufferCount int `envconfig:"STREAM_BUFFER_COUNT" default:"30"`
	StreamTimeoutSec  int `envconfig:"STREAM_TIMEOUT_SEC" default:"20"`
	StreamMaxRetries  int `envconfig:"STREAM_MAX_RETRIES" default:"3"`

	// Security — same secret shared with all workers
	// Generate: openssl rand -hex 32
	StreamSecret string `envconfig:"STREAM_SECRET" required:"true"`

	// Worker URLs — comma-separated list of deployed worker base URLs
	// Example: WORKER_URLS=https://worker1.koyeb.app,https://worker2.koyeb.app
	// If empty, main server streams directly (no workers).
	WorkerURLs []string

	// Worker health check interval in seconds (default: 30)
	WorkerHealthIntervalSec int `envconfig:"WORKER_HEALTH_INTERVAL_SEC" default:"30"`

	// SkipDBWorkers — true असेल तर startup ला DB मधून workers load करणार नाही.
	// फक्त WORKER_URLS env var मधले workers वापरले जातात.
	// New machine साठी — old machine च्या workers शी conflict टाळायला.
	// Old machine madhe hya varची गरज नाही (default false → DB workers load होतात).
	SkipDBWorkers bool `envconfig:"SKIP_DB_WORKERS" default:"false"`

	// AutoDelivery — user ne bot /start kela ki kharedi kelele courses folder-wise aapoaap yetat.
	AutoDelivery bool `envconfig:"AUTO_DELIVERY" default:"true"`

	// BulkMinCachedPercent — "संपूर्ण Folder/Course Download" फक्त तेव्हाच चालतो जेव्हा
	// त्या user साठी किमान इतके % lectures आधीच LOG_CHANNEL मध्ये cache झालेले असतील.
	// Cache असलेलेच forward होतात; नसलेले skip (watermark/process होत नाहीत) — main server वर load नको.
	// 0 = गेट बंद (जुनं वर्तन, पण uncached सुद्धा process होतील). Single lecture वर परिणाम नाही.
	BulkMinCachedPercent int `envconfig:"BULK_MIN_CACHED_PERCENT" default:"0"`

	// SkipUserbot — true असेल तर या server वर userbot (DB चा TG session) start होणार नाही
	// आणि /userbotdl jobs auto-resume होणार नाहीत.
	// Old + New एकच DB वापरतात; एकच user session दोन ठिकाणी एकाच वेळी चालला तर
	// Telegram AUTH_KEY_DUPLICATED देऊन session मारतो. New machine वर true ठेवा.
	SkipUserbot bool `envconfig:"SKIP_USERBOT" default:"false"`
}

var botTokenRegex = regexp.MustCompile(`MULTI\_TOKEN\d+=(.*)`)
var workerURLRegex = regexp.MustCompile(`WORKER_URL\d+=(.*)`)

func (c *config) loadFromEnvFile(log *zap.Logger) {
	envPath := filepath.Clean("fsb.env")
	log.Sugar().Infof("Trying to load ENV vars from %s", envPath)
	err := godotenv.Load(envPath)
	if err != nil {
		if os.IsNotExist(err) {
			log.Sugar().Errorf("ENV file not found: %s", envPath)
			log.Sugar().Info("Please create fsb.env file")
			log.Sugar().Info("For more info, refer: https://github.com/EverythingSuckz/TG-FileStreamBot/tree/golang#setting-up-things")
			log.Sugar().Info("Please ignore this message if you are hosting it in a service like Heroku or other alternatives.")
		} else {
			log.Fatal("Unknown error while parsing env file.", zap.Error(err))
		}
	}
}

func SetFlagsFromConfig(cmd *cobra.Command) {
	cmd.Flags().Int32("api-id", ValueOf.ApiID, "Telegram API ID")
	cmd.Flags().String("api-hash", ValueOf.ApiHash, "Telegram API Hash")
	cmd.Flags().String("bot-token", ValueOf.BotToken, "Telegram Bot Token")
	cmd.Flags().Int64("log-channel", ValueOf.LogChannelID, "Telegram Log Channel ID")
	cmd.Flags().Bool("dev", ValueOf.Dev, "Enable development mode")
	cmd.Flags().IntP("port", "p", ValueOf.Port, "Server port")
	cmd.Flags().String("host", ValueOf.Host, "Server host that will be included in links")
	cmd.Flags().Int("hash-length", ValueOf.HashLength, "Hash length in links")
	cmd.Flags().Bool("use-session-file", ValueOf.UseSessionFile, "Use session files")
	cmd.Flags().String("user-session", ValueOf.UserSession, "Pyrogram user session")
	cmd.Flags().Bool("use-public-ip", ValueOf.UsePublicIP, "Use public IP instead of local IP")
	cmd.Flags().String("multi-token-txt-file", "", "Multi token txt file (Not implemented)")
	cmd.Flags().Int("stream-concurrency", ValueOf.StreamConcurrency, "Number of parallel block fetches")
	cmd.Flags().Int("stream-buffer-count", ValueOf.StreamBufferCount, "Number of blocks to prefetch")
	cmd.Flags().Int("stream-timeout-sec", ValueOf.StreamTimeoutSec, "Maximum time to wait for a single block (in seconds)")
	cmd.Flags().Int("stream-max-retries", ValueOf.StreamMaxRetries, "Number of retry attempts for failed fetches")
}

func (c *config) loadConfigFromArgs(log *zap.Logger, cmd *cobra.Command) {
	apiID, _ := cmd.Flags().GetInt32("api-id")
	if apiID != 0 {
		os.Setenv("API_ID", strconv.Itoa(int(apiID)))
	}
	apiHash, _ := cmd.Flags().GetString("api-hash")
	if apiHash != "" {
		os.Setenv("API_HASH", apiHash)
	}
	botToken, _ := cmd.Flags().GetString("bot-token")
	if botToken != "" {
		os.Setenv("BOT_TOKEN", botToken)
	}
	// "log-channel" is registered as Int64 — GetString always failed here, so the
	// --log-channel flag was silently ignored.
	logChannelID, _ := cmd.Flags().GetInt64("log-channel")
	if logChannelID != 0 {
		os.Setenv("LOG_CHANNEL", strconv.FormatInt(logChannelID, 10))
	}
	dev, _ := cmd.Flags().GetBool("dev")
	if dev {
		os.Setenv("DEV", strconv.FormatBool(dev))
	}
	port, _ := cmd.Flags().GetInt("port")
	if port != 0 {
		os.Setenv("PORT", strconv.Itoa(port))
	}
	host, _ := cmd.Flags().GetString("host")
	if host != "" {
		os.Setenv("HOST", host)
	}
	hashLength, _ := cmd.Flags().GetInt("hash-length")
	if hashLength != 0 {
		os.Setenv("HASH_LENGTH", strconv.Itoa(hashLength))
	}
	useSessionFile, _ := cmd.Flags().GetBool("use-session-file")
	if useSessionFile {
		os.Setenv("USE_SESSION_FILE", strconv.FormatBool(useSessionFile))
	}
	userSession, _ := cmd.Flags().GetString("user-session")
	if userSession != "" {
		os.Setenv("USER_SESSION", userSession)
	}
	usePublicIP, _ := cmd.Flags().GetBool("use-public-ip")
	if usePublicIP {
		os.Setenv("USE_PUBLIC_IP", strconv.FormatBool(usePublicIP))
	}
	streamConcurrency, _ := cmd.Flags().GetInt("stream-concurrency")
	if streamConcurrency != 0 {
		os.Setenv("STREAM_CONCURRENCY", strconv.Itoa(streamConcurrency))
	}
	streamBufferCount, _ := cmd.Flags().GetInt("stream-buffer-count")
	if streamBufferCount != 0 {
		os.Setenv("STREAM_BUFFER_COUNT", strconv.Itoa(streamBufferCount))
	}
	streamTimeoutSec, _ := cmd.Flags().GetInt("stream-timeout-sec")
	if streamTimeoutSec != 0 {
		os.Setenv("STREAM_TIMEOUT_SEC", strconv.Itoa(streamTimeoutSec))
	}
	streamMaxRetries, _ := cmd.Flags().GetInt("stream-max-retries")
	if streamMaxRetries != 0 {
		os.Setenv("STREAM_MAX_RETRIES", strconv.Itoa(streamMaxRetries))
	}
}

func (c *config) setupEnvVars(log *zap.Logger, cmd *cobra.Command) {
	c.loadFromEnvFile(log)
	c.loadConfigFromArgs(log, cmd)
	err := envconfig.Process("", c)
	if err != nil {
		log.Fatal("Error while parsing env variables", zap.Error(err))
	}
	var ipBlocked bool
	ip, err := getIP(c.UsePublicIP)
	if err != nil {
		log.Error("Error while getting IP", zap.Error(err))
		ipBlocked = true
	}
	if c.Host == "" {
		c.Host = "http://" + ip + ":" + strconv.Itoa(c.Port)
		if c.UsePublicIP {
			if ipBlocked {
				log.Sugar().Warn("Can't get public IP, using local IP")
			} else {
				log.Sugar().Warn("You are using a public IP, please be aware of the security risks while exposing your IP to the internet.")
				log.Sugar().Warn("Use 'HOST' variable to set a domain name")
			}
		}
		log.Sugar().Info("HOST not set, automatically set to " + c.Host)
	}
	val := reflect.ValueOf(c).Elem()
	for _, env := range os.Environ() {
		if strings.HasPrefix(env, "MULTI_TOKEN") {
			// FindStringSubmatch returns nil for e.g. "MULTI_TOKENS=x" → indexing it panicked.
			if m := botTokenRegex.FindStringSubmatch(env); len(m) == 2 && m[1] != "" {
				c.MultiTokens = append(c.MultiTokens, m[1])
			}
		}
		// WORKER_URL1=https://... , WORKER_URL2=https://... collect करा
		if strings.HasPrefix(env, "WORKER_URL") {
			matches := workerURLRegex.FindStringSubmatch(env)
			if len(matches) == 2 && matches[1] != "" {
				c.WorkerURLs = append(c.WorkerURLs, strings.TrimRight(matches[1], "/"))
			}
		}
	}
	// WORKER_URLS=url1,url2 (comma-separated) support
	if raw := os.Getenv("WORKER_URLS"); raw != "" {
		for _, u := range strings.Split(raw, ",") {
			u = strings.TrimSpace(strings.TrimRight(u, "/"))
			if u != "" {
				c.WorkerURLs = append(c.WorkerURLs, u)
			}
		}
	}
	val.FieldByName("MultiTokens").Set(reflect.ValueOf(c.MultiTokens))
}

func Load(log *zap.Logger, cmd *cobra.Command) {
	log = log.Named("Config")
	defer log.Info("Loaded config")
	ValueOf.setupEnvVars(log, cmd)
	ValueOf.LogChannelID = int64(stripInt(log, int(ValueOf.LogChannelID)))
	if ValueOf.HashLength == 0 {
		log.Sugar().Info("HASH_LENGTH can't be 0, defaulting to 6")
		ValueOf.HashLength = 6
	}
	if ValueOf.HashLength > 32 {
		log.Sugar().Info("HASH_LENGTH can't be more than 32, changing to 32")
		ValueOf.HashLength = 32
	}
	if ValueOf.HashLength < 5 {
		log.Sugar().Info("HASH_LENGTH can't be less than 5, defaulting to 6")
		ValueOf.HashLength = 6
	}
	if ValueOf.StreamConcurrency <= 0 {
		ValueOf.StreamConcurrency = 6
	}
	if ValueOf.StreamBufferCount <= 0 {
		ValueOf.StreamBufferCount = 30
	}
	if ValueOf.StreamTimeoutSec <= 0 {
		ValueOf.StreamTimeoutSec = 20
	}
	if ValueOf.StreamMaxRetries <= 0 {
		ValueOf.StreamMaxRetries = 3
	}
	if ValueOf.WorkerHealthIntervalSec <= 0 {
		ValueOf.WorkerHealthIntervalSec = 30
	}
	if len(ValueOf.WorkerURLs) > 0 {
		log.Sugar().Infof("Worker URLs loaded: %v", ValueOf.WorkerURLs)
	} else {
		log.Sugar().Info("No WORKER_URLS configured — main server will stream directly")
	}
}

func getIP(public bool) (string, error) {
	var ip string
	var err error
	if public {
		ip, err = GetPublicIP()
	} else {
		ip, err = getInternalIP()
	}
	if ip == "" {
		ip = "localhost"
	}
	if err != nil {
		return "localhost", err
	}
	return ip, nil
}

func getInternalIP() (string, error) {
	conn, err := net.Dial("udp", "8.8.8.8:80")
	if err != nil {
		return "", errors.New("no internet connection")
	}
	defer conn.Close()
	localAddr := conn.LocalAddr().(*net.UDPAddr)
	return localAddr.IP.String(), nil
}

func GetPublicIP() (string, error) {
	resp, err := http.Get("https://api.ipify.org?format=text")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	ip, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if !checkIfIpAccessible(string(ip)) {
		return string(ip), errors.New("PORT is blocked by firewall")
	}
	return string(ip), nil
}

func checkIfIpAccessible(ip string) bool {
	conn, err := net.Dial("tcp", ip+":80")
	if err != nil {
		return false
	}
	defer conn.Close()
	return true
}

func stripInt(log *zap.Logger, a int) int {
	strA := strconv.Itoa(abs(a))
	// Only strip the leading "100" of a -100xxxxxxxxxx channel id (was: first "100" anywhere).
	lastDigits := strings.TrimPrefix(strA, "100")
	result, err := strconv.Atoi(lastDigits)
	if err != nil {
		log.Sugar().Fatalln(err)
		return 0
	}
	return result
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
