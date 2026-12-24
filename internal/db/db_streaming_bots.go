package db

import (
	"errors"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const (
	TokenStatusValid   = "valid"
	TokenStatusInvalid = "invalid"
)

// StreamingBot — permanently saved Telegram worker bot token added from the
// Admin Panel (or synced from config) for streaming / downloading.
// Stored in MongoDB (`streaming_bots`) so it survives restarts & redeploys.
type StreamingBot struct {
	ID            primitive.ObjectID `bson:"_id,omitempty"             json:"id"`
	BotID         int64              `bson:"bot_id"                    json:"bot_id"`
	Username      string             `bson:"username"                  json:"username"`
	FirstName     string             `bson:"first_name"                json:"first_name"`
	Token         string             `bson:"token"                     json:"-"` // never expose raw token in JSON
	AddedBy       string             `bson:"added_by"                  json:"added_by"`     // "admin" | "env"
	Enabled       bool               `bson:"enabled"                   json:"enabled"`
	TokenStatus   string             `bson:"token_status,omitempty"    json:"token_status"` // "valid" | "invalid" | ""
	LastError     string             `bson:"last_error,omitempty"      json:"last_error,omitempty"`
	LastCheckedAt *time.Time         `bson:"last_checked_at,omitempty" json:"last_checked_at,omitempty"`
	AddedAt       time.Time          `bson:"added_at"                  json:"added_at"`
	UpdatedAt     time.Time          `bson:"updated_at"                json:"updated_at"`
}

// MaskBotToken returns a safe preview of a Telegram bot token (e.g. "123456789:AAH...x9Yz")
// so the admin can identify a token without exposing the full secret in UI/logs.
func MaskBotToken(token string) string {
	t := strings.TrimSpace(token)
	if t == "" {
		return ""
	}
	parts := strings.SplitN(t, ":", 2)
	if len(parts) != 2 {
		if len(t) <= 8 {
			return "****"
		}
		return t[:4] + "..." + t[len(t)-4:]
	}
	idPart, secret := parts[0], parts[1]
	if len(secret) <= 7 {
		return idPart + ":****"
	}
	return idPart + ":" + secret[:3] + "..." + secret[len(secret)-4:]
}

// UpsertStreamingBot inserts or updates a permanently saved streaming bot by bot_id.
func UpsertStreamingBot(b *StreamingBot) error {
	if ColStreamingBots == nil {
		return errors.New("database not connected")
	}
	if b == nil || b.BotID <= 0 || strings.TrimSpace(b.Token) == "" {
		return errors.New("invalid streaming bot record")
	}
	now := time.Now().UTC()
	if b.AddedAt.IsZero() {
		b.AddedAt = now
	}
	b.UpdatedAt = now
	if b.AddedBy == "" {
		b.AddedBy = "admin"
	}
	if b.TokenStatus == "" {
		b.TokenStatus = TokenStatusValid
	}
	b.LastCheckedAt = &now

	ctx, cancel := Ctx()
	defer cancel()

	filter := bson.M{"bot_id": b.BotID}
	update := bson.M{
		"$set": bson.M{
			"username":        strings.TrimPrefix(strings.TrimSpace(b.Username), "@"),
			"first_name":      strings.TrimSpace(b.FirstName),
			"token":           strings.TrimSpace(b.Token),
			"added_by":        b.AddedBy,
			"enabled":         b.Enabled,
			"token_status":    b.TokenStatus,
			"last_error":      strings.TrimSpace(b.LastError),
			"last_checked_at": now,
			"updated_at":      b.UpdatedAt,
		},
		"$setOnInsert": bson.M{
			"_id":      primitive.NewObjectID(),
			"bot_id":   b.BotID,
			"added_at": b.AddedAt,
		},
	}
	opts := options.Update().SetUpsert(true)
	_, err := ColStreamingBots.UpdateOne(ctx, filter, update, opts)
	return err
}

// UpdateStreamingBotStatus updates token_status ("valid"|"invalid"), last_error, and last_checked_at.
func UpdateStreamingBotStatus(botID int64, tokenStatus, lastError string) error {
	if ColStreamingBots == nil {
		return errors.New("database not connected")
	}
	if botID <= 0 {
		return errors.New("invalid bot_id")
	}
	now := time.Now().UTC()
	ctx, cancel := Ctx()
	defer cancel()

	_, err := ColStreamingBots.UpdateOne(
		ctx,
		bson.M{"bot_id": botID},
		bson.M{
			"$set": bson.M{
				"token_status":    tokenStatus,
				"last_error":      strings.TrimSpace(lastError),
				"last_checked_at": now,
				"updated_at":      now,
			},
		},
	)
	return err
}

// GetAllStreamingBots returns all permanently saved streaming bots sorted oldest-first.
func GetAllStreamingBots() ([]*StreamingBot, error) {
	if ColStreamingBots == nil {
		return nil, nil
	}
	ctx, cancel := Ctx()
	defer cancel()

	opts := options.Find().SetSort(bson.D{{Key: "added_at", Value: 1}})
	cur, err := ColStreamingBots.Find(ctx, bson.M{}, opts)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)

	var out []*StreamingBot
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetStreamingBotByID fetches a single saved streaming bot by Telegram bot_id.
func GetStreamingBotByID(botID int64) (*StreamingBot, error) {
	if ColStreamingBots == nil {
		return nil, errors.New("database not connected")
	}
	ctx, cancel := Ctx()
	defer cancel()

	var b StreamingBot
	err := ColStreamingBots.FindOne(ctx, bson.M{"bot_id": botID}).Decode(&b)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return &b, nil
}

// GetStreamingBotByToken fetches a saved streaming bot by raw token.
func GetStreamingBotByToken(token string) (*StreamingBot, error) {
	if ColStreamingBots == nil {
		return nil, errors.New("database not connected")
	}
	ctx, cancel := Ctx()
	defer cancel()

	var b StreamingBot
	err := ColStreamingBots.FindOne(ctx, bson.M{"token": strings.TrimSpace(token)}).Decode(&b)
	if err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	return &b, nil
}

// DeleteStreamingBot permanently removes a saved streaming bot by Telegram bot_id.
func DeleteStreamingBot(botID int64) error {
	if ColStreamingBots == nil {
		return errors.New("database not connected")
	}
	ctx, cancel := Ctx()
	defer cancel()

	_, err := ColStreamingBots.DeleteOne(ctx, bson.M{"bot_id": botID})
	return err
}

// DeleteInvalidStreamingBots permanently removes all saved streaming bots whose token_status is "invalid".
func DeleteInvalidStreamingBots() (int64, error) {
	if ColStreamingBots == nil {
		return 0, errors.New("database not connected")
	}
	ctx, cancel := Ctx()
	defer cancel()

	res, err := ColStreamingBots.DeleteMany(ctx, bson.M{"token_status": TokenStatusInvalid})
	if err != nil {
		return 0, err
	}
	return res.DeletedCount, nil
}
