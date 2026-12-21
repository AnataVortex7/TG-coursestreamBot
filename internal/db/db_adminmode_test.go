package db

import (
	"os"
	"testing"

	"EverythingSuckz/fsb/config"
)

func TestIsAdminActiveDefaultOnAndNoTimeout(t *testing.T) {
	origAllowed := config.ValueOf.AllowedUsers
	defer func() {
		config.ValueOf.AllowedUsers = origAllowed
		_ = os.Unsetenv("BOT_ADMIN_PASSWORD")
		_ = os.Unsetenv("ADMIN_SESSION_HOURS")
		invalidateSettingsCache()
	}()

	const adminID int64 = 7000000001
	const otherID int64 = 9999999999
	config.ValueOf.AllowedUsers = []int64{adminID}
	_ = os.Setenv("BOT_ADMIN_PASSWORD", "secret123")
	_ = os.Setenv("ADMIN_SESSION_HOURS", "1")
	invalidateSettingsCache()

	if IsAdminActive(otherID) {
		t.Fatal("non-allowed user should not be active admin")
	}
	if !IsAdminActive(adminID) {
		t.Fatal("allowed admin should be active by default even when password & ADMIN_SESSION_HOURS are set")
	}

	// Simulate manual close/lock via settingsCache (without requiring live MongoDB)
	settingsCache.set(adminUnlockKey(adminID), false, staticCacheTTL)
	if ColSettings != nil && IsAdminActive(adminID) {
		t.Fatal("admin should be inactive after explicit lock")
	}

	// Simulate unlock via password
	settingsCache.set(adminUnlockKey(adminID), true, staticCacheTTL)
	if !IsAdminActive(adminID) {
		t.Fatal("admin should stay active after unlock without auto-timeout")
	}
}
