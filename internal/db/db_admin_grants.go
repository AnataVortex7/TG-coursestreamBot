package db

// admin_grants — ADMIN_PASSWORD ne admin zalele Telegram users.
// pw_hash match nasel (password badalla) tar grant radd hoto.
import (
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func colAdminGrants() *mongo.Collection { return Database.Collection("admin_grants") }

func SaveAdminGrant(tgID int64, pwHash string) {
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = colAdminGrants().UpdateOne(ctx,
		bson.M{"_id": tgID},
		bson.M{"$set": bson.M{"pw_hash": pwHash, "granted_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
}

func DeleteAdminGrant(tgID int64) {
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = colAdminGrants().DeleteOne(ctx, bson.M{"_id": tgID})
}

// LoadAdminGrants — current password hash shi match honare grants (id -> granted_at);
// junye (password badalleli) delete karto.
func LoadAdminGrants(pwHash string) map[int64]time.Time {
	ctx, cancel := Ctx()
	defer cancel()
	if pwHash == "" {
		_, _ = colAdminGrants().DeleteMany(ctx, bson.M{})
		return nil
	}
	_, _ = colAdminGrants().DeleteMany(ctx, bson.M{"pw_hash": bson.M{"$ne": pwHash}})
	cur, err := colAdminGrants().Find(ctx, bson.M{"pw_hash": pwHash})
	if err != nil {
		return nil
	}
	defer cur.Close(ctx)
	var docs []struct {
		ID        int64     `bson:"_id"`
		GrantedAt time.Time `bson:"granted_at"`
	}
	_ = cur.All(ctx, &docs)
	out := make(map[int64]time.Time, len(docs))
	for _, d := range docs {
		out[d.ID] = d.GrantedAt
	}
	return out
}
