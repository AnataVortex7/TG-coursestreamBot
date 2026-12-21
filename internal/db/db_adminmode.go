// internal/db/db_adminmode.go
//
// Hidden Admin Mode — ALLOWED_USERS madhla admin chat madhe password takel
// tevhach admin features chalu hotat. Locked astana to normal user.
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

// AdminChatPassword — BOT_ADMIN_PASSWORD, nasel tar ADMIN_PASS.
// Doni nasel tar "" => hidden mode band (admin nehmi active, lock-out hot nahi).
func AdminChatPassword() string {
	if v := os.Getenv("BOT_ADMIN_PASSWORD"); v != "" {
		return v
	}
	return os.Getenv("ADMIN_PASS")
}

func adminUnlockKey(id int64) string {
	return "admin_unlocked_" + strconv.FormatInt(id, 10)
}

// IsAdminActive — default locked. DB madhe state, mhanun restart nantar pan tikte.
func IsAdminActive(id int64) bool {
	if !utils.Contains(config.ValueOf.AllowedUsers, id) {
		return false
	}
	if AdminChatPassword() == "" {
		return true
	}
	if !GetSettingBool(adminUnlockKey(id), false) {
		return false
	}
	// ADMIN_SESSION_HOURS > 0 asel tar tevdhya velane apoaap lock. 0 = manual.
	if h, _ := strconv.Atoi(os.Getenv("ADMIN_SESSION_HOURS")); h > 0 {
		at := GetSettingInt64(adminUnlockKey(id)+"_at", 0)
		return time.Since(time.Unix(at, 0)) < time.Duration(h)*time.Hour
	}
	return true
}

// SetAdminUnlocked — unlock/lock state save karto.
func SetAdminUnlocked(id int64, on bool) error {
	if on {
		if err := SetSettingInt64(adminUnlockKey(id)+"_at", time.Now().Unix()); err != nil {
			return err
		}
	}
	return SetSettingBool(adminUnlockKey(id), on)
}
