package db

// Course chats (course -> private channel/group) ani single-use invite links cha tracking.
import (
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func colCourseChats() *mongo.Collection   { return Database.Collection("course_chats") }
func colCourseInvites() *mongo.Collection { return Database.Collection("course_invites") }

// OnAccessGranted — access grant/renew zalyavar call hoto (commands package set karto). nil asel tar kahi nahi.
var OnAccessGranted func(userID, courseID primitive.ObjectID)

type CourseChat struct {
	CourseID primitive.ObjectID `bson:"course_id" json:"course_id"`
	ChatID   int64              `bson:"chat_id" json:"chat_id"` // Bot-API style -100...
	Title    string             `bson:"title" json:"title"`
}

func CourseChatAdd(courseID primitive.ObjectID, chatID int64, title string) {
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = colCourseChats().UpdateOne(ctx,
		bson.M{"course_id": courseID, "chat_id": chatID},
		bson.M{"$set": bson.M{"title": title}},
		options.Update().SetUpsert(true))
}

func CourseChatRemove(courseID primitive.ObjectID, chatID int64) {
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = colCourseChats().DeleteOne(ctx, bson.M{"course_id": courseID, "chat_id": chatID})
}

// CourseChatList — course la link kelele chats (course.ChannelID ithe nahi — caller jodto).
func CourseChatList(courseID primitive.ObjectID) []CourseChat {
	ctx, cancel := Ctx()
	defer cancel()
	cur, err := colCourseChats().Find(ctx, bson.M{"course_id": courseID})
	if err != nil {
		return nil
	}
	defer cur.Close(ctx)
	var out []CourseChat
	_ = cur.All(ctx, &out)
	return out
}

const (
	InviteActive  = "active"
	InviteUsed    = "used"
	InviteExpired = "expired"
	InviteRevoked = "revoked"
)

type CourseInvite struct {
	ID             primitive.ObjectID `bson:"_id,omitempty" json:"id"`
	CourseID       primitive.ObjectID `bson:"course_id" json:"course_id"`
	CourseTtl      string             `bson:"course_title" json:"course_title"`
	ChatID         int64              `bson:"chat_id" json:"chat_id"`
	ChatTitle      string             `bson:"chat_title" json:"chat_title"`
	StudentTG      int64              `bson:"student_tg" json:"student_tg"` // jyasathi link (0 = konihi)
	Link           string             `bson:"link" json:"link"`
	Source         string             `bson:"source" json:"source"` // "admin" | "user" (buy/auto)
	CreatedBy      int64              `bson:"created_by" json:"created_by"`
	CreatedAt      time.Time          `bson:"created_at" json:"created_at"`
	ExpiresAt      time.Time          `bson:"expires_at" json:"expires_at"`
	Status         string             `bson:"status" json:"status"`
	UsedAt         time.Time          `bson:"used_at,omitempty" json:"used_at,omitempty"`
	JoinedTG       int64              `bson:"joined_tg,omitempty" json:"joined_tg,omitempty"`
	JoinedName     string             `bson:"joined_name,omitempty" json:"joined_name,omitempty"`
	JoinedUsername string             `bson:"joined_username,omitempty" json:"joined_username,omitempty"`
	Mismatch       bool               `bson:"mismatch,omitempty" json:"mismatch,omitempty"` // dusrya user ne vaparli

	// ── Phase 3: membership validity ──
	MemberDays  int       `bson:"member_days,omitempty" json:"member_days,omitempty"`   // admin ne dilela validity (0 = without validity / access cha expiry follow)
	MemberUntil time.Time `bson:"member_until,omitempty" json:"member_until,omitempty"` // MemberDays > 0 asel tar join + days (extend ne vadhto)
	JoinedHash  int64     `bson:"joined_hash,omitempty" json:"joined_hash,omitempty"`   // kick sathi (user access hash, bot kadun)
	Removed     bool      `bson:"removed,omitempty" json:"removed,omitempty"`
	RemovedAt   time.Time `bson:"removed_at,omitempty" json:"removed_at,omitempty"`
	Reminded    int       `bson:"reminded,omitempty" json:"reminded,omitempty"` // bitmask: 1 = 3 divas adhi, 2 = 1 divas adhi
}

// GetAccessRecord — (user, course) cha Access doc (expired asla tari). nil = nahi.
func GetAccessRecord(userID, courseID primitive.ObjectID) *Access {
	ctx, cancel := Ctx()
	defer cancel()
	var a Access
	if err := ColAccess.FindOne(ctx, bson.M{"user_id": userID, "course_id": courseID}).Decode(&a); err != nil {
		return nil
	}
	return &a
}

// CourseInviteMembers — join zalele ani ajun remove na zalele (active members), newest first.
func CourseInviteMembers() []CourseInvite {
	ctx, cancel := Ctx()
	defer cancel()
	cur, err := colCourseInvites().Find(ctx,
		bson.M{"status": InviteUsed, "joined_tg": bson.M{"$gt": 0}, "removed": bson.M{"$ne": true}},
		options.Find().SetSort(bson.D{{Key: "used_at", Value: -1}}))
	if err != nil {
		return nil
	}
	defer cur.Close(ctx)
	var out []CourseInvite
	_ = cur.All(ctx, &out)
	return out
}

func CourseInviteCreate(inv *CourseInvite) error {
	ctx, cancel := Ctx()
	defer cancel()
	inv.CreatedAt = time.Now()
	inv.Status = InviteActive
	res, err := colCourseInvites().InsertOne(ctx, inv)
	if err == nil {
		if id, ok := res.InsertedID.(primitive.ObjectID); ok {
			inv.ID = id
		}
	}
	return err
}

func CourseInviteGet(id primitive.ObjectID) (*CourseInvite, error) {
	ctx, cancel := Ctx()
	defer cancel()
	var inv CourseInvite
	if err := colCourseInvites().FindOne(ctx, bson.M{"_id": id}).Decode(&inv); err != nil {
		return nil, err
	}
	return &inv, nil
}

func CourseInviteSet(id primitive.ObjectID, fields bson.M) {
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = colCourseInvites().UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": fields})
}

// CourseInviteActiveFor — ya student + course + chat sathi adhich active (na vaparleli, na expire zaleli) link.
func CourseInviteActiveFor(courseID primitive.ObjectID, chatID, studentTG int64) *CourseInvite {
	ctx, cancel := Ctx()
	defer cancel()
	var inv CourseInvite
	err := colCourseInvites().FindOne(ctx, bson.M{
		"course_id": courseID, "chat_id": chatID, "student_tg": studentTG,
		"status": InviteActive, "expires_at": bson.M{"$gt": time.Now().Add(2 * time.Minute)},
	}).Decode(&inv)
	if err != nil {
		return nil
	}
	return &inv
}

// CourseInviteUsedFor — student ne ya course cha kuthla link adhich vaparla ka (re-DM tala).
func CourseInviteUsedFor(courseID primitive.ObjectID, studentTG int64) bool {
	ctx, cancel := Ctx()
	defer cancel()
	n, err := colCourseInvites().CountDocuments(ctx, bson.M{"course_id": courseID, "student_tg": studentTG, "status": InviteUsed, "removed": bson.M{"$ne": true}})
	return err == nil && n > 0
}

func CourseInvitesByStatus(status string) []CourseInvite {
	ctx, cancel := Ctx()
	defer cancel()
	cur, err := colCourseInvites().Find(ctx, bson.M{"status": status})
	if err != nil {
		return nil
	}
	defer cur.Close(ctx)
	var out []CourseInvite
	_ = cur.All(ctx, &out)
	return out
}

// CourseInvitesNeedingSync — active invites + purvi "used" zalelya pan joined_tg==0 rahilelya invites (repair sathi).
func CourseInvitesNeedingSync() []CourseInvite {
	ctx, cancel := Ctx()
	defer cancel()
	cur, err := colCourseInvites().Find(ctx, bson.M{
		"$or": []bson.M{
			{"status": InviteActive},
			{
				"status":     InviteUsed,
				"removed":    bson.M{"$ne": true},
				"created_at": bson.M{"$gt": time.Now().AddDate(0, 0, -90)},
				"$or": []bson.M{
					{"joined_tg": 0},
					{"joined_tg": bson.M{"$exists": false}},
				},
			},
		},
	})
	if err != nil {
		return nil
	}
	defer cur.Close(ctx)
	var out []CourseInvite
	_ = cur.All(ctx, &out)
	return out
}

func normInviteLink(link string) string {
	s := strings.TrimSpace(link)
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimRight(s, "/")
	return s
}

// CourseInviteLinkMatches — Telegram kadhi kadhi UpdateChannelParticipant madhe invite link cha shevat "..." ne mask karto.
// Exact match kiva masked prefix match (min 12 chars) donhi handle karte.
func CourseInviteLinkMatches(stored, incoming string) bool {
	a := normInviteLink(stored)
	b := normInviteLink(incoming)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if strings.HasSuffix(b, "...") {
		prefix := strings.TrimSuffix(b, "...")
		if len(prefix) >= 12 && strings.HasPrefix(a, prefix) {
			return true
		}
	}
	if strings.HasSuffix(a, "...") {
		prefix := strings.TrimSuffix(a, "...")
		if len(prefix) >= 12 && strings.HasPrefix(b, prefix) {
			return true
		}
	}
	return false
}

// CourseInviteFindByChatAndLink — real-time join update madhun matching DB invite shodhto.
func CourseInviteFindByChatAndLink(chatID int64, link string) *CourseInvite {
	if chatID == 0 || strings.TrimSpace(link) == "" {
		return nil
	}
	ctx, cancel := Ctx()
	defer cancel()
	cur, err := colCourseInvites().Find(ctx,
		bson.M{"chat_id": chatID, "status": bson.M{"$in": []string{InviteActive, InviteUsed, InviteExpired}}},
		options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}}).SetLimit(120))
	if err != nil {
		return nil
	}
	defer cur.Close(ctx)
	var list []CourseInvite
	_ = cur.All(ctx, &list)
	// Pass 1: prefer active or used-without-joined_tg
	for i := range list {
		inv := &list[i]
		if (inv.Status == InviteActive || (inv.Status == InviteUsed && inv.JoinedTG == 0)) && CourseInviteLinkMatches(inv.Link, link) {
			return inv
		}
	}
	// Pass 2: fallback to expired (in case tracker marked expired right as user joined) or already used
	for i := range list {
		inv := &list[i]
		if CourseInviteLinkMatches(inv.Link, link) {
			return inv
		}
	}
	return nil
}

// CourseInviteMarkLeft — member swatah group/channel sodun gela tar removed=true mark karto.
func CourseInviteMarkLeft(chatID, userID int64) int64 {
	if chatID == 0 || userID <= 0 {
		return 0
	}
	ctx, cancel := Ctx()
	defer cancel()
	res, err := colCourseInvites().UpdateMany(ctx,
		bson.M{"chat_id": chatID, "joined_tg": userID, "status": InviteUsed, "removed": bson.M{"$ne": true}},
		bson.M{"$set": bson.M{"removed": true, "removed_at": time.Now()}})
	if err != nil || res == nil {
		return 0
	}
	return res.ModifiedCount
}

func CourseInviteRecent(limit int64) []CourseInvite {
	ctx, cancel := Ctx()
	defer cancel()
	cur, err := colCourseInvites().Find(ctx, bson.M{}, options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}}).SetLimit(limit))
	if err != nil {
		return nil
	}
	defer cur.Close(ctx)
	var out []CourseInvite
	_ = cur.All(ctx, &out)
	return out
}
