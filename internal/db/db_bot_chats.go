package db

// bot_chats — jithe course BOT admin/owner ahe ase channels/groups cha registry.
// Telegram bots aaplya chats chi yadi ghevu shakat nahit, mhanun jevha pan ek chat bot-admin mhanun
// confirm hoto (newchat / addchat / AutoSync destination madhe ID takla) tevha ithe save kartoy.
// Destination list ithun + courses + AutoSync tasks + userbot dialogs madhun banto (ani bot kadun live verify hote).
import (
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

func colBotChats() *mongo.Collection { return Database.Collection("bot_chats") }

type BotChat struct {
	ChatID  int64     `bson:"_id"` // Bot-API style -100...
	Title   string    `bson:"title"`
	AddedAt time.Time `bson:"added_at"`
}

func BotChatPut(chatID int64, title string) {
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = colBotChats().UpdateOne(ctx,
		bson.M{"_id": chatID},
		bson.M{"$set": bson.M{"title": title}, "$setOnInsert": bson.M{"added_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
}

func BotChatDelete(chatID int64) {
	ctx, cancel := Ctx()
	defer cancel()
	_, _ = colBotChats().DeleteOne(ctx, bson.M{"_id": chatID})
}

func BotChatList() []BotChat {
	ctx, cancel := Ctx()
	defer cancel()
	cur, err := colBotChats().Find(ctx, bson.M{})
	if err != nil {
		return nil
	}
	defer cur.Close(ctx)
	var out []BotChat
	_ = cur.All(ctx, &out)
	return out
}
