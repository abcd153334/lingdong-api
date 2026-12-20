// Package router 注册 HTTP 路由分组（step-00 §6.1）。
package router

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/controller"
	"lingdong-api/internal/middleware"
	_ "lingdong-api/internal/relay/adapters" // 注册内置渠道适配器（openai 等）
)

func mountPortal(api, portal *gin.RouterGroup) {
	// 门户端点（会话 Cookie + CSRF 双提交）
	//
	// **CSRF 必须挂在组上，不能一个个端点补**：凭证改成 Cookie 之后，浏览器
	// 会自动把会话票带上任何跨站请求。`portal` 组上挂着一整批写端点（充值、
	// 兑换、建 KEY、删 KEY、转移返利…），其中绝大多数注册在 `mountUserAPI`
	// 的 portal 段而不是本函数（本函数只有头像与 `/portal/auth/*`）——
	// 逐个端点补 CSRF 必然漏，漏一个就是一条可被第三方页面触发的资金操作。
	// CSRF() 内部对 GET/HEAD/OPTIONS 直接放行，所以整组挂不影响读端点。
	portal.GET("/me", controller.Me)
	// 累充进度：只有存在参与自动升级的分组时返回有效数据；
	// 关闭时前端按 /portal/config 的 group_upgrade_enabled 根本不渲染、也不请求。
	portal.GET("/group-progress", controller.PortalGroupProgress)
	// 长期存储配额与用量（浏览器面）：与开放面 GET /api/user/storage/usage 同 service，
	// 只把凭证从 Bearer 换成会话 Cookie。
	portal.GET("/storage/usage", controller.LongTermFileUsage)
	// 头像（浏览器面）：不落对象存储，编码成 data URL 直接写 users.avatar。
	// 实现在 controller.avatarApply/avatarClear —— 与开放面 /api/user/me/avatar
	// 共用同一份（同一动作的两个凭证面，校验与响应形状必须一致）。
	portal.POST("/me/avatar", controller.AvatarUpload)
	portal.DELETE("/me/avatar", controller.AvatarDelete)

	// 已登录后的认证操作（会话 + CSRF 双提交）。
	//
	// 与上面公开的 auth 组同前缀、不同子路径：gin 按具体 (method, path) 存
	// handler 链，两组互不影响。分开声明是为了让「哪些要登录」一眼可见。
	// 登出不依赖双提交令牌：ld_csrf 丢失（Cookie 被清/会话过期）时同源请求仍要能退出并清 Cookie；
	// 跨站请求由 CSRFPublic 的 Origin/Sec-Fetch-Site 校验拒绝。
	authLogout := api.Group("/portal/auth", middleware.UserAuth(), middleware.CSRFPublic())
	authLogout.POST("/logout", controller.Logout)

	authSelf := api.Group("/portal/auth", middleware.UserAuth(), middleware.CSRF())
	authSelf.GET("/sessions", controller.ListSessions)
	authSelf.POST("/sessions/revoke-all", controller.RevokeAllSessions)
	authSelf.POST("/sessions/:id/revoke", controller.RevokeSession)
	authSelf.POST("/password/change", controller.ChangePassword)

	// 二次验证（TOTP）：绑定 / 开启 / 关闭 / 重生成备份码。
	// status|setup|enable 三条在「强制管理员绑定」时被放行（middleware.mfaExemptPath），
	// 其余的 disable / regenerate 必须先有会话 + 有效第二因素，不可能是逃生通道。
	authSelf.GET("/mfa/status", controller.MFAStatus)
	authSelf.POST("/mfa/setup", controller.MFASetup)
	authSelf.POST("/mfa/enable", controller.MFAEnable)
	authSelf.POST("/mfa/disable", controller.MFADisable)
	authSelf.POST("/mfa/backup-codes/regenerate", controller.MFABackupCodesRegenerate)
	authSelf.POST("/contact/code", controller.ContactCode)
	authSelf.POST("/contact/bind", controller.ContactBind)

	// ---- 对外开放用户 API（/api/user/*）----
	//
	// 与 /api/portal/* 的分工：**同一套 service，不同的凭证面**。
	// 门户给浏览器（HttpOnly Cookie + CSRF），这里给脚本/移动端/第三方服务
	// （`Authorization: Bearer`，不读 Cookie，因此也不需要 CSRF）。
	//
	// 三条硬规则（改这里之前先读，任一条破了都是安全问题）：
	//   1. 本组**永远不读 Cookie**。读了就必须挂 CSRF，而"按凭证来源决定挂不挂 CSRF"
	//      是运行期分支，写反了就是 CSRF 绕过，且功能上完全看不出来。
	//   2. 写操作与密钥管理只挂 SessionTokenAuth：API KEY 是长期有效、常被贴进
	//      代码和配置的凭证，让它能改密码或签发新 KEY = 一次泄露永久接管。
	//   3. 任何一条端点都不许下发 Cookie（登录只回 token），否则浏览器里会出现
	//      "一个没有 CSRF 校验的会话"。
	// **必须挂在根路由，不能挂 api 组**：api 组上的 RateLimit() 按
	// 「IP + FullPath」每分钟 60 次计数，而这里的调用方是第三方应用后端 ——
	// 一个出口 IP 后面是几百个终端用户，第一个用户就能把它打满，全链路 429。
	// 提高 rate_limit_defaults.rpm 是错的方向：那会同时放宽
	// /api/portal/auth/login，等于把密码爆破的闸门一起抬起来。
	//
	// 移到根路由后 Audit() 必须显式补回来：它负责注入 request_id，
}
