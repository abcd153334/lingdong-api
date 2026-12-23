package controller

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/middleware"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/webmedia"
)

// UserMediaTicket POST /api/user/media-ticket（仅会话票）。
// 为 Web 端 DOM 媒体签发短时效 mt 票据；验签与 ACL 仍由媒体端点执行。
func UserMediaTicket(c *gin.Context) {
	uid := c.GetUint64("user_id")
	sid := middleware.SessionID(c)
	ticket, err := webmedia.Issue(uid, sid, webmedia.DefaultTTL)
	if err != nil {
		response.FailDef(c, errs.AuthUnavailable)
		return
	}
	c.Header("Cache-Control", "no-store")
	response.OK(c, gin.H{"media_ticket": ticket, "expires_in": int(webmedia.DefaultTTL.Seconds())})
}
