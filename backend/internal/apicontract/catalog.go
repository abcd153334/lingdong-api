package apicontract

// 本文件是**唯一**的端点声明处。顺序即文档左侧导航顺序。
//
// 加/删端点的唯一正确做法：改这里 + 改 router.go 的注册，两者由
// router/api_scope_gate_test.go 的双向对账强制一致。**不要**在别处再维护一份清单。
//
// 路径必须是 gin 形式（`:id`）。写 `{id}` 的后果不是编译错误，而是运行期
// `c.FullPath()` 与声明不相等 -> 守卫 fail-closed -> 该端点永远 403，
// 而文档页上它看起来完全正常。

// 分组名（文档左侧导航的一级目录）。顺序在 catalogOrder 之前由 GroupOrder 决定。
//
// 「应用」独立成组而不是塞进「账号」：应用是接入方视角的第一入口
// （先有应用、再谈密钥与调用），而账号组是"我这个用户"的事。
// 两者混在一起时，终端开发者在"账号"里找应用公开信息，只能靠搜索。
const (
	GroupAccount  = "账号"
	GroupApp      = "应用"
	GroupAuth     = "认证"
	GroupSecurity = "安全"
	GroupKeys     = "密钥"
	GroupUsage    = "用量"
	GroupBilling  = "账单"
	GroupTasks    = "任务"
	GroupFiles    = "文件"
	GroupChat     = "对话"
)

// GroupOrder 返回分组在文档导航中的位置（数字小的在前）。
//
// 未登记的分组排在最后：新增分组却忘了登记时，页面不会挤到第一位，
// 而是明确地"在最下面"，比静默错位更容易发现。
func GroupOrder(g string) int {
	switch g {
	case GroupAccount:
		return 0
	case GroupApp:
		return 1
	case GroupAuth:
		return 2
	case GroupSecurity:
		return 3
	case GroupKeys:
		return 4
	case GroupUsage:
		return 5
	case GroupBilling:
		return 6
	case GroupTasks:
		return 7
	case GroupFiles:
		return 8
	case GroupChat:
		return 9
	default:
		return 99
	}
}

// catalog 是对外端点的全量声明。
//
// 顺序即文档顺序；同一分组内按"读 -> 写 -> 危险"排列，让接入方先看到能安全试的
// 端点，再看会改状态的端点。
var catalog = []Endpoint{
	// ---------------- 认证（无凭证） ----------------
	{
		Key: "auth.capabilities", Group: GroupAuth, Title: "探测本站接入能力",
		Method: "GET", Path: "/api/auth/capabilities", Auth: AuthOpen, Media: MediaJSON,
		Notes: "接入前先读它：注册模式（open/invite_only/closed）、是否需要联系方式验证、" +
			"允许用哪些联系方式（邮箱/短信）、它们是否真的能发出（email_enabled/sms_enabled）、" +
			"三个场景的验证码策略、登录失败阈值、换绑与兑换是否可用、用量默认查询窗口。" +
			"**不含**站点品牌/公告/价格 —— 那是门户渲染契约，不是接入契约",
	},
	{
		Key: "auth.captcha", Group: GroupAuth, Title: "获取图形验证码",
		Method: "GET", Path: "/api/user/captcha", Auth: AuthOpen, Media: MediaJSON,
		Notes: "query 参数 scene 取 register / login / password_reset；注册恒要求图形码，" +
			"返回 {id, image}（dataURL 图片可直接渲染，id 随注册提交）",
	},
	{
		Key: "auth.register_contact_code", Group: GroupAuth, Title: "发送注册验证码",
		Method: "POST", Path: "/api/user/register/contact-code", Auth: AuthOpen, Media: MediaJSON,
		Idempotency: "同一收件人 60 秒内只发一次，超频返回 verify_code_rate_limited",
	},
	{
		Key: "security.contact_code", Group: GroupSecurity, Title: "发送换绑验证码",
		Method: "POST", Path: "/api/user/contact/code", Auth: AuthSession, Media: MediaJSON,
		Idempotency: "同一收件人 60 秒内只发一次；超频返回 verify_code_rate_limited",
		Notes: "给**当前登录人自己**换绑邮箱/手机号前的发码。仅接受会话票（API KEY 返回 " +
			"session_required）：换绑会踢掉其它设备并禁用全部 API KEY，不能让应用代做",
	},
	{
		Key: "security.contact_bind", Group: GroupSecurity, Title: "换绑邮箱或手机号",
		Method: "POST", Path: "/api/user/contact/bind", Auth: AuthSession, Media: MediaJSON,
		Idempotency: "**非幂等**：验证码一次性消费；重复提交返回 verify_code_invalid",
		Notes: "成功后撤销该用户**除当前会话外**的全部会话，并禁用其**全部 API KEY**" +
			"（响应里的 revoked_keys 是数量，需提示用户重建）。目标地址被占用返回 target_taken",
	},
	{
		Key: "auth.register", Group: GroupAuth, Title: "注册账号",
		Method: "POST", Path: "/api/user/register", Auth: AuthOpen, Media: MediaJSON,
		Idempotency: "邮箱或手机号唯一，重复注册返回 email_taken / target_taken",
	},
	{
		Key: "auth.login", Group: GroupAuth, Title: "登录并获取会话票",
		Method: "POST", Path: "/api/user/login", Auth: AuthOpen, Media: MediaJSON,
		Notes: "默认下发 lds_ 会话票；独立 Web 带 X-LD-Auth-Mode: web 时下发 lda_ 会话引用令牌，均不写 Cookie；已开启二次验证时只返回挑战，不返回 token",
	},
	{
		Key: "auth.login_mfa", Group: GroupAuth, Title: "二次验证登录",
		Method: "POST", Path: "/api/user/login/mfa", Auth: AuthOpen, Media: MediaJSON,
		Idempotency: "挑战一次性，重复使用返回 mfa_challenge_expired",
	},
	{
		Key: "auth.reset_contact_code", Group: GroupAuth, Title: "发送找回密码验证码",
		Method: "POST", Path: "/api/user/password/reset/contact-code", Auth: AuthOpen, Media: MediaJSON,
		Idempotency: "同一账号发送频率受限，超限返回 verify_code_rate_limited",
	},
	{
		Key: "auth.reset_verify", Group: GroupAuth, Title: "校验验证码换取重置凭据",
		Method: "POST", Path: "/api/user/password/reset/verify", Auth: AuthOpen, Media: MediaJSON,
		Idempotency: "凭据一次性，重复使用返回 reset_ticket_invalid",
	},
	{
		Key: "auth.reset_password", Group: GroupAuth, Title: "用重置凭据设置新密码",
		Method: "POST", Path: "/api/user/password/reset", Auth: AuthOpen, Media: MediaJSON,
		Idempotency: "凭据一次性，成功后该账号全部会话失效",
	},

	// ---------------- 账号 ----------------
	{
		Key: "account.self", Group: GroupAccount, Title: "查询当前账号与余额",
		Method: "GET", Path: "/api/user/self", Auth: AuthReader,
		Media: MediaJSON,
		Notes: "余额字段是否下发取决于该 API KEY 的「允许查询账户额度」开关；会话票恒可见",
	},
	{
		Key: "account.group_progress", Group: GroupAccount, Title: "查询累计充值分组成长进度",
		Method: "GET", Path: "/api/user/group-progress", Auth: AuthReader,
		Media: MediaJSON,
		Notes: "与门户钱包进度卡同一实现（`GET /api/portal/group-progress` 的 Bearer 镜像），" +
			"仅把口径从 Cookie 换成会话票/API KEY。未开启累计充值自动升级时 `enabled=false`，" +
			"客户端应整卡隐藏；`manual=true` 表示分组由管理员手工设定，不参与自动升降档",
	},
	{
		Key: "account.avatar_upload", Group: GroupAccount, Title: "上传当前账号头像",
		Method: "POST", Path: "/api/user/me/avatar", Auth: AuthSession,
		Media:       MediaJSON,
		Idempotency: "**非幂等**（覆盖式）：每次上传都覆盖当前头像，成功响应恒为最新 data URL",
		Notes: "请求为 multipart/form-data，字段 `file`；PNG/JPEG/WebP，≤2MB。" +
			"服务端居中裁切为 128×128 WebP（data URL ≤24KB），可直接 `<img src>`。" +
			"仅会话票可用：API KEY 一律 403 session_required —— 头像属用户 PII，" +
			"与 `GET /api/user/self` 对托管密钥恒下发空串是同一条边界。" +
			"与门户端点（浏览器 Cookie 面）是同一实现，行为完全一致",
	},
	{
		Key: "account.avatar_delete", Group: GroupAccount, Title: "删除当前账号头像",
		Method: "DELETE", Path: "/api/user/me/avatar", Auth: AuthSession,
		Media:       MediaJSON,
		Idempotency: "幂等：无头像时同样返回成功",
		Notes:       "删除后 `GET /api/user/self` 的 `avatar_url` 为空串，客户端回落默认头像",
	},

	// ---------------- 安全（仅会话票） ----------------
	{
		Key: "security.logout", Group: GroupSecurity, Title: "退出当前会话",
		Method: "POST", Path: "/api/user/logout", Auth: AuthSession,
		Media: MediaJSON, Idempotency: "幂等：重复退出同样返回成功",
	},
	{
		Key: "security.password_change", Group: GroupSecurity, Title: "修改密码",
		Method: "POST", Path: "/api/user/password/change", Auth: AuthSession,
		Media: MediaJSON, Notes: "成功后其它会话全部失效，当前会话保留",
	},
	{
		Key: "security.sessions_list", Group: GroupSecurity, Title: "列出登录设备",
		Method: "GET", Path: "/api/user/sessions", Auth: AuthSession,
		Media: MediaJSON,
	},
	{
		Key: "security.sessions_revoke_all", Group: GroupSecurity, Title: "退出全部其它设备",
		Method: "POST", Path: "/api/user/sessions/revoke-all", Auth: AuthSession,
		Media: MediaJSON, Idempotency: "幂等：无其它会话时同样返回成功",
	},
	{
		Key: "security.sessions_revoke", Group: GroupSecurity, Title: "退出指定设备",
		Method: "POST", Path: "/api/user/sessions/:id/revoke", Auth: AuthSession,
		Media: MediaJSON, Idempotency: "二次调用返回 not_found（该会话已不存在）",
	},
	{
		Key: "security.mfa_status", Group: GroupSecurity, Title: "查询二次验证状态",
		Method: "GET", Path: "/api/user/mfa/status", Auth: AuthSession,
		Media: MediaJSON,
	},
	{
		Key: "security.mfa_setup", Group: GroupSecurity, Title: "生成二次验证密钥",
		Method: "POST", Path: "/api/user/mfa/setup", Auth: AuthSession,
		Media: MediaJSON, Idempotency: "重复调用会覆盖上一次未确认的密钥",
		Notes: "需当前密码重认证",
	},
	{
		Key: "security.mfa_enable", Group: GroupSecurity, Title: "确认开启二次验证",
		Method: "POST", Path: "/api/user/mfa/enable", Auth: AuthSession,
		Media: MediaJSON, Idempotency: "二次调用返回 409",
		Notes: "需当前密码重认证；响应里的 10 个备份码只返回这一次",
	},
	{
		Key: "security.mfa_disable", Group: GroupSecurity, Title: "关闭二次验证",
		Method: "POST", Path: "/api/user/mfa/disable", Auth: AuthSession,
		Media: MediaJSON, Idempotency: "幂等：未开启时同样返回成功",
	},
	{
		Key: "security.mfa_backup_codes", Group: GroupSecurity, Title: "重新生成备份码",
		Method: "POST", Path: "/api/user/mfa/backup-codes/regenerate", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "非幂等：每次调用都会让旧备份码立即失效，新备份码只返回这一次",
	},

	// ---------------- 密钥（仅会话票） ----------------
	{
		Key: "keys.list", Group: GroupKeys, Title: "列出我的 API 密钥",
		Method: "GET", Path: "/api/user/keys", Auth: AuthSession,
		Media: MediaJSON, Notes: "永不返回明文，只返回前缀",
	},
	{
		Key: "keys.create", Group: GroupKeys, Title: "创建 API 密钥",
		Method: "POST", Path: "/api/user/keys", Auth: AuthSession,
		Media: MediaJSON, Notes: "明文只在这条响应里返回一次",
	},
	{
		Key: "keys.update", Group: GroupKeys, Title: "修改 API 密钥设置",
		Method: "PUT", Path: "/api/user/keys/:id", Auth: AuthSession,
		Media: MediaJSON, Idempotency: "整体替换：未传的字段被重置为默认值",
	},
	{
		Key: "keys.status", Group: GroupKeys, Title: "启用或停用 API 密钥",
		Method: "PATCH", Path: "/api/user/keys/:id/status", Auth: AuthSession,
		Media: MediaJSON, Idempotency: "幂等：重复设置同一状态返回成功",
	},
	{
		Key: "keys.reset", Group: GroupKeys, Title: "重置 API 密钥",
		Method: "POST", Path: "/api/user/keys/:id/reset", Auth: AuthSession,
		Media: MediaJSON, Notes: "非幂等：每次调用都生成新密钥，旧密钥立即失效；明文只返回一次",
	},
	{
		Key: "keys.plaintext", Group: GroupKeys, Title: "查看 API 密钥明文",
		Method: "GET", Path: "/api/user/keys/:id/plaintext", Auth: AuthSession,
		Media: MediaJSON, Notes: "只对本人在门户创建的密钥有效；应用托管密钥返回 409",
	},
	{
		Key: "keys.delete", Group: GroupKeys, Title: "删除 API 密钥",
		Method: "DELETE", Path: "/api/user/keys/:id", Auth: AuthSession,
		Media: MediaJSON, Idempotency: "二次调用返回 not_found",
	},

	// ---------------- 用量 ----------------
	{
		Key: "usage.list", Group: GroupUsage, Title: "查询调用记录",
		Method: "GET", Path: "/api/user/usage", Auth: AuthReader,
		Media: MediaJSON,
		Notes: "可按 key_id 过滤；分页 page / page_size（上限 100）。items[].key_name 即该次调用所用密钥名",
	},
	{
		Key: "usage.summary", Group: GroupUsage, Title: "查询用量汇总",
		Method: "GET", Path: "/api/user/usage/summary", Auth: AuthReader,
		Media: MediaJSON, Notes: "按模型分组汇总；时间范围与列表端点同参数",
	},
	{
		Key: "usage.export", Group: GroupUsage, Title: "导出调用记录",
		Method: "GET", Path: "/api/user/usage/export", Auth: AuthReader,
		Media: MediaCSV,
		Notes: "UTF-8 BOM 的 CSV，最多 10000 行；成功时是文件流，失败时是 JSON 信封（按 Content-Type 区分）；限 2 次/分钟",
	},
	{
		Key: "usage.detail", Group: GroupUsage, Title: "查询单条调用详情",
		Method: "GET", Path: "/api/user/usage/:id", Auth: AuthReader,
		Media: MediaJSON,
	},
	{
		Key: "usage.overview", Group: GroupUsage, Title: "查询用量概览",
		Method: "GET", Path: "/api/user/overview", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "控制台概览（今日/本月用量、趋势与充值）；仅会话票",
	},
	{
		Key: "usage.project", Group: GroupUsage, Title: "查询项目用量",
		Method: "GET", Path: "/api/user/projects/:pid/usage", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "按项目成员归属校验；range 取 all/month/30d/7d；仅会话票",
	},

	// ---------------- 账单 ----------------
	{
		Key: "billing.transactions", Group: GroupBilling, Title: "查询资金流水",
		Method: "GET", Path: "/api/user/transactions", Auth: AuthReader,
		Media: MediaJSON, Notes: "包含 balance_after 快照，可直接拼出对账曲线",
	},
	{
		Key: "billing.packages", Group: GroupBilling, Title: "查询充值套餐",
		Method: "GET", Path: "/api/user/packages", Auth: AuthReader,
		Media: MediaJSON, Notes: "下发 pay_options（可用的支付方式）与 balance_limit（余额上限）",
	},
	{
		Key: "billing.orders_list", Group: GroupBilling, Title: "查询订单列表",
		Method: "GET", Path: "/api/user/orders", Auth: AuthReader,
		Media: MediaJSON, Notes: "client_order_no 为精确匹配，用于确认某次下单是否已创建",
	},
	{
		Key: "billing.orders_get", Group: GroupBilling, Title: "查询订单详情",
		Method: "GET", Path: "/api/user/orders/:id", Auth: AuthReader,
		Media: MediaJSON, Notes: "支付结果请轮询本端点；状态唯一真相源是支付回调",
	},
	{
		Key: "billing.orders_qrcode", Group: GroupBilling, Title: "获取订单支付二维码",
		Method: "GET", Path: "/api/user/orders/:id/qrcode", Auth: AuthReader,
		Media: MediaJSON,
		Notes: "qr 为 dataURL 或二维码内容（mode 区分），渲染成图后供用户扫码；" +
			"订单无二维码时返回 mode=none；暂时不可用（取码超时等）返回 503 pay_gateway_unavailable（可重试），" +
			"二维码地址无效返回 410 pay_qr_unavailable（需重新生成订单）",
	},

	// ---------------- 任务 ----------------
	{
		Key: "tasks.list", Group: GroupTasks, Title: "查询异步任务列表",
		Method: "GET", Path: "/api/user/tasks", Auth: AuthReader,
		Media: MediaJSON, Notes: "支持 status / model / key_id 过滤",
	},
	{
		Key: "tasks.detail", Group: GroupTasks, Title: "查询任务详情",
		Method: "GET", Path: "/api/user/tasks/:id", Auth: AuthReader,
		Media: MediaJSON, Notes: "contents[] 给出产物数量与类型，不含直链",
	},
	{
		Key: "tasks.content", Group: GroupTasks, Title: "取回任务产物",
		Method: "GET", Path: "/api/user/tasks/:id/contents/:index", Auth: AuthReader,
		Media: MediaBinary,
		Notes: "index 从 0 开始；支持 Range 续传（206）；成功时是字节流，失败时是 JSON 信封",
	},

	// ---------------- 文件 ----------------
	{
		Key: "files.list", Group: GroupFiles, Title: "查询我的文件",
		Method: "GET", Path: "/api/user/files", Auth: AuthReader,
		Media: MediaJSON, Notes: "跨全部密钥；可按 key_id 过滤；直链域名由平台配置决定，不要用响应里的 Host 推断",
	},
	{
		Key: "storage.upload", Group: GroupFiles, Title: "长期存储上传",
		Method: "POST", Path: "/api/user/storage/files", Auth: AuthWriter, Scope: ScopeFileWrite,
		Media: MediaJSON,
		Notes: "请求为 multipart/form-data，字段 `file`；复用现有上传的图片压缩、类型/魔数/单文件上限。" +
			"容量与有效期由用户当前分组分配；未分配返回 storage_disabled，容量不足返回 storage_quota_exceeded。" +
			"`url` 统一为平台 `/sf/{id}/{name}`（由平台代理读取并校验过期，云后端不直接下发对象存储地址）。",
	},
	{
		Key: "storage.list", Group: GroupFiles, Title: "查询长期存储文件",
		Method: "GET", Path: "/api/user/storage/files", Auth: AuthReader,
		Media: MediaJSON,
		Notes: "跨全部密钥；可按 key_id 过滤；只返回未过期文件；直链域名以响应为准。" +
			"素材库、对话附件等永久保存的文件在会话凭证下可见时**不返回** `expires_at` 与 `remaining_seconds`。",
	},
	{
		Key: "storage.get", Group: GroupFiles, Title: "查询长期存储文件详情",
		Method: "GET", Path: "/api/user/storage/files/:id", Auth: AuthReader,
		Media: MediaJSON,
		Notes: "只返回元信息，不返回字节；不存在/已过期/非本归属统一 file_not_found。" +
			"永久保存的文件（素材库、对话附件）不返回 `expires_at` 与 `remaining_seconds`。",
	},
	{
		Key: "storage.delete", Group: GroupFiles, Title: "删除长期存储文件",
		Method: "DELETE", Path: "/api/user/storage/files/:id", Auth: AuthWriter, Scope: ScopeFileWrite,
		Media:       MediaEmpty,
		Idempotency: "**非幂等**：删除成功后重复调用返回 file_not_found；与到期清理并发时可能仍返回 204",
		Notes:       "删除会同时移除对象存储里的实体并释放容量，不可恢复；已过期文件按不存在处理",
	},
	{
		Key: "storage.usage", Group: GroupFiles, Title: "查询长期存储用量",
		Method: "GET", Path: "/api/user/storage/usage", Auth: AuthReader,
		Media: MediaJSON,
		Notes: "配额与有效期来自当前用户分组的 group_discount 配置；未分配时 enabled=false，但已用/文件数仍会返回。" +
			"`retention_days` 仅约束开放接口上传的长期文件；素材库与对话附件永久保存，只占用容量配额。",
	},
	{
		Key: "files.config", Group: GroupFiles, Title: "查询上传与附件策略",
		Method: "GET", Path: "/api/user/files/config", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "上传限额、类型表与 LLM 附件策略（llm）；仅会话票，供 Web/桌面控制台预检",
	},
	{
		Key: "media.ticket", Group: GroupFiles, Title: "获取媒体访问能力",
		Method: "POST", Path: "/api/user/media-ticket", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "返回当前会话的媒体能力 mt（会话内恒定、不轮换，随会话撤销/过期失效），供 Web DOM 媒体访问受保护路径；expires_in 仅作旧客户端刷新提示；仅会话票",
	},

	// ---------------- 对话 ----------------
	{
		Key: "chat.session_get", Group: GroupChat, Title: "读取顶部对话会话",
		Method: "GET", Path: "/api/user/chat/session", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "用户级服务端会话；仅会话票",
	},
	{
		Key: "chat.session_model", Group: GroupChat, Title: "设置顶部对话模型",
		Method: "PUT", Path: "/api/user/chat/session/model", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "生成中返回 canvas_session_busy；仅会话票",
	},
	{
		Key: "chat.session_reset", Group: GroupChat, Title: "重置顶部对话会话",
		Method: "POST", Path: "/api/user/chat/session/reset", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "保留已选模型、清空消息并释放未引用附件；生成中返回冲突；仅会话票",
	},
	{
		Key: "chat.attachments", Group: GroupChat, Title: "上传对话附件",
		Method: "POST", Path: "/api/user/chat/attachments", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "multipart/form-data 字段 file；类型/数量/体积以 files.config 的 llm 策略为准；仅会话票",
	},
	{
		Key: "chat.send", Group: GroupChat, Title: "发送对话消息",
		Method: "POST", Path: "/api/user/chat/send", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "成功返回 text/event-stream（事件 delta/done），失败返回 JSON 信封；并发发送冲突返回 canvas_session_busy；仅会话票",
	},
	{
		Key: "chat.cancel", Group: GroupChat, Title: "取消对话生成",
		Method: "POST", Path: "/api/user/chat/cancel", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "取消当前会话进行中的生成；仅会话票",
	},

	// ---------------- 应用 ----------------
	//
	// 公开面排在最前：它们是终端接入的第一站，也是本组不需要凭证的接口。
	// 多条而不是一条聚合，判据是「变更频率 × 鉴权等级 × 缓存策略」是否一致 ——
	// 合成一条就只能取最严的那个（公告要求新鲜 ⇒ 整条 no-store ⇒ 周级变更的品牌
	// 每次冷调用都要重查）。详见 controller/app_public.go 的包注释。
	{
		Key: "apps.profile", Group: GroupApp, Title: "查询应用公开资料",
		Method: "GET", Path: "/api/apps/:slug/profile", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 600, MaxAge: 60},
		Notes: "**不需要凭证**：终端在用户登录之前就要展示品牌与维护状态。" +
			"只下发终端用户本来就该看到的内容（用户数、消费、密钥数、在线状态、" +
			"应用启用状态都不在其中）。应用处于维护模式时**仍然返回 200** —— " +
			"终端要能解释「为什么用不了」；此时调用模型接口会得到 503 `app_maintenance`。" +
			"停用（status=2）不影响本接口：停用只拒绝新签发，已有密钥仍可调用。" +
			"标识可枚举，所以「不存在」与「标识格式不合法」返回同一个码。",
	},
	{
		Key: "apps.docs", Group: GroupApp, Title: "查询应用协议与关于文档",
		Method: "GET", Path: "/api/apps/:slug/docs", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 60},
		Notes: "**不需要凭证**。返回四份法律文档与「关于我们」的生效正文（自定义优先，否则内置通用模板）；" +
			"单独成端点是为了避免几十 KB 长正文拖累 profile 冷启动，缓存策略独立。",
	},
	{
		Key: "apps.notices", Group: GroupApp, Title: "查询应用生效公告",
		Method: "GET", Path: "/api/apps/:slug/notices", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 30},
		Notes: "**不需要凭证**。只含**此刻生效**的公告（已启用且落在时间窗内），最多 20 条；" +
			"无公告时是 `[]` 而不是 `null`，终端可以直接遍历。" +
			"这是最易变、体积最大的一份数据（最坏约 40KB），所以单独一条端点 —— " +
			"不要与品牌/版本合拉，否则三者只能一起过期。",
	},
	{
		Key: "apps.ads", Group: GroupApp, Title: "查询应用首页广告",
		Method: "GET", Path: "/api/apps/:slug/ads", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 30},
		Notes: "**不需要凭证**。只含**已启用**的广告（按 sort_order、id 升序，最多 50 条）；" +
			"无数据时恒为 `[]` 而不是 `null`。图片为 `/api/icons/` 规则地址（终端按当前 API 基址重基），" +
			"`platforms` 为 `all/web/desktop`，终端按自身平台过滤；内链只可能是 `/home`、`/inspiration`、`/media-library`。",
	},
	{
		Key: "apps.release", Group: GroupApp, Title: "查询应用最近发布",
		Method: "GET", Path: "/api/apps/:slug/release", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 120, MaxAge: 300},
		Notes: "**不需要凭证**。取最近一次**发布**的版本，按发布时间排序而不是按版本号 —— " +
			"hotfix 回填旧版本号是合法的，按版本号取最大会让线上静默降级。" +
			"无已发布版本时 `release` 为 `null`，终端据此隐藏「检查更新」。",
	},
	{
		Key: "apps.plugin_catalog", Group: GroupApp, Title: "查询应用插件目录",
		Method: "GET", Path: "/api/apps/:slug/plugin-catalog", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 30},
		Notes: "**不需要凭证**。返回应用公开插件目录：只含已发布版本的插件组，" +
			"每组最多 10 个已发布版本、最多 100 组；媒资地址是**绝对地址**。",
	},
	{
		Key: "apps.asset", Group: GroupApp, Title: "读取应用插件资产",
		Method: "GET", Path: "/api/apps/:slug/assets/:assetID", Auth: AuthOpen,
		Media:  MediaBinary,
		Public: &PublicPolicy{RouteLimit: 600, MaxAge: 31536000},
		Notes: "**不需要凭证**。应用插件包与插件图标，按内容 sha256 发 ETag；" +
			"支持 Range/206。云端存储可直接 302 到公开地址，本地存储流式输出。",
	},
	{
		Key: "apps.works_meta", Group: GroupApp, Title: "查询作品分享引导",
		Method: "GET", Path: "/api/apps/:slug/works/meta", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 30},
		Notes: "**不需要凭证**。返回作品分类与发布限额（封面/视频/项目包上限与允许后缀）；" +
			"后缀集合由平台 uploads 配置派生，客户端不得另写一份。",
	},
	{
		Key: "apps.works_list", Group: GroupApp, Title: "查询灵感广场作品",
		Method: "GET", Path: "/api/apps/:slug/works", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 30},
		Notes: "**不需要凭证**。只返回**审核通过**的作品；支持 category/q/page/page_size（≤48）；" +
			"列表只含作者名与封面路径，不含头像或绝对地址。",
	},
	{
		Key: "apps.works_detail", Group: GroupApp, Title: "查询作品详情",
		Method: "GET", Path: "/api/apps/:slug/works/:wid", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 30},
		Notes: "**不需要凭证**。未通过审核 / 不存在 / 已下架统一 404（不暴露存在性）；" +
			"项目大小来自 project 资产，不存在重复列。",
	},
	{
		Key: "apps.works_asset_cover", Group: GroupApp, Title: "读取作品封面",
		Method: "GET", Path: "/api/apps/:slug/works/:wid/assets/cover", Auth: AuthOpen,
		Media:  MediaBinary,
		Public: &PublicPolicy{RouteLimit: 600, MaxAge: 3600},
		Notes:  "**不需要凭证**。按内容 sha256 发 ETag；仅审核通过的作品可读，其余 404。",
	},
	{
		Key: "apps.works_asset_video", Group: GroupApp, Title: "读取作品演示视频",
		Method: "GET", Path: "/api/apps/:slug/works/:wid/assets/video", Auth: AuthOpen,
		Media:  MediaBinary,
		Public: &PublicPolicy{RouteLimit: 600, MaxAge: 3600},
		Notes:  "**不需要凭证**。按内容 sha256 发 ETag，支持 Range/206（视频拖动）。",
	},
	{
		Key: "apps.works_download", Group: GroupApp, Title: "下载作品项目包",
		Method: "GET", Path: "/api/apps/:slug/works/:wid/download", Auth: AuthOpen,
		Media:  MediaBinary,
		Public: &PublicPolicy{RouteLimit: 60, MaxAge: 60},
		Notes: "**不需要凭证**。只允许已通过审核的作品；下载即累加克隆数；" +
			"响应头由 handler 覆盖为 `no-store`，文件名按 RFC 5987 编码。",
	},
	{
		Key: "apps.canvas_skills", Group: GroupApp, Title: "查询内置技能目录",
		Method: "GET", Path: "/api/apps/:slug/canvas/skills", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 30},
		Notes: "**不需要凭证**，且不读取任何 Cookie/会话/API KEY。只返回随服务端发布的内置技能目录，" +
			"不包含用户市场安装项；携带凭证的请求与匿名请求结果一致。",
	},
	{
		Key: "apps.canvas_skill_files", Group: GroupApp, Title: "查询内置技能文件树",
		Method: "GET", Path: "/api/apps/:slug/canvas/skills/:skill/files", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 30},
		Notes: "**不需要凭证**。仅接受内置技能标识；未命中内置目录统一返回 `canvas_plugin_not_found`，" +
			"不回退用户市场安装目录。",
	},
	{
		Key: "apps.canvas_skill_file", Group: GroupApp, Title: "读取内置技能文本文件",
		Method: "GET", Path: "/api/apps/:slug/canvas/skills/:skill/file", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 60},
		Notes: "**不需要凭证**。仅读取内置技能包内文本文件（≤256KB），query 参数 `path` 为相对路径；" +
			"非内置技能统一 404，不回退用户市场安装目录。",
	},
	{
		Key: "apps.canvas_agents", Group: GroupApp, Title: "查询内置智能体目录",
		Method: "GET", Path: "/api/apps/:slug/canvas/agents", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 30},
		Notes: "**不需要凭证**。只返回内置智能体清单，不读取用户覆盖或自建智能体；" +
			"携带凭证的请求与匿名请求结果一致。",
	},
	{
		Key: "apps.canvas_agent", Group: GroupApp, Title: "查询内置智能体详情",
		Method: "GET", Path: "/api/apps/:slug/canvas/agents/:id", Auth: AuthOpen,
		Media:  MediaJSON,
		Public: &PublicPolicy{RouteLimit: 300, MaxAge: 30},
		Notes:  "**不需要凭证**。仅返回内置智能体原始清单；不读取用户覆盖，也不暴露任意用户自建智能体。",
	},
	{
		Key: "works.mine", Group: GroupApp, Title: "查询我的分享",
		Method: "GET", Path: "/api/apps/:slug/works/mine", Auth: AuthReader,
		Media: MediaJSON,
		Notes: "Bearer 会话票或 API KEY；返回本人在该应用下的全部作品（含草稿/驳回/下架）与驳回原因。",
	},
	{
		Key: "works.create", Group: GroupApp, Title: "创建作品分享草稿",
		Method: "POST", Path: "/api/apps/:slug/works", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "**只接受会话票**（API KEY 一律 403 session_required）。" +
			"请求体携带打包阶段得到的项目名/版本/摘要；服务端据此去重（同项目待审/已发布拒绝）。",
	},
	{
		Key: "works.asset_cover", Group: GroupApp, Title: "上传作品封面",
		Method: "PUT", Path: "/api/apps/:slug/works/:wid/assets/cover", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "原始字节流（非 multipart）；必须携带 Content-Length 与 X-File-Ext；" +
			"扩展名与魔数双校验，上限由 works/meta 下发。",
	},
	{
		Key: "works.asset_video", Group: GroupApp, Title: "上传作品演示视频",
		Method: "PUT", Path: "/api/apps/:slug/works/:wid/assets/video", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "同封面；视频上限更高，服务端只做容器/魔数/大小校验，可播性由审核拦截。",
	},
	{
		Key: "works.asset_project", Group: GroupApp, Title: "上传作品项目包",
		Method: "PUT", Path: "/api/apps/:slug/works/:wid/assets/project", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "ZIP 原始流；服务端只校验 ZIP 魔数与大小，不在服务端解压；摘要用于提交时与草稿声明比对。",
	},
	{
		Key: "works.upload_session_create", Group: GroupApp, Title: "创建作品资产分片上传会话",
		Method: "POST", Path: "/api/apps/:slug/works/:wid/assets/:kind/upload-sessions", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "桌面端大文件分片上传：声明整文件大小/摘要/扩展名；返回会话与分片大小，可在会话内断点续传。",
	},
	{
		Key: "works.upload_session_get", Group: GroupApp, Title: "查询分片上传会话",
		Method: "GET", Path: "/api/apps/:slug/works/:wid/assets/:kind/upload-sessions/:sid", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "返回已上传分片序号，供桌面端断点续传。",
	},
	{
		Key: "works.upload_session_chunk", Group: GroupApp, Title: "上传作品资产分片",
		Method: "PUT", Path: "/api/apps/:slug/works/:wid/assets/:kind/upload-sessions/:sid/chunks/:index", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "单个分片原始流；校验会话归属/过期/序号与精确长度，幂等覆盖分片对象。",
	},
	{
		Key: "works.upload_session_complete", Group: GroupApp, Title: "完成分片上传并落作品资产",
		Method: "POST", Path: "/api/apps/:slug/works/:wid/assets/:kind/upload-sessions/:sid/complete", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "合并分片、校验整文件 sha256/魔数/大小后写入作品资产，替换旧资产并清理会话。",
	},
	{
		Key: "works.submit", Group: GroupApp, Title: "提交作品审核",
		Method: "POST", Path: "/api/apps/:slug/works/:wid/submit", Auth: AuthSession,
		Media: MediaJSON,
		Notes: "三件资产齐全且项目包摘要与草稿一致才可提交；日提交数上限由服务端常量控制。",
	},
	{
		Key: "works.delete", Group: GroupApp, Title: "删除我的作品草稿",
		Method: "DELETE", Path: "/api/apps/:slug/works/:wid", Auth: AuthSession,
		Media: MediaEmpty,
		Notes: "**仅 draft/rejected 可删**；已通过/已下架只能由管理员下架或删除。删除同时清理存储对象。",
	},
	{
		Key: "apps.list", Group: GroupApp, Title: "查询我已接入的应用",
		Method: "GET", Path: "/api/user/apps", Auth: AuthReader,
		Media: MediaJSON,
		Notes: "只返回**已持有托管密钥**的应用；app_id 用于按应用过滤用量与订单",
	},
	{
		Key: "apps.local_models", Group: GroupApp, Title: "查询自定义模型使用策略",
		Method: "GET", Path: "/api/user/apps/:slug/local-models", Auth: AuthReader,
		Media: MediaJSON,
		Notes: "返回当前用户在该应用下是否可使用**自定义模型**（任意厂商模型与 ComfyUI 本机服务）。" +
			"策略由应用运营配置决定（关闭 / 全部开放 / 按用户组开放），" +
			"管理员与普通用户同一策略，不存在隐式绕过。" +
			"桌面端应在登录与定期刷新时读取；服务端不可达时沿用本地缓存，无缓存按关闭处理。",
	},
	{
		Key: "apps.local_models_stream", Group: GroupApp, Title: "订阅自定义模型策略变更",
		Method: "GET", Path: "/api/user/apps/:slug/local-models/stream", Auth: AuthReader,
		Media: MediaJSON,
		Notes: "SSE 长连接：连接建立后先下发一次 `policy`，服务端每 5 秒重算一次，" +
			"配置或用户分组变化时再下发 `policy`；15 秒 `ping` 保活。" +
			"桌面端据此实时更新自定义模型权限，无需重启客户端。" +
			"连接断开后客户端应按 3s→60s 退避重连，并保留现有轮询兜底。",
	},
	{
		Key: "apps.hosted_key", Group: GroupApp, Title: "签发应用托管密钥",
		Method: "POST", Path: "/api/user/apps/:slug/hosted-key", Auth: AuthSession,
		Media: MediaJSON,
		Idempotency: "同一应用重复调用返回**同一把密钥及其实时明文**（rotate=false）；" +
			"rotate=true 才换新的：新明文立即生效，**旧明文立即失效**（无重叠窗口）——" +
			"必须先分发新钥、确认生效后再轮换",
		Notes: "**只认会话票**：明文可随时经本接口取回（已持有可用钥时解密回显），" +
			"每次明文交付都写 key.reveal 审计。" +
			"应用停用只拒绝**首次签发**，已签发的密钥仍可用且仍可轮换；" +
			"但平台管理员设置的封禁（disabled_reason=admin_block）**不**回显也**不会**被轮换解除，需联系平台解锁",
	},
	{
		Key: "keys.self_rotate", Group: GroupAccount, Title: "自举轮换托管密钥",
		Method: "POST", Path: "/api/user/key/rotate", Auth: AuthHostedKey,
		Media: MediaJSON,
		Idempotency: "**非幂等**：每次调用都生成新明文。" +
			"并发轮换由服务端 CAS 保护，冲突时返回 409 key_rotate_busy（稍后重试）",
		Notes: "只认应用托管密钥（会话票一律 401、自建 KEY 一律 403）。" +
			"用当前有效的钥换一把新的：新明文立即生效，**旧明文立即失效**。" +
			"**明文只返回给发起调用的实例** —— 多副本部署必须自行分发（配置中心/Secrets Manager）。",
	},
	{
		Key: "keys.health", Group: GroupAccount, Title: "自检托管密钥",
		Method: "GET", Path: "/api/user/key/health", Auth: AuthHostedKey,
		Media: MediaJSON,
		Notes: "只认应用托管密钥，且**只验明文、不判能否使用**：被平台封禁、" +
			"来源 IP 不符的钥同样能查到，这正是它存在的意义 —— 回答\"为什么用不了\"。" +
			"它**不放行任何数据调用**（同一把钥打数据端点仍按鉴权结果拒绝）。" +
			"返回禁用成因、IP 白名单、额度上限与账号状态；" +
			"有效期字段（expired_at / previous_expires_at）恒为 null（托管密钥永不过期，字段保留为兼容）；" +
			"**没有 `healthy` 布尔**（那只是几个事实的再组合，会与事实漂移）。",
	},

	// ---------------- 写操作（AuthWriter）----------------
	// 三条都不是"用户自建 KEY 能做"的操作：一个动钱、两个动数据。
	// 会话票（全权）或托管密钥（须带 scope）可用，判定在 middleware.ScopeGuard。
	{
		Key: "billing.orders_create", Group: GroupBilling, Title: "创建充值订单",
		Method: "POST", Path: "/api/user/orders", Auth: AuthWriter, Scope: ScopeBillingWrite,
		Media: MediaJSON,
		Idempotency: "同号重复提交永远返回同一张订单（200），已付返回 status=paid，" +
			"已过期返回 status=expired（此时请换新号重下）；**不传幂等号就没有幂等保护**",
		Notes: "支付确认不开放；支付结果以回调为准，请轮询本单 status 或订单详情",
	},
	{
		Key: "billing.redeems", Group: GroupBilling, Title: "我的兑换记录",
		Method: "GET", Path: "/api/user/redeems", Auth: AuthSession, Media: MediaJSON,
		Notes: "按 used_at 倒序分页返回本人已兑换的码（id/code/amount/batch/used_at/expires_at）。" +
			"仅会话票：托管密钥代表某个应用，不该读账户级账单。**不提供码有效性预校验**" +
			"（那会变成批量试码的接口）",
	},
	{
		Key: "billing.redeem", Group: GroupBilling, Title: "兑换充值码",
		Method: "POST", Path: "/api/user/redeem", Auth: AuthWriter, Scope: ScopeBillingWrite,
		Media: MediaJSON,
		Idempotency: "**非幂等**：兑换成功后同一码重复使用返回 redeem_used；" +
			"码不存在/失效返回 redeem_invalid / redeem_expired",
		Notes: "兑换直接给账户余额充值；自建 API KEY 无此权限（403 scope_denied），请用会话票",
	},
	{
		Key: "tasks.cancel", Group: GroupTasks, Title: "取消异步任务",
		Method: "POST", Path: "/api/user/tasks/:id/cancel", Auth: AuthWriter, Scope: ScopeTaskWrite,
		Media: MediaJSON,
		Idempotency: "**非幂等**：仅排队中且尚未开始执行的任务可取消；" +
			"重复取消返回 task_not_cancelable（不会二次释放额度）",
		Notes: "取消会全额释放该任务预扣的额度；running/succeeded/expired 阶段不可取消",
	},
	{
		Key: "files.delete", Group: GroupFiles, Title: "删除我的文件",
		Method: "DELETE", Path: "/api/user/files/:id", Auth: AuthWriter, Scope: ScopeFileWrite,
		Media:       MediaEmpty,
		Idempotency: "**非幂等**：删除成功后重复调用返回 not_found（对象已不存在）",
		Notes:       "删除会同时移除对象存储里的实体，不可恢复；已过期的文件同样按不存在处理",
	},
}

// NotExposed 是**明确不开放**的能力清单，文档页原样展示。
//
// 存在的理由：接入方最常问的不是"有什么"，而是"为什么这个没有"。
// 把"不开放 + 原因"写进契约，比在接入群里逐个解释可靠。
type NotExposed struct {
	// Method 为空表示这不是一个单一端点（例如"应用增删改"）。
	Method string
	// Path 为空时不渲染成路径。
	Path string
	// Title 是能力名。
	Title string
	// Reason 是给接入方看的原因（一句话，不含内部实现细节）。
	Reason string
}

// notExposed 与 catalog 一样是唯一真相源。
//
// 注意：这里**不写 /api/admin 路径**。对外文档不暴露管理面拓扑，
// "应用怎么建"只说明"由平台管理员在管理后台配置"。
var notExposed = []NotExposed{
	{
		Method: "POST", Path: "/api/portal/orders/:id/pay", Title: "重新发起支付",
		Reason: "重试统一由「创建订单」的幂等分支驱动，避免同一笔充值在支付侧留下两笔订单",
	},
	{
		Method: "POST", Path: "/api/portal/orders/:id/verify", Title: "主动核对支付结果",
		Reason: "订单状态的唯一真相源是支付回调；请轮询订单详情，不要主动核对",
	},
	{
		Method: "POST", Path: "/api/portal/orders/:id/continue", Title: "逾期订单续付",
		Reason: "续付会新建订单，与幂等号语义冲突；请换一个新的 client_order_no 重新下单",
	},
	{
		Method: "GET", Path: "/api/portal/orders/:id/qrcode", Title: "获取支付二维码图片",
		Reason: "二维码原值已在创建订单的响应里返回，请自行渲染，不要把支付页域名下沉到客户端",
	},
	{
		Method: "POST", Path: "/api/user/redeems/check", Title: "预校验兑换码是否可用",
		Reason: "会变成批量试码的接口（成败三态可区分，等于给了码状态的查询机）。" +
			"请直接兑换：失败时 redeem_invalid / redeem_used / redeem_expired 已经能区分原因",
	},
	{
		Method: "POST", Path: "/api/user/files", Title: "上传临时文件",
		Reason: "临时上传是独立攻击面（全局日限/72h 临时存储），本期不开放。" +
			"需要长期存储的接入方请使用 `POST /api/user/storage/files`（按用户组分配容量与有效期）。" +
			"例外：头像上传（`POST /api/user/me/avatar`）不受此限 —— 服务端转码为固定" +
			"128×128 data URL 直接覆盖用户标量，不落对象存储、无配额与临时存储，攻击面已消解",
	},
	{
		Title: "应用的新建、改名、停用、品牌与公告维护",
		Reason: "由平台管理员在管理后台配置。接入方可读 `GET /api/user/apps` 拿到自己" +
			"可用的应用清单，并用 `GET /api/apps/:slug/profile`、`GET /api/apps/:slug/notices`、" +
			"`GET /api/apps/:slug/release` 分别读取该应用对外的品牌与维护状态、生效公告、最近发布",
	},
}
