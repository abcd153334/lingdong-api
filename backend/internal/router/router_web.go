package router

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/controller"
	"lingdong-api/internal/middleware"
)

// mountWeb 注册同源 Web 的 Cookie 会话桥端点。
//
// 不注册任何 OAuth 授权页、授权码或登出顶层跳转：独立 Web 的登录/注册/MFA/找回
// 全部在应用内弹窗完成，跨域登录直接由 `/api/user/login` 的 web 模式下发 lda_。
func mountWeb(r *gin.Engine) {
	r.POST("/api/session/bridge",
		middleware.Audit(), middleware.RateLimitN(120, "web_session"),
		middleware.SameOriginCSRF(), controller.WebSession)
	r.POST("/api/session/bridge/logout",
		middleware.Audit(), middleware.RateLimitN(60, "web_session_logout"),
		middleware.SameOriginCSRF(), controller.WebSessionLogout)
}
