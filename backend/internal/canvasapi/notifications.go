package canvasapi

import (
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/events"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// listNotifications GET /api/canvas/notifications
func listNotifications(c *gin.Context) {
	uid := c.GetUint64("user_id")
	var rows []model.UserNotification
	if err := db.DB.Where("user_id = ?", uid).Order("created_at DESC").Limit(100).Find(&rows).Error; err != nil {
		failErr(c, err)
		return
	}
	items := make([]map[string]any, 0, len(rows))
	for i := range rows {
		items = append(items, events.NotificationView(&rows[i]))
	}
	var unread int64
	_ = db.DB.Model(&model.UserNotification{}).Where("user_id = ? AND read_at IS NULL", uid).Count(&unread).Error
	response.OK(c, gin.H{"items": items, "unread": unread})
}

// readNotification POST /api/canvas/notifications/:id/read
func readNotification(c *gin.Context) {
	uid := c.GetUint64("user_id")
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	now := time.Now()
	if err := db.DB.Model(&model.UserNotification{}).
		Where("id = ? AND user_id = ? AND read_at IS NULL", id, uid).
		Updates(map[string]any{"read_at": now}).Error; err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true})
}

// readAllNotifications POST /api/canvas/notifications/read-all
func readAllNotifications(c *gin.Context) {
	uid := c.GetUint64("user_id")
	now := time.Now()
	res := db.DB.Model(&model.UserNotification{}).
		Where("user_id = ? AND read_at IS NULL", uid).
		Updates(map[string]any{"read_at": now})
	if res.Error != nil {
		failErr(c, res.Error)
		return
	}
	response.OK(c, gin.H{"ok": true, "updated": res.RowsAffected})
}
