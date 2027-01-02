package controller

import (
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/middleware"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/webmedia"
)

const (
	mediaTicketHintDefaultSeconds = 600
	mediaTicketHintMaxSeconds     = 600
)

// mediaTicketRefreshHintSeconds 返回给旧客户端的刷新提示秒数：能力本身不随时间失效，
// 这里取会话剩余秒数并 clamp 到 [1,600]，避免旧客户端定时器溢出或临近过期时高频轮询。
func mediaTicketRefreshHintSeconds(c *gin.Context) int {
	if v, ok := c.Get("session_expires_at"); ok {
		if t, ok := v.(time.Time); ok && !t.IsZero() {
			remaining := int(time.Until(t).Seconds())
			if remaining < 1 {
				return 1
			}
			if remaining > mediaTicketHintMaxSeconds {
				return mediaTicketHintMaxSeconds
			}
			return remaining
		}
	}
	return mediaTicketHintDefaultSeconds
}

// UserMediaTicket POST /api/user/media-ticket（仅会话票）。
// 返回当前会话的媒体能力 mt（会话内恒定，随会话撤销/过期失效）；
// 验签与 ACL 仍由媒体端点执行，expires_in 仅作旧客户端刷新提示。
func UserMediaTicket(c *gin.Context) {
	uid := c.GetUint64("user_id")
	sid := middleware.SessionID(c)
	ticket, err := webmedia.Capability(uid, sid)
	if err != nil {
		response.FailDef(c, errs.AuthUnavailable)
		return
	}
	c.Header("Cache-Control", "no-store")
	response.OK(c, gin.H{"media_ticket": ticket, "expires_in": mediaTicketRefreshHintSeconds(c)})
}
