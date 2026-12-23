package router

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/canvasapi"
	"lingdong-api/internal/controller"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/relay"
)

// mountWeb 注册独立 Web 应用的 Bearer-only 会话镜像面与 OAuth 端点。
//
// 与 Cookie 门户 `/api/portal/*` 的 handler/service 完全复用，但凭证面严格分开：
// 这里只认 `lda_` Web 访问令牌（以及 GET/HEAD 媒体路径的短时效 `mt` 票据），
// 永不读取 Cookie，因此不挂 CSRF；桌面/第三方 API 面保持原样。
func mountWeb(r *gin.Engine) {
	r.GET("/api/oauth/authorize", middleware.RateLimitN(120, "oauth_authorize"), controller.OAuthAuthorize)
	r.POST("/api/oauth/token", middleware.Audit(), middleware.RateLimitN(60, "oauth_token"), controller.OAuthToken)

	oauth := r.Group("/api/oauth", middleware.Audit(), middleware.WebTokenAuth())
	oauth.POST("/logout", controller.OAuthLogout)
	oauth.POST("/media-ticket", controller.OAuthMediaTicket)

	// 公开门户配置：Web 登录前需要币种/站点配置；无需身份。
	webPublic := r.Group("/api/web", middleware.Audit(), middleware.RateLimitN(120, "web_public"))
	webPublic.GET("/config", controller.PortalConfig)

	web := r.Group("/api/web",
		middleware.Audit(),
		middleware.WebTokenAuth(),
		middleware.RateLimitN(3000, "web_portal"),
	)
	web.GET("/me", controller.Me)
	web.GET("/group-progress", controller.PortalGroupProgress)
	web.GET("/storage/usage", controller.LongTermFileUsage)
	web.POST("/me/avatar", middleware.RateLimitN(10, "web_avatar"), controller.AvatarUpload)
	web.DELETE("/me/avatar", middleware.RateLimitN(10, "web_avatar"), controller.AvatarDelete)

	// 认证与账号安全（原 /api/portal/auth/* 的 Bearer 镜像；登录/注册/找回走 API 域认证页 OAuth）。
	web.GET("/auth/sessions", controller.ListSessions)
	web.POST("/auth/sessions/revoke-all", controller.RevokeAllSessions)
	web.POST("/auth/sessions/:id/revoke", controller.RevokeSession)
	web.POST("/auth/password/change", controller.ChangePassword)
	web.GET("/auth/mfa/status", controller.MFAStatus)
	web.POST("/auth/mfa/setup", controller.MFASetup)
	web.POST("/auth/mfa/enable", controller.MFAEnable)
	web.POST("/auth/mfa/disable", controller.MFADisable)
	web.POST("/auth/mfa/backup-codes/regenerate", controller.MFABackupCodesRegenerate)
	web.POST("/auth/contact/code", middleware.RateLimitN(10, "web_contact"), controller.ContactCode)
	web.POST("/auth/contact/bind", middleware.RateLimitN(10, "web_contact"), controller.ContactBind)

	// 概览 / 用量 / 调用记录
	web.GET("/overview", controller.PortalOverview)
	web.GET("/usage", relay.PortalUsage)
	web.GET("/usage/export", middleware.RateLimitN(2, "web_export"), relay.PortalUsageExport)
	web.GET("/usage/summary", relay.PortalUsageSummary)
	web.GET("/usage/:id", relay.PortalUsageDetail)
	web.GET("/usage/:id/media/:index", controller.PortalUsageMedia)
	web.GET("/projects/:pid/usage", relay.PortalProjectUsage)
	web.GET("/defaults", controller.PortalDefaults)
	web.GET("/content/about", controller.PortalContentAbout)
	web.GET("/content/agreement", controller.PortalContentAgreement)
	web.GET("/announcements", controller.PortalAnnouncements)
	web.POST("/announcements/read", controller.PortalAnnouncementsRead)

	// 异步任务 / 文件
	web.GET("/tasks", controller.PortalTaskList)
	web.GET("/tasks/:id", controller.PortalTaskGet)
	web.GET("/tasks/:id/contents/:index", controller.PortalTaskContentAt)
	web.POST("/tasks/:id/cancel", controller.PortalTaskCancel)
	web.GET("/files", controller.PortalFileList)
	web.POST("/files", controller.PortalFileUpload)
	web.GET("/files/config", controller.PortalFileConfig)
	web.DELETE("/files/:id", controller.PortalFileDelete)

	// 钱包 / 兑换 / 邀请
	web.GET("/packages", controller.PortalPackages)
	web.GET("/orders", controller.PortalOrderList)
	web.POST("/orders", middleware.RateLimitN(20, "web_order"), controller.UserCreateOrder)
	web.GET("/orders/:id", controller.UserOrderGet)
	web.POST("/orders/:id/continue", controller.PortalOrderContinue)
	web.POST("/orders/:id/pay", controller.PortalOrderRetryPay)
	web.POST("/orders/:id/verify", controller.PortalOrderVerify)
	web.GET("/orders/:id/qrcode", controller.PortalOrderQRCode)
	web.POST("/topup", controller.PortalTopup)
	web.POST("/redeem", middleware.RateLimitN(20, "web_redeem"), controller.PortalRedeem)
	web.GET("/redeems", controller.UserRedeemList)
	web.GET("/transactions", controller.PortalTransactionList)
	web.GET("/aff", controller.PortalAff)
	web.POST("/aff/transfer", controller.PortalAffTransfer)
	web.GET("/aff/records", controller.PortalAffRecords)

	// API KEY / 托管密钥
	web.GET("/keys", controller.ListKeys)
	web.POST("/keys", controller.CreateKey)
	web.PUT("/keys/:id", controller.UpdateKey)
	web.PATCH("/keys/:id/status", controller.UpdateKeyStatus)
	web.POST("/keys/:id/reset", controller.ResetKey)
	web.GET("/keys/:id/plaintext", controller.RevealKey)
	web.DELETE("/keys/:id", controller.DeleteKey)
	web.GET("/apps", controller.UserAppList)
	web.POST("/apps/:slug/hosted-key", middleware.RateLimitN(5, "web_app_issue"), controller.UserHostedKeyIssue)
	web.GET("/apps/:slug/local-models", controller.UserAppLocalModels)

	// 顶部 LLM 对话（原 /api/chat/* 的 Bearer 镜像）
	chat := r.Group("/api/web/chat",
		middleware.Audit(),
		middleware.WebTokenAuth(),
		middleware.RateLimitN(120, "web_chat"),
	)
	canvasapi.RegisterUserChat(chat)
}
