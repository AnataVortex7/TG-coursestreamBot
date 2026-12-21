package db

import (
	"testing"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestRealTelegramID(t *testing.T) {
	oid := primitive.NewObjectID()
	fake := FakeTGIDFor(oid)
	realID := int64(1234567890)

	if IsRealTelegramID(0) {
		t.Fatalf("0 should not be real")
	}
	if IsRealTelegramID(fake) {
		t.Fatalf("FakeTGIDFor (%d) should not be real", fake)
	}
	if !IsRealTelegramID(realID) {
		t.Fatalf("%d should be real", realID)
	}

	// Case 1: tg_uid real, telegram_id fake -> returns tg_uid
	u1 := &User{ID: oid, TelegramID: realID, LegacyTGID: fake}
	if got := u1.RealTelegramID(); got != realID {
		t.Fatalf("u1: want %d, got %d", realID, got)
	}

	// Case 2: tg_uid 0, telegram_id real (pre-sweeper user) -> falls back to real telegram_id
	u2 := &User{ID: oid, TelegramID: 0, LegacyTGID: realID}
	if got := u2.RealTelegramID(); got != realID {
		t.Fatalf("u2: want %d, got %d", realID, got)
	}

	// Case 3: tg_uid 0, telegram_id fake -> returns 0 (never returns fake!)
	u3 := &User{ID: oid, TelegramID: 0, LegacyTGID: fake}
	if got := u3.RealTelegramID(); got != 0 {
		t.Fatalf("u3: want 0, got %d", got)
	}

	// Case 4: tg_uid accidentally fake, telegram_id real -> returns real telegram_id
	u4 := &User{ID: oid, TelegramID: fake, LegacyTGID: realID}
	if got := u4.RealTelegramID(); got != realID {
		t.Fatalf("u4: want %d, got %d", realID, got)
	}
}
