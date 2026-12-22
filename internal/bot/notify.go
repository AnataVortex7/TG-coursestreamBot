package bot

import (
	"EverythingSuckz/fsb/internal/db"
	"EverythingSuckz/fsb/config"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"strings"
	"time"

	"github.com/gotd/td/tg"
)

// NotifyAllowedUsers — config.ValueOf.AllowedUsers (admin chi Telegram ID's,
// jya ALLOWED_USERS env var madhe already aahet, /addcourse,/grantaccess
// sarkhe commands chalvayla allowed) - tyana ek plain text DM pathavto.
//
// Email sobat ha extra channel — user ne /api/contact var message kela
// kiva /api/purchase var course/batch "buy" submit kela tar ithun call hoto.
//
// Limitation: jya admin ne kadhich bot la kahich (command/message) pathavla
// nahi, tyacha Telegram peer cache madhe nasto — Telegram bots la arbitrary
// user ID var pahilyanda DM pathavता yet nahi (platform restriction, bug
// nahi). Already commands chalवणारे admin sathi he nehmi kaam karel, kaaran
// te aadhich bot la message pathavlele aahet.
func NotifyAllowedUsers(text string) {
	adminIDs := db.AdminNotifyTargets(text)
	botToken := config.ValueOf.BotToken
	if len(adminIDs) == 0 {
		log.Printf("[Notify] No active admin - saved to Admin Inbox only")
		return
	}
	for _, id := range adminIDs {
		adminID := id
		go func() {
			defer recoverGo()
			if err := SendTelegramDM(adminID, text); err != nil {
				log.Printf("[Notify] AllowedUser %d MTProto DM failed: %v — trying HTTP fallback", adminID, err)
				if botToken != "" {
					if hErr := sendHTTPDM(botToken, adminID, text); hErr != nil {
						log.Printf("[Notify] AllowedUser %d HTTP DM also failed: %v", adminID, hErr)
					}
				}
			}
		}()
	}
}

// SendTelegramDM — kontyahi Telegram userID la plain text DM pathavto.
// Admin (ALLOWED_USERS) sathi NotifyAllowedUsers vaprto, ani website users
// sathi (TelegramID linked asel tar) adminBroadcast / adminSendMessageToUser
// madhun direct call hoto. Peer cache aagodarच WarmAdminPeerCache /
// WarmUserPeerCache ne warm kelela aste, tyamule user ne punha message
// karaychi garaj nasते.
//
// Peer cache madhe sapadla nahi tar error return karto — caller (email
// sarkhech) best-effort म्हणून ignore/log karू shakto, request fail hot nahi.
func SendTelegramDM(userID int64, text string) error {
	if Bot == nil {
		botToken := config.ValueOf.BotToken
		if botToken != "" && userID > 0 {
			return sendHTTPDM(botToken, userID, text)
		}
		return fmt.Errorf("bot client running nahi")
	}
	if userID == 0 {
		return fmt.Errorf("invalid telegram userID: 0")
	}

	peer := Bot.PeerStorage.GetInputPeerById(userID)
	inputPeer, ok := peer.(*tg.InputPeerUser)
	var mtErr error
	if ok && inputPeer != nil && inputPeer.AccessHash != 0 {
		ctx, cancel := context.WithTimeout(Bot.CreateContext(), 8*time.Second)
		_, mtErr = Bot.API().MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
			Peer:     inputPeer,
			Message:  text,
			RandomID: rand.Int63(),
		})
		cancel()
		if mtErr == nil {
			return nil
		}
		log.Printf("[SendTelegramDM] MTProto send to %d failed (%v) — falling back to HTTP Bot API", userID, mtErr)
	}

	// [FALLBACK] MTProto peer cache miss / timeout / error — HTTP Bot API चा वापर करून थेट DM पाठवतो
	botToken := config.ValueOf.BotToken
	if botToken != "" {
		if hErr := sendHTTPDM(botToken, userID, text); hErr != nil {
			log.Printf("[SendTelegramDM] HTTP Bot API send to %d failed: %v", userID, hErr)
			// HTTP blocked + peer not cached: bots can usually reach a user who
			// has started the bot with access_hash 0 over MTProto.
			ctx, cancel := context.WithTimeout(Bot.CreateContext(), 8*time.Second)
			defer cancel()
			if _, zErr := Bot.API().MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer:     &tg.InputPeerUser{UserID: userID},
				Message:  text,
				RandomID: rand.Int63(),
			}); zErr != nil {
				log.Printf("[SendTelegramDM] MTProto (access_hash 0) to %d failed: %v", userID, zErr)
				return hErr
			}
			return nil
		}
		return nil
	}
	if mtErr != nil {
		return mtErr
	}
	return fmt.Errorf("telegram peer cache madhe nahi (user %d)", userID)
}

func SendTelegramDMWithMarkup(userID int64, text string, markup tg.ReplyMarkupClass) error {
	if Bot == nil || userID == 0 {
		return SendTelegramDM(userID, text)
	}
	peer := Bot.PeerStorage.GetInputPeerById(userID)
	inputPeer, ok := peer.(*tg.InputPeerUser)
	if ok {
		ctx := Bot.CreateContext()
		_, err := Bot.API().MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
			Peer:        inputPeer,
			Message:     text,
			ReplyMarkup: markup,
			RandomID:    rand.Int63(),
		})
		if err == nil {
			return nil
		}
	}
	return SendTelegramDM(userID, text)
}

func sendHTTPDM(botToken string, userID int64, text string) error {
	if botToken == "" || userID == 0 || strings.TrimSpace(text) == "" {
		return fmt.Errorf("empty botToken, userID, or text provided")
	}
	url := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", botToken)
	payload, err := json.Marshal(map[string]interface{}{
		"chat_id": userID,
		"text":    text,
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP sendMessage status %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// SendOTPToTelegram — website login OTP थेट user च्या Telegram chat वर पाठवतो.
// email ऐवजी हाच एकमेव OTP delivery channel आहे. Peer cache आधीच WarmUserPeerCache
// ने warm केलेला असतो (linked users साठी), त्यामुळे redeploy नंतरही लगेच काम करतो.
func SendOTPToTelegram(telegramID int64, otpPlain string) error {
	text := fmt.Sprintf(
		"🔐 Login OTP\n\n"+
			"तुमचा code: %s\n\n"+
			"⏳ 10 मिनिटांत expire होईल.\n"+
			"🚫 हा OTP कुणालाही (agent/admin सकट) share करू नका.",
		otpPlain,
	)
	// Prefer direct HTTP Bot API first for OTP (never needs MTProto peer cache, fast 15s timeout),
	// fallback to MTProto if HTTP fails.
	if config.ValueOf.BotToken != "" && telegramID > 0 {
		if err := sendHTTPDM(config.ValueOf.BotToken, telegramID, text); err == nil {
			return nil
		} else {
			log.Printf("[SendOTPToTelegram] HTTP Bot API failed for %d (%v) — trying MTProto", telegramID, err)
		}
	}
	return SendTelegramDM(telegramID, text)
}

// SetAttractiveBotMenuCommands — Telegram chat bar मध्ये दिसायला सुंदर Menu बटन सेट करतो
func SetAttractiveBotMenuCommands(botToken string) {
	if botToken == "" {
		return
	}
	url := fmt.Sprintf("https://api.telegram.org/bot%s/setMyCommands", botToken)
	commands := []map[string]string{
		{"command": "start", "description": "🚀 Start / Main Menu"},
		{"command": "courses", "description": "📚 Browse All Courses"},
		{"command": "userbot", "description": "⭐ Userbot Login & Settings Menu"},
		{"command": "cmd", "description": "💻 Admin Commands Menu"},
		{"command": "predownload", "description": "⚡ Fast Pre-download Course"},
		{"command": "userbotdl", "description": "📥 Download via Userbot"},
		{"command": "copychannel", "description": "🔄 Copy Channel Lectures"},
		{"command": "status", "description": "📊 Bot & Worker Status"},
		{"command": "help", "description": "❓ Help & Instructions"},
	}
	payload, err := json.Marshal(map[string]interface{}{
		"commands": commands,
		"scope":    map[string]string{"type": "default"},
	})
	if err != nil {
		return
	}

	for attempt := 1; attempt <= 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(payload))
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			time.Sleep(2 * time.Second)
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		cancel()
		log.Printf("[BotMenu] Telegram setMyCommands response: %s", string(body))
		if strings.Contains(string(body), `"ok":true`) {
			break
		}
		time.Sleep(2 * time.Second)
	}

	// ── setChatMenuButton — Telegram UI मध्ये Mic/Attachment Icon जवळ '≡ Menu' बटण Force दाखवण्यासाठी ──
	menuUrl := fmt.Sprintf("https://api.telegram.org/bot%s/setChatMenuButton", botToken)
	menuPayload, _ := json.Marshal(map[string]interface{}{
		"menu_button": map[string]string{
			"type": "commands",
		},
	})
	mCtx, mCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer mCancel()
	mReq, mErr := http.NewRequestWithContext(mCtx, "POST", menuUrl, bytes.NewReader(menuPayload))
	if mErr == nil {
		mReq.Header.Set("Content-Type", "application/json")
		if mResp, doErr := http.DefaultClient.Do(mReq); doErr == nil {
			mBody, _ := io.ReadAll(mResp.Body)
			mResp.Body.Close()
			log.Printf("[BotMenu] Telegram setChatMenuButton response: %s", string(mBody))
		}
	}
}

var (
	cachedBotUsername string
)

// ActiveBotUsername — navin BOT_TOKEN takla asel ani BOT_USERNAME env update nasel tari
// live bot cha khara @username (Bot.Self -> getMe API -> config.BotUsername) return karto.
func ActiveBotUsername() string {
	if Bot != nil && Bot.Self != nil && strings.TrimSpace(Bot.Self.Username) != "" {
		u := strings.TrimPrefix(strings.TrimSpace(Bot.Self.Username), "@")
		cachedBotUsername = u
		return u
	}
	if cachedBotUsername != "" {
		return cachedBotUsername
	}
	if tok := config.ValueOf.BotToken; tok != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("https://api.telegram.org/bot%s/getMe", tok), nil)
		if err == nil {
			if resp, err := http.DefaultClient.Do(req); err == nil {
				defer resp.Body.Close()
				var out struct {
					OK     bool `json:"ok"`
					Result struct {
						Username string `json:"username"`
					} `json:"result"`
				}
				if json.NewDecoder(resp.Body).Decode(&out) == nil && out.OK && strings.TrimSpace(out.Result.Username) != "" {
					cachedBotUsername = strings.TrimPrefix(strings.TrimSpace(out.Result.Username), "@")
					return cachedBotUsername
				}
			}
		}
	}
	return strings.TrimPrefix(strings.TrimSpace(config.ValueOf.BotUsername), "@")
}
