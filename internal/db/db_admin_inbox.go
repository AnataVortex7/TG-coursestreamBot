// internal/db/db_admin_inbox.go
//
// Admin Inbox — user messages ani admin notifications chi nond. Admin locked
// astana chat madhe kahi jaat nahi; sagle ithe rahte (Phase 3: web panel).
package db

import (
	"log"
	"sync"
	"sync/atomic"
	"time"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/utils"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const (
	InboxMessage      = "message"
	InboxNotification = "notification"
	InboxProgress     = "progress"
	InboxReply        = "reply"
)

type AdminInboxItem struct {
	ID        primitive.ObjectID `bson:"_id"`
	Type      string             `bson:"type"`
	TGID      int64              `bson:"tg_id,omitempty"`
	Name      string             `bson:"name,omitempty"`
	Username  string             `bson:"username,omitempty"`
	MsgID     int                `bson:"msg_id,omitempty"` // user chat madhla message ID (file parat kadhayla)
	Text      string             `bson:"text"`
	Media     string             `bson:"media,omitempty"`
	Read      bool               `bson:"read"`
	CreatedAt time.Time          `bson:"created_at"`
	UpdatedAt time.Time          `bson:"updated_at"`
	Key       int                `bson:"key,omitempty"` // progress: chat message ID
}

var inboxIndexOnce sync.Once

func ensureInboxIndexes() {
	ctx, cancel := Ctx()
	defer cancel()
	_, err := Database.Collection("admin_inbox").Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "updated_at", Value: -1}}},
		{Keys: bson.D{{Key: "type", Value: 1}, {Key: "tg_id", Value: 1}, {Key: "key", Value: 1}}},
		{Keys: bson.D{{Key: "read", Value: 1}}},
	})
	if err != nil {
		log.Printf("[AdminInbox] index create failed: %v", err)
	}
}

// SaveAdminInbox — best-effort; error fakt log hoto.
func SaveAdminInbox(it AdminInboxItem) {
	if Database == nil {
		return
	}
	inboxIndexOnce.Do(ensureInboxIndexes)
	it.ID = primitive.NewObjectID()
	it.CreatedAt = time.Now()
	it.UpdatedAt = it.CreatedAt
	ctx, cancel := Ctx()
	defer cancel()
	if _, err := Database.Collection("admin_inbox").InsertOne(ctx, it); err != nil {
		log.Printf("[AdminInbox] save failed: %v", err)
	}
}

// IsLockedAdmin — ALLOWED_USERS madhla pan sadhya locked.
func IsLockedAdmin(id int64) bool {
	return utils.Contains(config.ValueOf.AllowedUsers, id) && !IsAdminActive(id)
}

// ActiveAdminIDs — jyanchya chat madhe admin messages jaau shaktat.
func ActiveAdminIDs() []int64 {
	var out []int64
	for _, id := range config.ValueOf.AllowedUsers {
		if IsAdminActive(id) {
			out = append(out, id)
		}
	}
	return out
}

// AdminNotifyTargets — notification Inbox madhe save karto ani active admins deto.
func AdminNotifyTargets(text string) []int64 {
	SaveAdminInbox(AdminInboxItem{Type: InboxNotification, Text: text})
	return ActiveAdminIDs()
}

// IsConfigAdmin — ALLOWED_USERS madhla (locked kiva unlocked).
func IsConfigAdmin(id int64) bool {
	return utils.Contains(config.ValueOf.AllowedUsers, id)
}

var virtualSeq atomic.Int64

// NewVirtualMsgID — locked astana Telegram var na pathavlelya message cha (negative) ID.
func NewVirtualMsgID() int {
	virtualSeq.CompareAndSwap(0, time.Now().UnixMilli())
	return int(-virtualSeq.Add(1))
}

// SaveProgress — ek progress message = Inbox madhli ek entry; edit zala ki tich update.
func SaveProgress(adminID int64, msgID int, text string) {
	if Database == nil || msgID == 0 || !IsConfigAdmin(adminID) {
		return
	}
	ctx, cancel := Ctx()
	defer cancel()
	now := time.Now()
	_, err := Database.Collection("admin_inbox").UpdateOne(ctx,
		bson.M{"type": InboxProgress, "tg_id": adminID, "key": msgID},
		bson.M{"$set": bson.M{"text": text, "updated_at": now},
			"$setOnInsert": bson.M{"created_at": now, "read": true}},
		options.Update().SetUpsert(true))
	if err != nil {
		log.Printf("[AdminInbox] progress save failed: %v", err)
	}
}

// DeleteProgress — bot ne progress message delete (rotate) kela ki Inbox madhun pan.
func DeleteProgress(adminID int64, msgID int) {
	if Database == nil || !IsConfigAdmin(adminID) {
		return
	}
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = Database.Collection("admin_inbox").DeleteOne(ctx, bson.M{"type": InboxProgress, "tg_id": adminID, "key": msgID})
}

// ListAdminInbox — kind "" mhanje sagle. Navin aadhi.
func ListAdminInbox(kind string, limit int64) ([]AdminInboxItem, error) {
	ctx, cancel := Ctx()
	defer cancel()
	f := bson.M{}
	if kind != "" {
		f["type"] = kind
	}
	cur, err := Database.Collection("admin_inbox").Find(ctx, f,
		options.Find().SetSort(bson.D{{Key: "updated_at", Value: -1}}).SetLimit(limit))
	if err != nil {
		return nil, err
	}
	out := []AdminInboxItem{}
	err = cur.All(ctx, &out)
	return out, err
}

func GetAdminInboxItem(id primitive.ObjectID) (*AdminInboxItem, error) {
	ctx, cancel := Ctx()
	defer cancel()
	var it AdminInboxItem
	if err := Database.Collection("admin_inbox").FindOne(ctx, bson.M{"_id": id}).Decode(&it); err != nil {
		return nil, err
	}
	return &it, nil
}

func CountUnreadAdminInbox() int64 {
	ctx, cancel := Ctx()
	defer cancel()
	n, _ := Database.Collection("admin_inbox").CountDocuments(ctx, bson.M{"read": false})
	return n
}

func MarkAdminInboxRead() error {
	ctx, cancel := Ctx()
	defer cancel()
	_, err := Database.Collection("admin_inbox").UpdateMany(ctx, bson.M{"read": false}, bson.M{"$set": bson.M{"read": true}})
	return err
}

func DeleteAdminInboxItem(id primitive.ObjectID) error {
	ctx, cancel := Ctx()
	defer cancel()
	_, err := Database.Collection("admin_inbox").DeleteOne(ctx, bson.M{"_id": id})
	return err
}
