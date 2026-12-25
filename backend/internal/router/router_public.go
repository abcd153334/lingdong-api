// Package router 注册 HTTP 路由分组（step-00 §6.1）。
package router

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/appregistry"
	"lingdong-api/internal/canvasapi"
	"lingdong-api/internal/conf"
	"lingdong-api/internal/controller"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/pkg/metrics"
	_ "lingdong-api/internal/relay/adapters" // 注册内置渠道适配器（openai 等）
)

func mountPublic(r *gin.Engine, api *gin.RouterGroup) {
	// 健康检查（公开）
	r.GET("/api/health", controller.Health)

	// 长等待探针（公开但**口令保护**，未配 LD_DIAG_HOLD_TOKEN 时返回 404）。
	//
	// 刻意放在 /api 组之外：组上的 RateLimit 是按 IP 60rpm，
	// 而排查超时阶梯时往往是同一个人反复量多次，被限流会污染结论。
	r.GET("/api/diag/hold", controller.HoldProbe)

	// 同步产物的能力 URL（GET/HEAD /v1/media/{token}）：**必须挂在 v1 组之外**。
	//
	// <img src> / <video src> 带不了 Authorization，挂进 v1 组会被 TokenAuth 直接 401，
	// 表现就是「接口返回了图片地址，浏览器一加载全是 401」。
	// 凭证就是 token 本身（HMAC 签名 + 时效，见 pkg/mediaurl），
	// 限流在 handler 内单独做——组上的 RateLimit 在这里也不生效。
	//
	// 注册在 NoRoute 的 /v1/ 前缀兜底之前不会冲突：Gin 静态路由优先于 NoRoute。
	//
	// 用 Any 而不是 GET+HEAD：只注册 GET/HEAD 时，一个 POST /v1/media/.. 会掉进
	// NoRoute 的 /v1/ 兜底（被当成网关端点解析），返回的是「端点不存在」这种误导性答复。
	// 方法判定交给 handler，才能给出准确的 405 + Allow。
	r.Any("/v1/media/:token", controller.MediaProxy)

	// 图标图片（GET/HEAD /api/icons/b/{key} 内置、/api/icons/u/{id} 上传）。
	//
	// 必须挂在 /api 组**之外**，理由与 /v1/media 完全一致：<img src> 带不了凭证，
	// 组上的 RateLimit 是 60rpm/IP，而门户首屏一次就要 30+ 张图 ——
	// 挂进组里等于"看两遍模型广场就被限流"，表现是图标时有时无。
	// 限流在 handler 内单独做（/f 直链同一套 allowBucket）。
	//
	// 内置图标的字节编译进二进制（assets/brandicon），上传的走对象存储；
	// 两者都发一年 max-age + 内容指纹 ETag，内容永不变化（见 controller/icon.go）。
	r.GET("/api/icons/b/:key", controller.BrandIconAsset)
	r.HEAD("/api/icons/b/:key", controller.BrandIconAsset)
	r.GET("/api/icons/u/:id", controller.UploadIconAsset)
	r.HEAD("/api/icons/u/:id", controller.UploadIconAsset)

	// 应用公开面（品牌 / 文档 / 公告 / 广告 / 版本）：终端在用户登录**之前**就要展示品牌与
	// "检查更新"，纯 API 节点也必须提供。
	//
	// 为什么挂在 /api 组**之外**：组上的 RateLimit 是 60rpm/IP，而 NAT 后的终端
	// 集群会在开机高峰同时打进来 —— 与上面 /api/icons、/v1/media 是同一个理由。
	// 每条各挂独立桶：RateLimitN 的键里含 bucket 名，同名会共享计数。
	//
	// 缓存时长按资源定（品牌/文档 60s / 公告 30s / 广告 30s / 版本 300s），这也正是它们没有合成
	// 一条聚合接口的原因：合起来就只能取最严的那个（no-store）。
	//
	// Audit 是组级中间件，移出 /api 后必须显式挂，否则这几条请求没有 request_id。
	// PublicNoStore 必须排在 RateLimitN 之前：429 由中间件直接写出，handler 盖不到。
	// ScopeGuard 让契约成为**运行时**约束：AuthOpen 写错时请求立刻 403，
	// 而不是只等离线门禁在 CI 里红。
	pubApp := r.Group("/api/apps")
	pubApp.Use(middleware.Audit(), middleware.PublicNoStore(), middleware.ScopeGuard())
	// HEAD 必须与 GET 成对注册：gin 默认只按方法精确匹配，漏注册就落到 NoRoute
	// 变 404 且不带 no-store —— 而 CDN/监控探活用 `curl -I` 是常态，会把"接口正常"
	// 探成"接口不存在"。成对注册写进同一段循环，加端点时不可能只加一半。
	//
	// 额度与缓存时长全部来自 apicontract 的 PublicPolicy（同一个 key 驱动限流、
	// Cache-Control 与文档），这里不出现任何数字。
	for _, p := range []struct {
		path string
		key  string
		h    gin.HandlerFunc
	}{
		{"/:slug/profile", "apps.profile", controller.AppProfilePublic},
		{"/:slug/docs", "apps.docs", controller.AppDocsPublic},
		{"/:slug/notices", "apps.notices", controller.AppNoticesPublic},
		{"/:slug/ads", "apps.ads", controller.AppAdsPublic},
		{"/:slug/release", "apps.release", controller.AppReleasePublic},
	} {
		pubApp.GET(p.path, middleware.RateLimitPublic(p.key), p.h)
		pubApp.HEAD(p.path, middleware.RateLimitPublic(p.key), p.h)
	}
	// 应用包的公开面：模块自己声明路由与限流桶。
	// 放在核心公开面之后，静态段优先，不会互相抢占。
	for _, m := range appregistry.Modules() {
		m.RegisterPublic(pubApp)
	}
	// 内置技能/智能体的公开只读投影（不含用户安装/覆盖/自建数据）。
	canvasapi.RegisterPublic(pubApp)

	// 应用模块的用户面（作品分享等）：必须与公开面分开挂。
	//
	// 公开面组上先挂了 ScopeGuard，而 Guard 的判据是「鉴权中间件已经写入 user_id」；
	// 用户路由若留在公开组，请求会在鉴权之前被 Guard 判 401 ——
	// 表现就是「明明已登录，点分享却弹登录窗」。这里把鉴权固定放在 Guard 之前。
	userAppRead := r.Group("/api/apps",
		middleware.Audit(), middleware.PublicNoStore(),
		middleware.RateLimitN(120, "user_auth"), middleware.UserTokenOrCookieAuth(),
		middleware.RateLimitN(120, "works_ro"), middleware.ScopeGuard())
	userAppWrite := r.Group("/api/apps",
		middleware.Audit(), middleware.PublicNoStore(),
		middleware.RateLimitN(120, "user_auth"), middleware.SessionTokenOrCookieAuth(),
		// Cookie 会话的写请求必须过 CSRF；Bearer 面（桌面/脚本）不受影响。
		middleware.CSRFForCookie(),
		middleware.RateLimitN(30, "works_write"), middleware.ScopeGuard())
	for _, m := range appregistry.Modules() {
		m.RegisterUserRead(userAppRead)
		m.RegisterUserWrite(userAppWrite)
	}

	// Prometheus 指标（B7）：`LD_METRICS_HTTP=1` **且** 配置了 `LD_METRICS_TOKEN` 才挂载。
	//
	// 为什么必须成对配置：/metrics 会把端点清单、渠道 id、失败率这些内部拓扑一次性交出去，
	// 在没做网络隔离的部署上等于挂在公网。只开开关不配口令的部署曾被当成「默认安全」，
	// 现在这种部署就是 404 —— 不告诉扫描器「这里有个被禁用的指标口」。
	// 抓取端带 `X-Metrics-Token` 头；口令不匹配也回 404（403 等于确认端点存在）。
	if cfg := conf.EnvConfig(); cfg.MetricsHTTP && cfg.MetricsToken != "" {
		registerInflightGauge()
		r.GET("/metrics", metricsTokenAuth(cfg.MetricsToken), gin.WrapH(metrics.Handler()))
	}

	// 认证入口（公开，不需要会话）。
	//
	// 这里刻意**不再有** /portal/register、/portal/login、/portal/password/reset
	// 的旧路径：留着别名就是两套入口、两套测试、两套文档，迟早漂移。
	// 无存量用户，直接下线。
	//
	// CSRFPublic 只校验来源（Origin/Referer），没有双提交令牌 —— 这些端点还没有会话。
	// 但它必须存在：针对登录接口的 CSRF（把受害者登进攻击者账号）不需要读响应就能完成。
	auth := api.Group("/portal/auth")
	auth.GET("/captcha", controller.Captcha)
	// 门户端关闭时这两条注册入口一并关闭（PortalOpen）。**只挂门户这两条**：
	// /api/user/register* 是对外 API 面，注册真假只看 auth_register.mode。
	auth.POST("/register", middleware.CSRFPublic(), middleware.PortalOpen(), controller.Register)
	auth.POST("/register/contact-code", middleware.CSRFPublic(), middleware.PortalOpen(), controller.RegisterContactCode)
	auth.POST("/login", middleware.CSRFPublic(), controller.Login)
	// 登录第二步（2FA）。与第一步同样在公开组：此时还没有会话，
	// 唯一的凭证是挑战令牌（一次性、绑 IP、5 次试错上限）。
	auth.POST("/login/mfa", middleware.CSRFPublic(), controller.LoginMFA)
	auth.POST("/password/reset/contact-code", middleware.CSRFPublic(), controller.ResetContactCode)
	auth.POST("/password/reset/verify", middleware.CSRFPublic(), controller.ResetVerify)
	auth.POST("/password/reset", middleware.CSRFPublic(), controller.ResetPassword)

	// 接入能力探测（公开）：注册准入、联系方式验证策略、可用渠道、验证码策略。
	//
	// 单独一组而不是塞进 /api/portal：门户配置同时下发品牌/公告/站点正文，
	// 那是渲染契约；接入方要的是"我该按什么流程引导用户"。两组各自演进，
	// 加一个门户文案不会看起来像接口变了。
	authMeta := api.Group("/auth", middleware.Audit(),
		middleware.RateLimitN(60, "user_open"), middleware.ScopeGuard())
	authMeta.GET("/capabilities", controller.AuthCapabilities)

	// 公开定价目录（模型广场 / 价目表单一真相源，v2.0 §4.3.8）
	api.GET("/pricing", controller.Pricing)
	// 模型对外契约（唯一真相源）：公开目录 + 单模型 + 变更信号。
	api.GET("/model-contracts", controller.ModelContracts)
	api.GET("/model-contracts/models/:model", controller.ModelContractByModel)
	api.GET("/model-contracts/stream", controller.ModelContractStream)

	// 对外 API 文档站（公开，无需登录）。
	//
	// 为什么不做成「登录后才能看」：开发者选型的第一步就是读文档，
	// 要求先注册再读等于把接入门槛提前。文档里也不含任何账户级数据。
	//
	// 组 key 与说明页 slug 都走 path param（`/groups/:key`、`/guides/:slug`）：
	// 它们由我们生成、只含 `[a-z0-9.-]`，不存在模型 id 那种 `gpt-image-2.5` 的
	// 「点号被当成扩展名」「斜杠被当成新段」问题。端点本身仍然用 query
	// （`?k=`：Kind 含 `/`，走 path 就得再造一张 slug 映射表）。
	// 文档站：目录 → 节点 → 接口页（一页一接口，没有 Tab 分组）。
	//
	// 只有三条：多一条"按组/按协议/按端点 slug"的旁路，就会出现两套文档身份
	//（v6 的 `/groups/:key` 与 `/endpoints/:slug` 就是这么长出来的）。
	api.GET("/docs/tree", controller.DocsTree)
	api.GET("/docs/nodes/:key", controller.DocsNodeV7)
	api.GET("/docs/nodes/:key/endpoints/:ep", controller.DocsEndpointV7)
	// 单篇 Markdown：页面上的「复制 / 下载」都打它（与全站导出一套 writer）。
	// 放在接口路由的**子路径**下，不新增独立的文档身份。
	api.GET("/docs/nodes/:key/endpoints/:ep/markdown", controller.DocsEndpointMarkdown)
	// 全量 Markdown：同一份投影的另一出口（贴进工单/知识库/邮件）。
	api.GET("/docs/markdown", controller.DocsMarkdown)

	// 公开门户配置（站点品牌 / 调用地址 / 站点内容 / 注册开关，S10）
	api.GET("/portal/config", controller.PortalConfig)

	// 供应商分组（门户模型广场筛选用；与 /api/pricing 的 vendor 字段配套，公开只读）
	api.GET("/portal/vendors", controller.PortalVendors)

	// 支付异步回调（公开；验签 + payment_dedup 幂等）。
	//
	// **刻意不挂 api 组**：api 组挂了 RateLimit（60rpm/IP），而支付回调的源 IP 是共享出口，
	// 超限时返回的是 JSON 429，网关只判断 body 是否等于 success → 当失败重试 → 重试风暴。
	// Audit 保留：它只注入 request_id 并打一行日志，不写审计表，对回调排障有用。
	// **GET 与 POST 都要注册**：易支付系（彩虹/聚合等）的异步通知就是 GET，参数挂在 query 上；
	// 只注册 POST 时 Gin 的 NoRoute 返回 404，网关视为「地址不可用」重试至放弃。
	// controller.readNotify 已把 query 合并进 params（body 优先），两种方法共用同一处理链。
	r.POST("/api/pay/:channel/notify", middleware.Audit(), middleware.RateLimitNotify(), controller.PayNotifyChannel)
	r.GET("/api/pay/:channel/notify", middleware.Audit(), middleware.RateLimitNotify(), controller.PayNotifyChannel)
	// 易支付老地址（过渡）：没有渠道参数，只能先查订单再验签。新配置一律用上面带渠道的地址。
	r.POST("/api/pay/notify", middleware.Audit(), middleware.RateLimitNotify(), controller.PayNotifyLegacy)
	r.GET("/api/pay/notify", middleware.Audit(), middleware.RateLimitNotify(), controller.PayNotifyLegacy)

}
