// internal/db/db_adminmode.go
//
// Admin Mode — ALLOWED_USERS madhla admin default ON rahato ani password taklyavar
// pan permanently ON rahato; jo paryant admin swatah Close/Lock karat nahi
// (/close, /adminoff, "🔒 Close Admin") to paryant admin access kadhich band hot nahi.
//
// Don vegalya gosthi:
//   - config admin (ALLOWED_USERS): olakh. Notifications, data ownership, userbot session.
//   - active admin (IsAdminActive): admin commands / buttons vaparnyachi parvangi.
package db

import (
	"os"
	"strconv"
	"time"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/utils"
)

const webAdminSessionKey = "web_admin_session_hash"

// AdminChatPassword — BOT_ADMIN_PASSWORD, nasel tar ADMIN_PASS.
// Doni nasel tar "" => lock feature band (admin nehmi active, lock-out hot nahi).
func AdminChatPassword() string {
	if v := os.Getenv("BOT_ADMIN_PASSWORD"); v != "" {
		return v
	}
	return os.Getenv("ADMIN_PASS")
}

func adminUnlockKey(id int64) string {
	return "admin_unlocked_" + strconv.FormatInt(id, 10)
}

// IsAdminActive — default ON (true). DB madhe state save hote, mhanun restart nantar pan tikte.
// Auto-timeout / auto-lock nahi: jo paryant admin swatah close/lock karat nahi to paryant ON rahate.
func IsAdminActive(id int64) bool {
	if !utils.Contains(config.ValueOf.AllowedUsers, id) {
		return false
	}
	if AdminChatPassword() == "" {
		return true
	}
	if ColSettings == nil {
		return true
	}
	// Default true: pratham pasun ON, ani transient DB error aala tari chukun band hot nahi.
	// Fakt admin ne explicit Close/Lock (SetAdminUnlocked(id, false)) kelyavarch false hote.
	return GetSettingBool(adminUnlockKey(id), true)
}

// SetAdminUnlocked — unlock/lock state DB madhe save karto.
func SetAdminUnlocked(id int64, on bool) error {
	if on {
		if err := SetSettingInt64(adminUnlockKey(id)+"_at", time.Now().Unix()); err != nil {
			return err
		}
	}
	return SetSettingBool(adminUnlockKey(id), on)
}

// SetWebAdminSessionHash — Web Admin Panel cha active session hash DB madhe persist karto
// (server restart / redeploy nantar pan logout hou naye mhanun).
func SetWebAdminSessionHash(hash string) error {
	if ColSettings == nil {
		return nil
	}
	return SetSettingString(webAdminSessionKey, hash)
}

// GetWebAdminSessionHash — DB madhla saved Web Admin Panel session hash.
func GetWebAdminSessionHash() string {
	if ColSettings == nil {
		return ""
	}
	return GetSettingString(webAdminSessionKey, "")
}

// ClearWebAdminSession — explicit Logout var DB madhla session hash clear karto.
func ClearWebAdminSession() error {
	if ColSettings == nil {
		return nil
	}
	return SetSettingString(webAdminSessionKey, "")
}
