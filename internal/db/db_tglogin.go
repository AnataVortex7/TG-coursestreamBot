// internal/db/db_tglogin.go
//
// Telegram OTP-login deep-link tokens.
//
// जेव्हा website वरचा user login करतो पण त्याचा Telegram account अजून
// link केलेला नसतो किंवा नवीन BOT_TOKEN वर /start केलेले नसते, तेव्हा एक
// short-lived token generate होतो आणि user ला
// "https://t.me/<bot>?start=totp_<token>" असा deep-link दिला जातो.
// User ने bot मध्ये तो उघडून /start दाबला की (internal/commands/start.go
// मधला processTelegramLoginToken):
//   1. token verified mark होतो → website चा background poller लगेच
//      without-OTP instant auto-login करतो.
//   2. सोबतच optional backup म्हणून 4-digit OTP + 1-click Magic Link
//      त्याच Telegram chat वर पाठवली जाते.
//
// MongoDB TTL index (expires_at) 10 मिनिटांनी record आपोआप delete करतो.
package db

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// ─── Model ────────────────────────────────────────────────────────────────────

type TGLoginToken struct {
	ID         primitive.ObjectID `bson:"_id,omitempty"`
	Token      string             `bson:"token"`
	UserID     primitive.ObjectID `bson:"user_id"`
	Used       bool               `bson:"used"`
	Verified   bool               `bson:"verified"`
	VerifiedBy int64              `bson:"verified_by,omitempty"`
	VerifiedAt *time.Time         `bson:"verified_at,omitempty"`
	Consumed   bool               `bson:"consumed"`
	CreatedAt  time.Time          `bson:"created_at"`
	ExpiresAt  time.Time          `bson:"expires_at"` // TTL — MongoDB auto-deletes
}

// ─── Token generation ──────────────────────────────────────────────────────────

// generateLoginToken — 24 hex characters (96-bit crypto/rand, fits Telegram 64-char /start payload).
func generateLoginToken() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ─── Queries ─────────────────────────────────────────────────────────────────

// CreateTGLoginToken — दिलेल्या website user साठी नवीन login-token बनवतो.
// जुना (न वापरलेला) token असेल तर तोही साफ करतो — एका वेळी एकच active token.
func CreateTGLoginToken(userID primitive.ObjectID) (string, error) {
	ctx, cancel := Ctx()
	defer cancel()

	// Delete only old unused non-magic totp tokens (NEVER delete active magic_ login links!)
	_, _ = ColTGLoginTokens.DeleteMany(ctx, bson.M{
		"user_id": userID,
		"used":    false,
		"token":   bson.M{"$not": primitive.Regex{Pattern: "^magic_"}},
	})

	token, err := generateLoginToken()
	if err != nil {
		return "", err
	}

	now := time.Now()
	rec := TGLoginToken{
		ID:        primitive.NewObjectID(),
		Token:     token,
		UserID:    userID,
		Used:      false,
		Verified:  false,
		Consumed:  false,
		CreatedAt: now,
		ExpiresAt: now.Add(10 * time.Minute),
	}
	if _, err := ColTGLoginTokens.InsertOne(ctx, rec); err != nil {
		return "", err
	}
	return token, nil
}

// GetTGLoginToken — valid (not used, not expired) token record परत देतो.
// Not found असेल तर (nil, nil).
func GetTGLoginToken(token string) (*TGLoginToken, error) {
	ctx, cancel := Ctx()
	defer cancel()

	var rec TGLoginToken
	err := ColTGLoginTokens.FindOne(ctx, bson.M{
		"token":      token,
		"used":       false,
		"expires_at": bson.M{"$gt": time.Now()},
	}).Decode(&rec)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return &rec, nil
}

// MarkTGLoginTokenUsed — token consume झाल्यावर call करा.
func MarkTGLoginTokenUsed(id primitive.ObjectID) error {
	ctx, cancel := Ctx()
	defer cancel()
	_, err := ColTGLoginTokens.UpdateOne(ctx,
		bson.M{"_id": id},
		bson.M{"$set": bson.M{"used": true}},
	)
	return err
}

// MarkTGLoginTokenVerified — matching Telegram user ने /start totp_<token> दाबल्यावर
// token ला verified mark करतो, जेणेकरून website चा background poller लगेच auto-login करू शकेल.
func MarkTGLoginTokenVerified(id primitive.ObjectID, tgID int64) error {
	ctx, cancel := Ctx()
	defer cancel()
	now := time.Now()
	_, err := ColTGLoginTokens.UpdateOne(ctx,
		bson.M{"_id": id},
		bson.M{"$set": bson.M{
			"used":        true,
			"verified":    true,
			"verified_by": tgID,
			"verified_at": now,
		}},
	)
	return err
}

// PollTGLoginToken — website background poll साठी token ची स्थिती तपासतो.
// Returns status:
//   - "logged_in": token verified होता — atomically consumed=true करून record परत देतो.
//   - "pending":   token valid आहे पण अजून Telegram मध्ये /start दाबलं नाही.
//   - "expired":   token सापडला नाही, expire झाला, किंवा आधीच consume झाला.
func PollTGLoginToken(token string) (*TGLoginToken, string, error) {
	if len(token) < 10 {
		return nil, "expired", nil
	}
	ctx, cancel := Ctx()
	defer cancel()
	now := time.Now()

	// 1. Atomically claim if already verified & not yet consumed
	var rec TGLoginToken
	err := ColTGLoginTokens.FindOneAndUpdate(ctx,
		bson.M{
			"token":      token,
			"verified":   true,
			"consumed":   bson.M{"$ne": true},
			"expires_at": bson.M{"$gt": now},
		},
		bson.M{"$set": bson.M{"consumed": true}},
	).Decode(&rec)
	if err == nil {
		return &rec, "logged_in", nil
	}
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, "", err
	}

	// 2. Still pending?
	err = ColTGLoginTokens.FindOne(ctx, bson.M{
		"token":      token,
		"consumed":   bson.M{"$ne": true},
		"expires_at": bson.M{"$gt": now},
	}).Decode(&rec)
	if err == nil {
		return nil, "pending", nil
	}
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, "expired", nil
	}
	return nil, "", err
}

// CanCreateTGLoginToken — 30 सेकंदात एकाच user साठी वारंवार नवीन deep-link
// बनवण्यापासून rate-limit करतो (spam टाळण्यासाठी).
func CanCreateTGLoginToken(userID primitive.ObjectID) bool {
	ctx, cancel := Ctx()
	defer cancel()

	var rec TGLoginToken
	err := ColTGLoginTokens.FindOne(ctx,
		bson.M{"user_id": userID},
		options.FindOne().SetSort(bson.M{"created_at": -1}),
	).Decode(&rec)
	if err != nil {
		return true // आधी काही नाही — allow
	}
	return time.Since(rec.CreatedAt) > 30*time.Second
}

// CreateMagicLoginToken — 1-click website login link sathi 48-hex-char single-use token (5 min valid).
func CreateMagicLoginToken(userID primitive.ObjectID) (string, error) {
	ctx, cancel := Ctx()
	defer cancel()

	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := "magic_" + hex.EncodeToString(b)
	now := time.Now()
	rec := TGLoginToken{
		ID:        primitive.NewObjectID(),
		Token:     token,
		UserID:    userID,
		Used:      false,
		CreatedAt: now,
		ExpiresAt: now.Add(5 * time.Minute),
	}
	if _, err := ColTGLoginTokens.InsertOne(ctx, rec); err != nil {
		return "", err
	}
	return token, nil
}

// GetOrCreateTGLoginToken — reuses an active unconsumed non-magic deep-link token (with >= 2 min left)
// or creates a fresh one. Safe to call on login-page input debounce without churning tokens.
func GetOrCreateTGLoginToken(userID primitive.ObjectID) (string, error) {
	ctx, cancel := Ctx()
	defer cancel()

	var existing TGLoginToken
	err := ColTGLoginTokens.FindOne(ctx, bson.M{
		"user_id":    userID,
		"used":       false,
		"consumed":   bson.M{"$ne": true},
		"token":      bson.M{"$not": primitive.Regex{Pattern: "^magic_"}},
		"expires_at": bson.M{"$gt": time.Now().Add(2 * time.Minute)},
	}, options.FindOne().SetSort(bson.M{"created_at": -1})).Decode(&existing)
	if err == nil && existing.Token != "" {
		return existing.Token, nil
	}
	return CreateTGLoginToken(userID)
}

// PeekMagicLoginToken — read-only check for GET /login/magic (so Telegram link-preview bots never consume it).
func PeekMagicLoginToken(token string) (*TGLoginToken, error) {
	if token == "" || len(token) < 20 {
		return nil, nil
	}
	ctx, cancel := Ctx()
	defer cancel()

	var rec TGLoginToken
	err := ColTGLoginTokens.FindOne(ctx, bson.M{
		"token":      token,
		"used":       false,
		"expires_at": bson.M{"$gt": time.Now()},
	}).Decode(&rec)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return &rec, nil
}

// ConsumeMagicLoginToken — atomically marks a single-use magic login token as used and returns it.
func ConsumeMagicLoginToken(token string) (*TGLoginToken, error) {
	if token == "" || len(token) < 20 {
		return nil, nil
	}
	ctx, cancel := Ctx()
	defer cancel()

	var rec TGLoginToken
	err := ColTGLoginTokens.FindOneAndUpdate(ctx,
		bson.M{
			"token":      token,
			"used":       false,
			"expires_at": bson.M{"$gt": time.Now()},
		},
		bson.M{"$set": bson.M{"used": true}},
	).Decode(&rec)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return &rec, nil
}
