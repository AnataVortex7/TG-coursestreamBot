package db

// chat_admin_plan — navin channel/group banvtana konala admin banvaycha (main bot, worker bots,
// extra users/bots) ani konti permissions. Ekach global default doc.
import (
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type ChatAdminPerms struct {
	ChangeInfo     bool `bson:"change_info"     json:"change_info"`
	PostMessages   bool `bson:"post_messages"   json:"post_messages"`
	EditMessages   bool `bson:"edit_messages"   json:"edit_messages"`
	DeleteMessages bool `bson:"delete_messages" json:"delete_messages"`
	BanUsers       bool `bson:"ban_users"       json:"ban_users"`
	InviteUsers    bool `bson:"invite_users"    json:"invite_users"`
	PinMessages    bool `bson:"pin_messages"    json:"pin_messages"`
	ManageTopics   bool `bson:"manage_topics"   json:"manage_topics"`
	ManageCall     bool `bson:"manage_call"     json:"manage_call"`
	Anonymous      bool `bson:"anonymous"       json:"anonymous"`
	AddAdmins      bool `bson:"add_admins"      json:"add_admins"` // default false — "make admin" right
}

// FullAdminPerms — sagle rights, fakt "Add New Admins" sodun.
func FullAdminPerms() ChatAdminPerms {
	return ChatAdminPerms{
		ChangeInfo: true, PostMessages: true, EditMessages: true, DeleteMessages: true,
		BanUsers: true, InviteUsers: true, PinMessages: true, ManageTopics: true, ManageCall: true,
	}
}

type ChatAdminExtra struct {
	Username string         `bson:"username" json:"username"` // @ shivay
	Rank     string         `bson:"rank"     json:"rank"`
	Perms    ChatAdminPerms `bson:"perms"    json:"perms"`
}

type ChatAdminPlan struct {
	MainBot      bool             `bson:"main_bot"       json:"main_bot"`
	MainBotPerms ChatAdminPerms   `bson:"main_bot_perms" json:"main_bot_perms"`
	Workers      bool             `bson:"workers"        json:"workers"`
	WorkersPerms ChatAdminPerms   `bson:"workers_perms"  json:"workers_perms"`
	Extras       []ChatAdminExtra `bson:"extras"         json:"extras"`
}

func DefaultChatAdminPlan() ChatAdminPlan {
	return ChatAdminPlan{
		MainBot: true, MainBotPerms: FullAdminPerms(),
		Workers: true, WorkersPerms: FullAdminPerms(),
		Extras: []ChatAdminExtra{},
	}
}

func colChatAdminPlan() *mongo.Collection { return Database.Collection("chat_admin_plan") }

func GetChatAdminPlan() ChatAdminPlan {
	if Database == nil {
		return DefaultChatAdminPlan()
	}
	ctx, cancel := Ctx()
	defer cancel()
	var doc struct {
		Plan ChatAdminPlan `bson:"plan"`
	}
	if err := colChatAdminPlan().FindOne(ctx, bson.M{"_id": "default"}).Decode(&doc); err != nil {
		return DefaultChatAdminPlan()
	}
	if doc.Plan.Extras == nil {
		doc.Plan.Extras = []ChatAdminExtra{}
	}
	return doc.Plan
}

func SaveChatAdminPlan(p ChatAdminPlan) error {
	ctx, cancel := Ctx()
	defer cancel()
	_, err := colChatAdminPlan().UpdateOne(ctx, bson.M{"_id": "default"},
		bson.M{"$set": bson.M{"plan": p}}, options.Update().SetUpsert(true))
	return err
}
