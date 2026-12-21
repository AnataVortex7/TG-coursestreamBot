package routes

import (
	"net/http"
	"strings"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/commands"
	"EverythingSuckz/fsb/internal/db"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Admin Panel Inbox (students che messages + bot updates) ani Telegram Admin Mode OFF button.
func registerAdminInboxAPI(api *gin.RouterGroup) {
	api.GET("/inbox/unread", inboxUnread)
	api.GET("/inbox", inboxList)
	api.POST("/inbox/read-all", inboxReadAll)
	api.POST("/inbox/:id/read", inboxRead)
	api.POST("/inbox/:id/reply", inboxReply)
	api.DELETE("/inbox/:id", inboxDelete)
	api.GET("/tgmode", tgModeGet)
	api.POST("/tgmode/off", tgModeOff)
}

func inboxList(c *gin.Context) {
	kind := c.Query("kind")
	if kind != "" && kind != "message" && kind != "notification" {
		kind = ""
	}
	items, err := db.InboxList(kind, 200)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	m, n := db.InboxUnread()
	c.JSON(http.StatusOK, gin.H{"items": items, "unread_messages": m, "unread_notifications": n})
}

func inboxReadAll(c *gin.Context) {
	db.InboxMarkAllRead(c.Query("kind"))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func inboxRead(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid id"})
		return
	}
	db.InboxMarkRead(id)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func inboxDelete(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid id"})
		return
	}
	db.InboxDelete(id)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func inboxReply(c *gin.Context) {
	id, err := primitive.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid id"})
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Text) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Reply text dya"})
		return
	}
	it, err := db.InboxGet(id)
	if err != nil || it == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Message sapadla nahi"})
		return
	}
	if it.Kind != "message" || it.TGID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Ya item la reply deta yet nahi"})
		return
	}
	if err := commands.WebSendTelegramText(it.TGID, req.Text); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	db.InboxAddReply(id, strings.TrimSpace(req.Text))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// GET /api/admin/tgmode — Telegram admin mode status
func tgModeGet(c *gin.Context) {
	active := []int64{}
	if config.ValueOf.AdminPassword != "" {
		active = config.ActiveAdminIDs()
	}
	c.JSON(http.StatusOK, gin.H{
		"password_mode": config.ValueOf.AdminPassword != "",
		"active_ids":    active,
	})
}

// POST /api/admin/tgmode/off — saglya password-admin sessions band
func tgModeOff(c *gin.Context) {
	ids := config.RevokeAllPasswordAdmins()
	for _, id := range ids {
		db.DeleteAdminGrant(id)
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "turned_off": len(ids)})
}

// GET /api/admin/inbox/unread — halka (badge sathi) count; list load karat nahi
func inboxUnread(c *gin.Context) {
	m, n := db.InboxUnread()
	c.JSON(http.StatusOK, gin.H{"unread_messages": m, "unread_notifications": n})
}
