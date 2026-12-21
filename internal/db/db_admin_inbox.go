package db

// admin_inbox — students che messages ani bot updates (notifications) jase ghadtat tase save hotat,
// admin Telegram var active asla kiva nasla tari Web Admin Panel madhe disatat ani tithun reply deta yeto.
import (
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func colAdminInbox() *mongo.Collection { return Database.Collection("admin_inbox") }

type InboxReply struct {
	Text string    `bson:"text" json:"text"`
	At   time.Time `bson:"at"   json:"at"`
}

type InboxItem struct {
	ID        primitive.ObjectID `bson:"_id,omitempty" json:"id"`
	Kind      string             `bson:"kind"          json:"kind"` // message | notification
	TGID      int64              `bson:"tg_id"         json:"tg_id"`
	Name      string             `bson:"name"          json:"name"`
	Username  string             `bson:"username"      json:"username"`
	Text      string             `bson:"text"          json:"text"`
	Read      bool               `bson:"read"          json:"read"`
	Replies   []InboxReply       `bson:"replies"       json:"replies"`
	CreatedAt time.Time          `bson:"created_at"    json:"created_at"`
}

var inboxIdxOnce sync.Once

func InboxAdd(kind, name, username string, tgID int64, text string) {
	if Database == nil {
		return
	}
	inboxIdxOnce.Do(func() { // 30 diwsanni junye items apoaap delete (inbox motha hou naye)
		ictx, icancel := Ctx()
		defer icancel()
		_, _ = colAdminInbox().Indexes().CreateOne(ictx, mongo.IndexModel{
			Keys:    bson.D{{Key: "created_at", Value: 1}},
			Options: options.Index().SetExpireAfterSeconds(30 * 24 * 3600),
		})
	})
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = colAdminInbox().InsertOne(ctx, InboxItem{
		Kind: kind, TGID: tgID, Name: name, Username: username, Text: text,
		Replies: []InboxReply{}, CreatedAt: time.Now(),
	})
}

func InboxList(kind string, limit int64) ([]InboxItem, error) {
	ctx, cancel := Ctx()
	defer cancel()
	f := bson.M{}
	if kind != "" {
		f["kind"] = kind
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	cur, err := colAdminInbox().Find(ctx, f, options.Find().SetSort(bson.M{"created_at": -1}).SetLimit(limit))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	out := []InboxItem{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func InboxUnread() (msgs, notes int64) {
	ctx, cancel := Ctx()
	defer cancel()
	msgs, _ = colAdminInbox().CountDocuments(ctx, bson.M{"kind": "message", "read": false})
	notes, _ = colAdminInbox().CountDocuments(ctx, bson.M{"kind": "notification", "read": false})
	return
}

func InboxGet(id primitive.ObjectID) (*InboxItem, error) {
	ctx, cancel := Ctx()
	defer cancel()
	var it InboxItem
	if err := colAdminInbox().FindOne(ctx, bson.M{"_id": id}).Decode(&it); err != nil {
		return nil, err
	}
	return &it, nil
}

func InboxMarkRead(id primitive.ObjectID) {
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = colAdminInbox().UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"read": true}})
}

func InboxMarkAllRead(kind string) {
	ctx, cancel := Ctx()
	defer cancel()
	f := bson.M{"read": false}
	if kind != "" {
		f["kind"] = kind
	}
	_, _ = colAdminInbox().UpdateMany(ctx, f, bson.M{"$set": bson.M{"read": true}})
}

func InboxAddReply(id primitive.ObjectID, text string) {
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = colAdminInbox().UpdateOne(ctx, bson.M{"_id": id}, bson.M{
		"$push": bson.M{"replies": InboxReply{Text: text, At: time.Now()}},
		"$set":  bson.M{"read": true},
	})
}

func InboxDelete(id primitive.ObjectID) {
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = colAdminInbox().DeleteOne(ctx, bson.M{"_id": id})
}
