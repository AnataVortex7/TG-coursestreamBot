package commands

import (
	"errors"
	"math/rand"
	"strings"

	"github.com/gotd/td/tg"
)

// WebSendTelegramText — Admin Panel Inbox varun student la Telegram DM (reply).
func WebSendTelegramText(tgID int64, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("reply text rikama aahe")
	}
	if tgID == 0 {
		return errors.New("Telegram ID nahi")
	}
	c := MainBotClient
	if c == nil {
		return errors.New("Bot client chalu nahi")
	}
	var peer tg.InputPeerClass
	if c.PeerStorage != nil {
		if p := c.PeerStorage.GetInputPeerById(tgID); p != nil && !p.Zero() {
			peer = p
		}
	}
	if peer == nil {
		peer = &tg.InputPeerUser{UserID: tgID}
	}
	ctx := c.CreateContext()
	_, err := c.API().MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
		Peer: peer, Message: text, RandomID: rand.Int63(),
	})
	return err
}
