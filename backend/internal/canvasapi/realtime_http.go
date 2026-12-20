package canvasapi

import (
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/realtime"
	"lingdong-api/internal/pkg/response"
)

// IssueRealtimeTicket POST /api/canvas/realtime/ticket（桌面面同路径前缀）
//
// 返回 60s 一次性 WS 票据；WS 升级时通过 Sec-WebSocket-Protocol 提交，不进 URL 日志。
func IssueRealtimeTicket(c *gin.Context) {
	uid := c.GetUint64("user_id")
	kind := "web"
	if strings.Contains(c.Request.URL.Path, "/canvas-desktop/") {
		kind = "desktop"
	}
	resp, err := realtime.DefaultHub().IssueTicket(uid, c.GetHeader("Origin"), kind)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, resp)
}
