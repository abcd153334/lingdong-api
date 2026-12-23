// Package router 注册 HTTP 路由分组（step-00 §6.1）。
package router

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/canvasapi"
	"lingdong-api/internal/controller"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/relay"
	_ "lingdong-api/internal/relay/adapters" // 注册内置渠道适配器（openai 等）
)

func mountUserAPI(r *gin.Engine, portal *gin.RouterGroup) {
	// 下游日志与错误追踪（以及排障时对同一次请求的串联）全靠它。
	//
	// 四层限流的分工（都是固定窗口，Redis 不可用时 fail-open 放行）：
	//   user_reg / user_login / user_verify  按 IP —— 此时还没有身份
	//   user_auth  按 IP，挂在鉴权之前 —— 挡无效凭证扫描（401 在鉴权中间件就返回）
	//   user_ro / user_rw / user_sess  按用户 —— 读到身份之后才有意义
	userAPI := r.Group("/api/user", middleware.Audit())

	// ⓪ 公开读入口：图形验证码。独立分桶（60/IP）而不放进 userReg：
	// 注册/登录前都要先取图，10 次/分钟的 user_reg 桶会被手动刷新打爆。
	// portal 侧同端点（/api/portal/auth/captcha）无独立桶、走 /api 组 60rpm。
	userOpen := userAPI.Group("", middleware.RateLimitN(60, "user_open"), middleware.ScopeGuard())
	userOpen.GET("/captcha", controller.Captcha)

	// ① 无凭证入口。按 IP 严格分桶，但**不能一刀切到 10**：
	// 应用后端代理多用户登录时出口 IP 唯一，10 次/分钟会让第 11 个用户登不进来。
	// 因此把"会产生账号或发码"的动作与"纯校验"分开，前者最严。
	userReg := userAPI.Group("", middleware.RateLimitN(10, "user_reg"), middleware.ScopeGuard())
	userReg.POST("/register", controller.UserRegister)
	// 注册发码：与门户同一 handler（只读 body+IP，不依赖 Cookie）；
	// user 面无 CSRF（/api/user/* 整面不挂 CSRFPublic），发码的滥用防线是
	// 本组的 10/IP 桶 + handler 内 60s 收件人冷却。
	userReg.POST("/register/contact-code", controller.RegisterContactCode)
	// 找回密码三段式：发码 → 验码换一次性凭据 → 改密。
	// 与门户共用 handler（内部会写验证码 id 的 Cookie，但 API 客户端靠 body 传 id）。
	userReg.POST("/password/reset/contact-code", controller.ResetContactCode)

	userLogin := userAPI.Group("", middleware.RateLimitN(60, "user_login"), middleware.ScopeGuard())
	userLogin.POST("/login", controller.UserLogin)
	// 2FA 第二步：此时还没有会话，唯一凭证是一次性挑战（绑 IP、5 次上限）。
	userLogin.POST("/login/mfa", controller.UserLoginMFA)

	userVerify := userAPI.Group("", middleware.RateLimitN(10, "user_verify"), middleware.ScopeGuard())
	userVerify.POST("/password/reset/verify", controller.ResetVerify)
	userVerify.POST("/password/reset", controller.UserResetPassword)

	// ② 只读账户面：会话票或 API KEY 都可以。
	// 两层限流：先按 IP 挡无效凭证扫描，再按用户挡读面滥用。
	userRead := userAPI.Group("",
		middleware.RateLimitN(120, "user_auth"),
		middleware.UserTokenAuth(),
		middleware.RateLimitN(600, "user_ro"),
		middleware.ScopeGuard(),
	)
	userRead.GET("/self", controller.UserSelf)
	// 累充进度：门户 /api/portal/group-progress 的 Bearer 镜像。
	// 同一 handler / 同一 grouptier.BuildProgress，只换凭证面；桌面端不能读 Cookie。
	userRead.GET("/group-progress", controller.PortalGroupProgress)

	// 只读面：完整链路的"读"一半（用量 / 流水 / 套餐 / 订单 / 任务 / 文件）。
	//
	// 全部复用门户同一批 handler：它们的作用域都是 `c.GetUint64("user_id")`，
	// 既不读 Cookie 也不写 Cookie，搬过来不需要改任何业务逻辑。
	//
	// 路径与门户保持一致（`/usage/:id` 之类），但不共用分组 —— 凭证面不同，
	// 混组就必须在组上同时挂 Cookie 与 Bearer 两套鉴权，那是 CSRF 绕过的起点。
	userRead.GET("/usage", relay.PortalUsage)
	userRead.GET("/usage/summary", relay.PortalUsageSummary)
	// 导出会按用户全量扫描并生成 CSV，单独压到 2 次/分（其余读端点共享 user_ro 的 600）。
	userRead.GET("/usage/export", middleware.RateLimitN(2, "user_export"), relay.PortalUsageExport)
	userRead.GET("/usage/:id", relay.PortalUsageDetail)
	userRead.GET("/transactions", controller.PortalTransactionList)
	userRead.GET("/packages", controller.PortalPackages)
	userRead.GET("/orders", controller.PortalOrderList)
	userRead.GET("/orders/:id", controller.UserOrderGet)
	// 支付二维码：与门户同一 handler，归属校验在 order.QRCodeFor 内（user_id 双条件）。
	// 没有订单状态闸：paid 单仍可取码（渠道侧天然失效），QRRef 为空返回 mode=none。
	userRead.GET("/orders/:id/qrcode", controller.PortalOrderQRCode)
	userRead.GET("/tasks", controller.PortalTaskList)
	userRead.GET("/tasks/:id", controller.PortalTaskGet)
	// 产物取回用 ForAPI 版本：同一实现，失败体是平台信封（见 serveArtifact 注释）。
	userRead.GET("/tasks/:id/contents/:index", controller.PortalTaskContentAtForAPI)
	userRead.GET("/files", controller.PortalFileList)
	// 长期存储：按用户组分配容量与有效期，与临时 /files 完全分离。
	userRead.GET("/storage/files", controller.LongTermFileList)
	userRead.GET("/storage/files/:id", controller.LongTermFileGet)
	userRead.GET("/storage/usage", controller.LongTermFileUsage)
	// 我已接入的应用（含托管密钥元数据）。只返回**已持有托管密钥**的应用：
	// 应用清单是平台拓扑，接入方只需要知道自己那一个。
	userRead.GET("/apps", controller.UserAppList)
	// 当前用户的本地模型使用策略。桌面端登录/刷新时读取；
	// 策略的唯一来源是应用运营配置（原构建期环境变量已彻底移除）。
	userRead.GET("/apps/:slug/local-models", controller.UserAppLocalModels)
	// 实时策略流：配置或用户分组变化时推送，无需重启桌面端。
	userRead.GET("/apps/:slug/local-models/stream", controller.UserAppLocalModelsStream)

	// ③ 受限写面：会话票，或 kind='hosted' 且携带对应 scope 的托管密钥。
	//
	// 为什么单独一组而不是塞进 reader：**级别本身就是契约**。写操作与读操作的
	// 凭证边界不同，混在一组就只能把级别下沉到 handler 里判断，那时它就不再是
	// 静态声明，而是每个 handler 各自的 if。
	//
	// 三个操作的共同点：一个动钱（下单）、两个动数据（取消任务、删上传）。
	// 用户自建 KEY 一律 403 scope_denied —— 它可以被贴在任何地方。
	userWrite := userAPI.Group("",
		middleware.RateLimitN(120, "user_auth"),
		middleware.UserTokenAuth(),
		middleware.RateLimitN(120, "user_rw"),
		middleware.ScopeGuard(),
	)
	// 下单带 client_order_no 幂等号；它**不做**请求级幂等中间件，
	// 因为"回查原单"必须按订单状态分流（见 order.CreateForClient），
	// 通用幂等表存不下这套语义。
	userWrite.POST("/orders", controller.UserCreateOrder)
	// 兑换码：与门户同一 handler（作用域 c.GetUint64("user_id")），动余额，
	// 与"下单"同级归写面——自建 KEY 调用返回 403 scope_denied（刻意边界）。
	userWrite.POST("/redeem", middleware.RateLimitN(20, "redeem"), controller.PortalRedeem)
	userWrite.POST("/tasks/:id/cancel", controller.PortalTaskCancel)
	userWrite.DELETE("/files/:id", controller.PortalFileDelete)
	userWrite.POST("/storage/files", controller.LongTermFileUpload)
	userWrite.DELETE("/storage/files/:id", controller.LongTermFileDelete)

	// ④ 敏感面：只认会话票。
	userSess := userAPI.Group("",
		middleware.RateLimitN(120, "user_auth"),
		middleware.SessionTokenAuth(),
		middleware.RateLimitN(300, "user_sess"),
		middleware.ScopeGuard(),
	)
	userSess.POST("/logout", controller.UserLogout)
	userSess.POST("/password/change", controller.UserChangePassword)
	// Web/桌面控制台读接口（仅会话票）：用量概览、项目用量、上传附件策略。
	userSess.GET("/overview", controller.PortalOverview)
	userSess.GET("/projects/:pid/usage", relay.PortalProjectUsage)
	// 显式注册 GET /files/config，避免被 DELETE /files/:id 的路径树判为 405。
	userSess.GET("/files/config", controller.PortalFileConfig)
	// 媒体短时效票据：Web DOM 媒体不能带 Bearer，只能凭 mt 访问受保护媒体路径。
	userSess.POST("/media-ticket",
		middleware.RateLimitN(60, "user_media_ticket"), controller.UserMediaTicket)
	// 联系方式换绑（发码 + 绑定）。
	//
	// **只给会话票**：换绑会踢掉该用户其它设备并禁用其全部 API KEY
	// （账号接管的标准止血动作）。托管密钥代表的是"某个应用"，让它替用户改
	// 绑定邮箱/手机等于把账号接管能力交给接入方 —— 它连"用户本人是否在场"都证明不了。
	//
	// 发码单独限 10/分/用户：它背后是一条真实短信/邮件（就是钱），
	// 与"读列表"共用 300/分 太宽。
	userSess.POST("/contact/code",
		middleware.RateLimitN(10, "user_contact"), controller.ContactCode)
	userSess.POST("/contact/bind",
		middleware.RateLimitN(10, "user_contact"), controller.ContactBind)
	// 我的兑换记录（账户级账单视图，仅会话票）。
	userSess.GET("/redeems", controller.UserRedeemList)
	userSess.GET("/sessions", controller.ListSessions)
	// 头像（开放面）：与门户 /api/portal/me/avatar 同一实现（avatarApply/avatarClear），
	// 仅会话票 —— API KEY 被 SessionTokenAuth 自动拒，与 self 的 avatar_url 置空
	// 同一条 PII 边界。独立 10/分/用户桶：解码+重采样是 CPU 重操作，与"读列表"
	// 共用 300/分 太宽。
	userSess.POST("/me/avatar",
		middleware.RateLimitN(10, "user_avatar"), controller.UserAvatarUpload)
	userSess.DELETE("/me/avatar",
		middleware.RateLimitN(10, "user_avatar"), controller.UserAvatarDelete)
	// 静态段先于 :id 注册（与门户组同一顺序，避免 gin 的兄弟节点冲突）。
	userSess.POST("/sessions/revoke-all", controller.UserRevokeAllSessions)
	userSess.POST("/sessions/:id/revoke", controller.UserRevokeSession)

	// KEY 自助管理：与门户同一批 handler（作用域恒为当前 user_id）。
	// 给机器用之后，第三方服务可以「用会话票建 KEY → 只用 KEY 调 /v1」，
	// 不必把会话票塞进长期运行的配置里。
	userSess.GET("/keys", controller.ListKeys)
	userSess.POST("/keys", controller.CreateKey)
	userSess.PUT("/keys/:id", controller.UpdateKey)
	userSess.PATCH("/keys/:id/status", controller.UpdateKeyStatus)
	userSess.POST("/keys/:id/reset", controller.ResetKey)
	userSess.GET("/keys/:id/plaintext", controller.RevealKey)
	userSess.DELETE("/keys/:id", controller.DeleteKey)

	// 托管密钥签发：**只认会话票**。API KEY 能签发 API KEY 是一条自我复制链
	// （一把泄露的密钥可无限繁殖新密钥，撤销只能靠人发现）。
	// 同一 (app,user) 只允许一把，重复调用返回同一把（不返回明文）。
	// 限流 5/min/用户：slug 是管理员手填的可读串（无随机化），二值错误码
	// 还能区分"应用不存在"与"应用停用" —— 不限速时 300/min 足够把平台接入的
	// 应用清单遍历一遍。
	userSess.POST("/apps/:slug/hosted-key",
		middleware.RateLimitN(5, "user_app_issue"), controller.UserHostedKeyIssue)

	// ⑤ 自举面：只认托管密钥（凭证操作它自己）。
	//
	// 为什么不并进 userWrite（那里会话票也放行）：那等于让任意登录用户都能调
	// 自举轮换，把 allow_self_issue 这个开关整个绕过去。为什么不并进 userSess：
	// 会话票表达不了"我要操作哪一把钥"，而同一用户在不同应用下各有一把托管密钥。
	//
	// 鉴权前后各一道限流，且用**独立桶名**（RateLimitN 的键是 bucket+who+分钟，
	// 同名桶共享计数，不同阈值混用会让计数互相干扰）：
	//   user_self_auth   —— 鉴权前，who 为空 ⇒ 按 IP 计，防暴力猜钥
	//   user_self_key    —— 鉴权后，who=user_id ⇒ 按用户计，防轮换风暴
	//   user_key_health  —— 自检面独立桶，轮询不该挤掉轮换的额度
	//
	// 鉴权前那道不能设成"30"：一个应用的后端往往只有一个出口 IP，它名下所有
	// 终端用户的密钥都从这个 IP 进来。30/min 是"每 IP 30 次"而不是"每钥 30 次"，
	// 密钥一多就互相挤爆，而猜钥防护其实由 62^32 的熵与每钥 RPM 承担。
	userSelfKey := userAPI.Group("",
		middleware.RateLimitN(120, "user_self_auth"),
		middleware.HostedKeyAuth(),
		middleware.RateLimitN(10, "user_self_key"),
		middleware.ScopeGuard(),
	)
	userSelfKey.POST("/key/rotate", controller.UserKeySelfRotate)

	// 自检面：只验明文，**不判"能不能用"**（见 HostedKeyInspectAuth 的注释）。
	// 单独一组而不并进 userSelfKey：被禁/过期的钥必须能进来问"为什么"，
	// 而 HostedKeyAuth 恰好在鉴权阶段就把它们拒了。
	userSelfDiag := userAPI.Group("",
		middleware.RateLimitN(120, "user_self_auth"),
		middleware.HostedKeyInspectAuth(),
		middleware.RateLimitN(30, "user_key_health"),
		middleware.ScopeGuard(),
	)
	userSelfDiag.GET("/key/health", controller.UserKeyHealth)

	// 二次验证：绑定/开启/关闭/重生成备份码（同门户 handler）。
	// 注意：enable 会撤销该用户的其它会话（保留当前），token 客户端同样受益。
	userSess.GET("/mfa/status", controller.MFAStatus)
	userSess.POST("/mfa/setup", controller.MFASetup)
	userSess.POST("/mfa/enable", controller.MFAEnable)
	userSess.POST("/mfa/disable", controller.UserMFADisable)
	userSess.POST("/mfa/backup-codes/regenerate", controller.MFABackupCodesRegenerate)

	// 顶部 LLM 对话（用户级、非项目作用域；仅会话票，不读 Cookie）。
	userChat := userAPI.Group("/chat",
		middleware.RateLimitN(120, "user_chat"),
		middleware.SessionTokenAuth(),
		middleware.ScopeGuard(),
	)
	canvasapi.RegisterUserChat(userChat)

	portal.GET("/usage", relay.PortalUsage)
	// 门户调用记录导出（S17）：作用域恒为当前 JWT 用户
	portal.GET("/usage/export", relay.PortalUsageExport)
	// 门户调用汇总（设计 §4.3.7 L468）：按模型聚合，作用域恒为当前 JWT 用户
	portal.GET("/usage/summary", relay.PortalUsageSummary)
	portal.GET("/usage/:id", relay.PortalUsageDetail)
	// 项目级用量统计（只读）：作用域恒为当前 JWT 用户；项目归属校验在 handler 内。
	portal.GET("/projects/:pid/usage", relay.PortalProjectUsage)
	// 同步调用的产物代理（上游直链不能下发：域名本身就是供应链信息）。
	// 前端「记录 id + 序号」即可取图/取视频，Range 透传支持拖动。
	portal.GET("/usage/:id/media/:index", controller.PortalUsageMedia)

	// 门户各模态默认模型（设计 §4.3.7 L474）：每项附 any_key_allowed（用户任一 KEY 白名单含该模型即 true）
	portal.GET("/defaults", controller.PortalDefaults)

	// 门户站点内容（设计 §4.3.7 L486 / v1.17 增补，JWT role≥1）：空行分段返回
	portal.GET("/content/about", controller.PortalContentAbout)
	portal.GET("/content/agreement", controller.PortalContentAgreement)

	// 门户主页聚合（S15）：余额/冻结 + 今日/本月用量 + 趋势 + 在途任务数
	portal.GET("/overview", controller.PortalOverview)

	// 门户自定义模型策略（与 /api/user/apps/:slug/local-models 同一 handler/同一 service）：
	// 门户浏览器只有 Cookie 凭证面，故保留一条门户读口；独立 Web 走 /api/user 开放接口。
	portal.GET("/apps/:slug/local-models", controller.UserAppLocalModels)

	// 门户公告时间线（S10）：时间线读取 + 按 id 锚标记已读
	portal.GET("/announcements", controller.PortalAnnouncements)
	portal.POST("/announcements/read", controller.PortalAnnouncementsRead)

	// 门户异步任务（S7）：列表 / 详情 / 取消 / 产物取回
	//
	// 产物只保留带序号的端点：`/content`（= 第 0 个）与它是同一件事，
	// 留两条入口等于两套前端分支 + 两套「不存在 → 302/410」判据。
	portal.GET("/tasks", controller.PortalTaskList)
	portal.GET("/tasks/:id", controller.PortalTaskGet)
	portal.GET("/tasks/:id/contents/:index", controller.PortalTaskContentAt)
	portal.POST("/tasks/:id/cancel", controller.PortalTaskCancel)

	// 门户文件（S8）：全量列表（跨 KEY）/ 直传 / 删除 / 限额与用量（只读）
	portal.GET("/files", controller.PortalFileList)
	portal.POST("/files", controller.PortalFileUpload)
	portal.GET("/files/config", controller.PortalFileConfig)
	portal.DELETE("/files/:id", controller.PortalFileDelete)

	// 门户钱包与邀请返利（S9）：套餐 / 下单 / 订单 / 续付 / 兑换 / 邀请
	portal.GET("/packages", controller.PortalPackages)
	portal.GET("/orders", controller.PortalOrderList)
	// 门户下单：与 `/api/user/orders` **同一个 handler**（带 client_order_no 幂等、
	// 响应含 status），只是凭证面不同 —— 浏览器手里只有 httpOnly 会话 Cookie，
	// 打 `/api/user/*`（只认 Bearer、刻意不读 Cookie）必然 401，而 401 在前端是
	// 「会话失效」的全局语义，一次下单失败会被放大成「登录后立刻退出」。
	//
	// 限流单独分桶：组上的 RateLimit() 按「IP + FullPath」计数，而 FullPath **不含
	// 方法** —— `GET /orders`（列表轮询）与 `POST /orders` 落在同一个 60rpm 桶里
	// 互相挤占。写面再压到 20/分/用户（与 /redeem 同口径）。
	portal.POST("/orders", middleware.RateLimitN(20, "portal_order"), controller.UserCreateOrder)
	// 订单详情（轮询支付结果用）：同一 handler，归属校验在 order.GetForUser 内
	// （不是本人订单一律 404，不给订单号枚举留口子）。
	portal.GET("/orders/:id", controller.UserOrderGet)
	portal.POST("/orders/:id/continue", controller.PortalOrderContinue)
	// 支付三件套：重试创建（同一单号）/ 主动核对 / 二维码数据。
	portal.POST("/orders/:id/pay", controller.PortalOrderRetryPay)
	portal.POST("/orders/:id/verify", controller.PortalOrderVerify)
	portal.GET("/orders/:id/qrcode", controller.PortalOrderQRCode)
	portal.POST("/topup", controller.PortalTopup)
	portal.POST("/redeem", middleware.RateLimitN(20, "redeem"), controller.PortalRedeem)
	// 我的兑换记录：与 `/api/user/redeems` 同一个 handler（作用域恒为当前会话用户），
	// 浏览器同样只有 Cookie 凭证面。
	portal.GET("/redeems", controller.UserRedeemList)
	portal.GET("/transactions", controller.PortalTransactionList)
	portal.GET("/aff", controller.PortalAff)
	portal.POST("/aff/transfer", controller.PortalAffTransfer)
	portal.GET("/aff/records", controller.PortalAffRecords)

	// 门户 API KEY（仅本人可见）
	portal.GET("/keys", controller.ListKeys)
	portal.POST("/keys", controller.CreateKey)
	portal.PUT("/keys/:id", controller.UpdateKey)
	portal.PATCH("/keys/:id/status", controller.UpdateKeyStatus)
	portal.POST("/keys/:id/reset", controller.ResetKey)
	portal.GET("/keys/:id/plaintext", controller.RevealKey)
	portal.DELETE("/keys/:id", controller.DeleteKey)

	// 门户侧托管密钥读/签发/轮换（与 `/api/user/apps*` **同一个 handler**，
	// 只是凭证面不同）。
	//
	// 为什么不能省掉这条、让浏览器直接打 `/api/user/...`：
	// `/api/user/*` 整面只认 `Authorization: Bearer`（刻意不读 Cookie，见
	// middleware.UserTokenAuth 的头注释）。浏览器手里的凭证是 httpOnly 会话
	// Cookie，前端**读不到**票值，因此那条请求必然无 Bearer → 401 unauthorized。
	// 而 401 在前端是「会话已失效」的全局语义（apiClient 会清空登录态并让路由
	// 守卫裁决），于是一次写接口失败就被放大成「登录后立刻退出」——
	// 症状与真实掉线完全一样，排查时极易被误导到会话/TTL 方向。
	// 凭证面不能混组（混挂 Cookie+Bearer 就是 CSRF 绕过的起点），所以按
	// 门户既有的双面模式各注册一条路径，handler 复用。
	//
	// 读面（我已接入的应用 / 托管密钥元数据）同样按凭证面各注册一条：与
	// `/api/user/apps` **同一个 handler**，只返回本人已持有托管密钥的应用
	// （平台接入拓扑不外泄）。Web 端要靠 app_id / key_prefix / 权限集判断
	// 「这把钥现在能不能用」，而密钥列表只直出 app_slug/app_name。
	portal.GET("/apps", controller.UserAppList)
	// 写面限流 5/分/用户：slug 是无随机化的人类可读串，不限速就能把平台接入的
	// 应用清单遍历一遍（与 `/api/user/apps/:slug/hosted-key` 同口径）。
	portal.POST("/apps/:slug/hosted-key",
		middleware.RateLimitN(5, "portal_app_issue"), controller.UserHostedKeyIssue)

}
