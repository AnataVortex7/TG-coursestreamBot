// internal/routes/admin_inbox_api.go
//
// Admin panel "Inbox": user messages, notifications, progress; reply ani file download.
// Sagle routes adminAuthMiddleware chya aat aahet.
package routes

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/db"

	"github.com/gin-gonic/gin"
	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var (
	inboxSetTGRe  = regexp.MustCompile(`/settg (\S+) (\d+)`)
	inboxGrantRe  = regexp.MustCompile(`/grantaccess (\S+) ([0-9a-f]{24})`)
)

func registerAdminInboxAPI(api *gin.RouterGroup) {
	g := api.Group("/inbox")
	g.GET("", inboxList)
	g.GET("/unread", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"unread": db.CountUnreadAdminInbox()}) })
	g.POST("/read", inboxRead)
	g.POST("/reply", inboxReply)
	g.DELETE("/:id", func(c *gin.Context) {
		if it := inboxItem(c); it != nil {
			if err := db.DeleteAdminInboxItem(it.ID); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, gin.H{"ok": true})
		}
	})
	g.POST("/tgmode-off", func(c *gin.Context) {
		n := 0
		for _, id := range db.ActiveAdminIDs() {
			if db.AdminChatPassword() != "" && db.SetAdminUnlocked(id, false) == nil {
				n++
			}
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "turned_off": n})
	})
	g.POST("/:id/action", inboxAction)
	g.GET("/:id/file", inboxFile)
}

func inboxList(c *gin.Context) {
	items, err := db.ListAdminInbox(c.Query("type"), 200)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	out := make([]gin.H, 0, len(items))
	for _, it := range items {
		action := ""
		if it.Type == db.InboxNotification {
			if inboxSetTGRe.MatchString(it.Text) {
				action = "settg"
			} else if inboxGrantRe.MatchString(it.Text) {
				action = "grant"
			}
		}
		out = append(out, gin.H{
			"id": it.ID.Hex(), "type": it.Type, "tg_id": strconv.FormatInt(it.TGID, 10),
			"name": it.Name, "username": it.Username, "text": it.Text, "media": it.Media,
			"read": it.Read, "time": it.UpdatedAt, "action": action,
		})
	}
	c.JSON(http.StatusOK, out)
}

func inboxRead(c *gin.Context) {
	if err := db.MarkAdminInboxRead(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func inboxReply(c *gin.Context) {
	var req struct {
		TGID string `json:"tg_id"`
		Text string `json:"text"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	id, _ := strconv.ParseInt(req.TGID, 10, 64)
	text := strings.TrimSpace(req.Text)
	if id <= 0 || text == "" || len([]rune(text)) > 4000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Message rikama kiva khup motha aahe"})
		return
	}
	if err := bot.SendTelegramDM(id, text); err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "Pathavta aala nahi: " + err.Error()})
		return
	}
	db.SaveAdminInbox(db.AdminInboxItem{Type: db.InboxReply, TGID: id, Text: text, Read: true})
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func inboxItem(c *gin.Context) *db.AdminInboxItem {
	oid, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid id"})
		return nil
	}
	it, err := db.GetAdminInboxItem(oid)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Sapadla nahi"})
		return nil
	}
	return it
}

// inboxAction — link request la approve; grant sathi panel la user_id + course_id deto.
func inboxAction(c *gin.Context) {
	it := inboxItem(c)
	if it == nil {
		return
	}
	if m := inboxSetTGRe.FindStringSubmatch(it.Text); m != nil {
		u, err := db.GetUserByMobileOrEmail(m[1])
		tgid, perr := strconv.ParseInt(m[2], 10, 64)
		if err != nil || u == nil || perr != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "User sapadla nahi"})
			return
		}
		if u.TelegramID != 0 && u.TelegramID != tgid {
			c.JSON(http.StatusConflict, gin.H{"error": "Account dusrya Telegram shi linked aahe"})
			return
		}
		if err := db.SetUserTelegramID(u.ID, tgid); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		_ = bot.SendTelegramDM(tgid, "✅ Tumcha account link zala.")
		c.JSON(http.StatusOK, gin.H{"ok": true, "linked": true})
		return
	}
	if m := inboxGrantRe.FindStringSubmatch(it.Text); m != nil {
		u, err := db.GetUserByMobileOrEmail(m[1])
		if err != nil || u == nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "User sapadla nahi"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "user_id": u.ID.Hex(), "course_id": m[2]})
		return
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": "Ya item var action nahi"})
}

// inboxFile — user ne pathavleli file/photo. Admin click karto tevhach Telegram var call.
func inboxFile(c *gin.Context) {
	it := inboxItem(c)
	if it == nil {
		return
	}
	if it.Type != db.InboxMessage || it.Media == "" || bot.Bot == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "File nahi"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Minute)
	defer cancel()
	res, err := bot.Bot.API().MessagesGetMessages(ctx, []tg.InputMessageClass{&tg.InputMessageID{ID: it.MsgID}})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	var msg *tg.Message
	if mod, ok := res.AsModified(); ok {
		for _, m := range mod.GetMessages() {
			if mm, ok := m.(*tg.Message); ok {
				if p, ok := mm.PeerID.(*tg.PeerUser); ok && p.UserID == it.TGID {
					msg = mm
				}
			}
		}
	}
	if msg == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Message Telegram var sapadla nahi (delete zala asel)"})
		return
	}
	var loc tg.InputFileLocationClass
	name := fmt.Sprintf("file_%d", it.MsgID)
	switch md := msg.Media.(type) {
	case *tg.MessageMediaDocument:
		if d, ok := md.Document.(*tg.Document); ok {
			loc = &tg.InputDocumentFileLocation{ID: d.ID, AccessHash: d.AccessHash, FileReference: d.FileReference}
			for _, a := range d.Attributes {
				if f, ok := a.(*tg.DocumentAttributeFilename); ok {
					name = f.FileName
				}
			}
		}
	case *tg.MessageMediaPhoto:
		if p, ok := md.Photo.(*tg.Photo); ok {
			size := ""
			for _, s := range p.Sizes { // lahan -> motha kramane yetat
				switch v := s.(type) {
				case *tg.PhotoSize:
					size = v.Type
				case *tg.PhotoSizeProgressive:
					size = v.Type
				}
			}
			loc = &tg.InputPhotoFileLocation{ID: p.ID, AccessHash: p.AccessHash, FileReference: p.FileReference, ThumbSize: size}
			name += ".jpg"
		}
	}
	if loc == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "He media download hot nahi"})
		return
	}
	// Nehmi attachment: user ne pathavleli HTML file panel origin var chalu naye.
	name = strings.NewReplacer(`"`, "_", "\r", "_", "\n", "_", "/", "_", `\`, "_").Replace(name)
	c.Header("Content-Disposition", `attachment; filename="`+name+`"`)
	c.Header("Content-Type", "application/octet-stream")
	c.Header("X-Content-Type-Options", "nosniff")
	if _, err := downloader.NewDownloader().Download(bot.Bot.API(), loc).Stream(ctx, c.Writer); err != nil {
		c.Status(http.StatusBadGateway)
	}
}
