package apicontract

var detailAuthAccount = map[string]Detail{
	// ==================== 认证（6 条，无凭证） ====================
	//
	// 对照：controller/auth.go（registerReq / loginReq / loginMFAReq /
	// resetVerifyReq / resetPasswordReq）+ controller/user_api.go（token 形态出口）。
	// 数据来源：service/auth、service/verify。

	"auth.capabilities": {
		Returns: []Return{
			ret("register_mode", TypeString, "注册模式").WithNote("open 开放 / invite_only 需邀请码 / closed 关闭"),
			ret("invite_required", TypeBoolean, "注册是否必须邀请码"),
			ret("contact_verify", TypeString, "注册时联系方式是否必须验证").WithNote("required / off"),
			ret("contact_channels", TypeArray, "平台允许使用的联系方式").
				WithNote("元素为 email / sms；只表示平台允许，**不代表已配置好发送服务**；恒为数组"),
			ret("available_contact_channels", TypeArray, "实际生效的联系方式").
				WithNote("平台允许且已配置好发送服务；按优先级排序（当前短信优先），**首项即默认**；恒为数组，不会返回 null。注册/找回页应只展示这些"),
			ret("captcha_register", TypeString, "注册场景的人机验证策略").WithNote("恒为 always"),
			ret("captcha_login", TypeString, "登录场景的人机验证策略").WithNote("always / after_fails / off"),
			ret("captcha_reset", TypeString, "找回密码场景的人机验证策略").WithNote("恒为 always"),
			ret("login_fail_threshold", TypeInteger, "连续失败多少次后登录需要人机验证"),
			ret("email_enabled", TypeBoolean, "邮箱方式是否已配置好（能真的发出邮件）").
				WithNote("换绑入口据此放行；与注册时允许的联系方式无关"),
			ret("sms_enabled", TypeBoolean, "短信方式是否已配置好（能真的发出短信）").
				WithNote("换绑入口据此放行；与注册时允许的联系方式无关"),
			ret("contact_bind_enabled", TypeBoolean, "换绑接口是否可用（至少一种方式真的能发）").
				WithNote("仅看是否配置好发送服务，不受 contact_channels 限制"),
			ret("custom_topup_enabled", TypeBoolean, "是否允许自定义金额充值"),
			ret("redeem_enabled", TypeBoolean, "是否支持兑换码兑换"),
			ret("min_topup", TypeInteger, "自定义充值的最小金额（微）"),
			ret("usage_default_window_days", TypeInteger, "用量查询不传时间时的默认窗口（天）"),
		},
		Errors: []ErrCode{
			errCode("rate_limited", "请求过于频繁"),
		},
		RespExample: map[string]any{
			"register_mode": "open", "invite_required": false,
			"contact_verify": "off", "contact_channels": []any{"email"},
			"available_contact_channels": []any{"sms", "email"},
			"captcha_register":           "always", "captcha_login": "after_fails", "captcha_reset": "always",
			"login_fail_threshold": 5, "email_enabled": true, "sms_enabled": false,
			"contact_bind_enabled": true, "custom_topup_enabled": true, "redeem_enabled": true,
			"min_topup": 1000000, "usage_default_window_days": 30,
		},
		TrialRisk: RiskSafe,
	},

	"auth.captcha": {
		Params: []Param{
			query("scene", TypeString, ReqRequired, "验证码场景").
				WithEnum("register", "login", "password_reset").WithExample("register"),
		},
		Returns: []Return{
			ret("id", TypeString, "挑战 ID，随后续提交放在 captcha_id 字段").
				WithNote("与图片在同一次响应里配对下发，不依赖 Cookie"),
			ret("image", TypeString, "验证码图片（data:image/png;base64 形式）").
				WithNote("直接放进 <img src> 即可；每次调用都是新挑战，不要缓存"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "scene 不在枚举内"),
			errCode("captcha_unavailable", "验证码服务暂不可用"),
		},
		RespExample: map[string]any{
			"id": "cap_xxxxxxxx", "image": "data:image/png;base64,iVBORw0KGgo...",
		},
		TrialRisk: RiskSafe,
	},

	"auth.register_contact_code": {
		Params: []Param{
			body("channel", TypeString, ReqRequired, "验证码通道").
				WithEnum("email", "sms").WithDefault("email").WithExample("email"),
			body("target", TypeString, ReqRequired, "接收验证码的邮箱或手机号").
				WithNote("必须与 channel 匹配；注册提交时 target 必须与本字段一致").WithExample("demo@example.com"),
		},
		Returns: []Return{
			ret("expires_in", TypeInteger, "验证码有效期（秒）"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 channel 或 target"),
			errCode("verify_rate_limited", "同一收件人 60 秒内只发一次；同 IP 每小时上限 20 次"),
			errCode("bind_method_disabled", "该联系方式不在平台启用范围内，或未配置发送服务"),
			errCode("verify_unavailable", "验证码服务暂不可用"),
		},
		ReqExample:  map[string]any{"channel": "email", "target": "demo@example.com"},
		RespExample: map[string]any{"expires_in": 600},
		TrialRisk:   RiskConfirm,
	},

	"auth.register": {
		Params: []Param{
			body("username", TypeString, ReqRequired, "登录用户名").
				WithExample("demo_user").
				WithLimit("min_len", 3, "3-32 位").
				WithLimit("max_len", 32, "3-32 位"),
			// 联系方式三项是**条件必填**，不是恒必填：
			// contact_verify=off 时注册可以不收联系方式（target 为空即跳过验证），
			// 标成 required 会让接入方以为"不传就 400"，从而硬编码一段没人要的
			// 发码流程 —— 而真实行为是"传了就必须验证，不传就不用"。
			body("channel", TypeString, ReqConditional, "验证码方式").
				WithReq("平台要求验证联系方式时必须传；不传按 email 处理").
				WithEnum("email", "sms").WithDefault("email").WithExample("email"),
			body("target", TypeString, ReqConditional, "接收验证码的邮箱或手机号").
				WithReq("平台要求验证联系方式时必填；必须与 channel 匹配").
				WithNote("传了就一定会校验：未验证的地址绝不入库").
				WithExample("demo@example.com"),
			body("code", TypeString, ReqConditional, "上一步收到的验证码").
				WithReq("传了 target 就必须传").
				WithExample("123456").WithLimit("max_len", 8, "≤ 8 位"),
			body("password", TypeString, ReqRequired, "登录密码").
				WithNote("强度不足返回 weak_password").WithExample("Passw0rd!"),
			body("confirm_password", TypeString, ReqRequired, "确认密码，必须与 password 一致").
				WithExample("Passw0rd!"),
			body("aff_code", TypeString, ReqOptional, "邀请码").
				WithNote("非法邀请码静默忽略，不影响注册结果"),
			body("agreed", TypeBoolean, ReqRequired, "是否已阅读并同意服务协议").
				WithNote("传 false 返回 agreement_required").WithExample(true),
			body("captcha_id", TypeString, ReqOptional, "图形验证码 ID").
				WithNote("先 GET /api/user/captcha?scene=register 取 {id, image}；未传返回 captcha_required"),
			body("captcha_answer", TypeString, ReqOptional, "图形验证码答案（图上的 5 位数字）").
				WithExample("37105").WithLimit("max_len", 5, "5 位"),
		},
		Returns: []Return{
			ret("id", TypeInteger, "新账号的 ID"),
			ret("username", TypeString, "用户名（原样回显）"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "必填字段缺失，或密码与确认密码不一致"),
			errCode("username_taken", "用户名已被占用"),
			errCode("email_taken", "该邮箱已注册"),
			errCode("target_taken", "该手机号已注册"),
			errCode("verify_code_invalid", "验证码错误或已过期"),
			errCode("verify_rate_limited", "验证码发送过于频繁"),
			errCode("contact_verify_required", "平台要求验证联系方式，但未传 target 或 code"),
			errCode("bind_method_disabled", "所选联系方式未启用"),
			errCode("captcha_required", "当前策略要求人机验证，但未提供"),
			errCode("captcha_invalid", "人机验证未通过或已过期"),
			errCode("weak_password", "密码强度不足"),
			errCode("agreement_required", "未同意服务协议"),
			errCode("register_closed", "平台已关闭自主注册"),
			errCode("invite_required", "当前仅允许邀请注册"),
		},
		ReqExample: map[string]any{
			"username": "demo_user", "channel": "email", "target": "demo@example.com",
			"code": "123456", "password": "Passw0rd!", "confirm_password": "Passw0rd!",
			"agreed": true,
		},
		RespExample: map[string]any{"id": 10001, "username": "demo_user"},
		TrialRisk:   RiskConfirm,
	},

	"auth.login": {
		Params: []Param{
			body("account", TypeString, ReqRequired, "用户名").
				WithNote("也接受邮箱或手机号，取决于平台的登录方式配置").WithExample("demo_user"),
			body("password", TypeString, ReqRequired, "登录密码").WithExample("Passw0rd!"),
			body("captcha_id", TypeString, ReqOptional, "图形验证码 ID").
				WithNote("策略为 always 或连续失败达阈值时要求；服务端要求而未带会返回 captcha_required，取图后重试"),
			body("captcha_answer", TypeString, ReqOptional, "图形验证码答案（5 位数字）"),
		},
		Returns: []Return{
			ret("token", TypeString, "会话票（桌面/CLI 为 `lds_` 前缀；`X-LD-Auth-Mode: web` 时为 `lda_` 会话引用令牌），后续请求放在 Authorization: Bearer 里").
				WithNote("已开启二次验证时**不下发**，改为返回 mfa_required + challenge；`X-LD-Auth-Mode: cookie` 仅同源 Web 使用，不返回 token"),
			ret("token_type", TypeString, "恒为 Bearer"),
			ret("expires_in", TypeInteger, "会话有效期（秒）").
				WithNote("mfa_required=true 时表示挑战的有效期"),
			ret("user", TypeObject, "账号信息，字段同 GET /api/user/self").
				WithNote("mfa_required=true 时不返回"),
			ret("mfa_required", TypeBoolean, "是否需要第二步二次验证"),
			ret("challenge", TypeString, "二次验证挑战票据，传给 POST /api/user/login/mfa").
				WithNote("一次性，绑本次调用的出口 IP"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 account 或 password"),
			errCode("invalid_credential", "账号或密码错误"),
			errCode("user_disabled", "账号已被停用"),
			errCode("captcha_required", "当前需要人机验证但未提供"),
			errCode("captcha_invalid", "人机验证未通过"),
			errCode("rate_limited", "登录过于频繁"),
			errCode("auth_unavailable", "认证服务暂不可用"),
		},
		ReqExample: map[string]any{"account": "demo_user", "password": "Passw0rd!"},
		RespExample: map[string]any{
			"token": "lds_xxxxxxxxxxxx", "token_type": "Bearer", "expires_in": 604800,
		},
		TrialRisk: RiskConfirm,
	},

	"auth.login_mfa": {
		Params: []Param{
			body("challenge", TypeString, ReqRequired, "第一步返回的挑战票据").
				WithNote("一次性；挑战过期后必须重新登录").WithExample("mfc_xxxxxxxx"),
			body("code", TypeString, ReqRequired, "6 位动态码，或 10 位备份码").
				WithNote("同一个输入框，服务端自己分辨").WithExample("123456"),
		},
		Returns: []Return{
			ret("token", TypeString, "会话票（桌面/CLI 为 `lds_`；`X-LD-Auth-Mode: web` 时为 `lda_`）"),
			ret("token_type", TypeString, "恒为 Bearer"),
			ret("expires_in", TypeInteger, "会话有效期（秒）"),
			ret("user", TypeObject, "账号信息，字段同 GET /api/user/self"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 challenge 或 code"),
			errCode("mfa_challenge_expired", "挑战已过期、已被使用，或不是同 IP 发起"),
			errCode("mfa_code_invalid", "动态码或备份码错误"),
			errCode("user_disabled", "账号已被停用"),
		},
		ReqExample:  map[string]any{"challenge": "mfc_xxxxxxxx", "code": "123456"},
		RespExample: map[string]any{"token": "lds_xxxxxxxxxxxx", "token_type": "Bearer", "expires_in": 604800},
		TrialRisk:   RiskConfirm,
	},

	"auth.reset_contact_code": {
		Params: []Param{
			body("channel", TypeString, ReqRequired, "验证码通道").
				WithEnum("email", "sms").WithDefault("email").WithExample("email"),
			body("target", TypeString, ReqRequired, "接收验证码的邮箱或手机号").
				WithExample("demo@example.com"),
			body("captcha_id", TypeString, ReqOptional, "图形验证码 ID").
				WithNote("发码前**恒要求**（scene=password_reset），否则这个端点就是一条免费短信通道"),
			body("captcha_answer", TypeString, ReqOptional, "图形验证码答案（5 位数字）"),
		},
		Returns: []Return{
			ret("expires_in", TypeInteger, "验证码有效期（秒）").
				WithNote("账号不存在时同样返回 200 与本字段，无法据此判断账号是否存在"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 channel 或 target"),
			errCode("captcha_required", "未提供人机验证解"),
			errCode("captcha_invalid", "人机验证未通过"),
			errCode("verify_rate_limited", "同一账号或 IP 发送过于频繁"),
			errCode("bind_method_disabled", "该联系方式不在平台启用范围内，或未配置发送服务"),
			errCode("verify_unavailable", "验证码服务暂不可用"),
			errCode("target_unchanged", "新联系方式与当前一致（换绑场景）"),
		},
		ReqExample:  map[string]any{"channel": "email", "target": "demo@example.com"},
		RespExample: map[string]any{"expires_in": 600},
		TrialRisk:   RiskConfirm,
	},

	"auth.reset_verify": {
		Params: []Param{
			body("channel", TypeString, ReqRequired, "验证码通道").
				WithEnum("email", "sms").WithDefault("email").WithExample("email"),
			body("target", TypeString, ReqRequired, "接收验证码的邮箱或手机号").
				WithExample("demo@example.com"),
			body("code", TypeString, ReqRequired, "收到的验证码").WithExample("123456"),
		},
		Returns: []Return{
			ret("reset_ticket", TypeString, "一次性重置凭据，传给 POST /api/user/password/reset").
				WithNote("只校验不消费：本步不会烧掉验证码，可以重复校验"),
			ret("expires_in", TypeInteger, "凭据有效期（秒）"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 channel / target / code"),
			errCode("verify_code_invalid", "验证码错误或已过期"),
			errCode("verify_rate_limited", "校验过于频繁"),
		},
		ReqExample:  map[string]any{"channel": "email", "target": "demo@example.com", "code": "123456"},
		RespExample: map[string]any{"reset_ticket": "rst_xxxxxxxx", "expires_in": 600},
		TrialRisk:   RiskSafe,
	},

	"auth.reset_password": {
		Params: []Param{
			body("reset_ticket", TypeString, ReqRequired, "上一步拿到的一次性重置凭据").
				WithNote("用一次即失效").WithExample("rst_xxxxxxxx"),
			body("new_password", TypeString, ReqRequired, "新密码").
				WithNote("强度不足返回 weak_password，此时凭据**仍可复用**").WithExample("NewPassw0rd!"),
		},
		NoData:     true,
		ReqExample: map[string]any{"reset_ticket": "rst_xxxxxxxx", "new_password": "NewPassw0rd!"},
		TrialRisk:  RiskConfirm,
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 reset_ticket 或 new_password"),
			errCode("reset_ticket_invalid", "凭据无效、已使用或已过期"),
			errCode("weak_password", "新密码强度不足"),
		},
	},

	// ==================== 账号（3 条） ====================
	//
	// 对照：controller/user_api.go（UserSelf / selfPayload）、
	// controller/user_hosted_key.go（UserAppList / UserHostedKeyIssue）。

	"account.self": {
		Returns: []Return{
			ret("id", TypeInteger, "账号 ID"),
			ret("username", TypeString, "用户名"),
			ret("role", TypeInteger, "角色：1 普通用户，数字越大权限越高"),
			ret("status", TypeInteger, "账号状态：1 正常，2 停用"),
			ret("group", TypeString, "所属分组（决定可用模型与折扣）"),
			ret("group_discount", TypeInteger, "分组折扣，**微比例**（1 单位 = 1e-6；1000000 = 不打折）"),
			ret("group_configured", TypeBoolean, "该分组是否配置过折扣；false 表示按原价"),
			ret("balance", TypeInteger, "可用余额（**微**，1 单位货币 = 1000000）"),
			ret("frozen", TypeInteger, "冻结中的额度（微），任务结束会释放或结算"),
			ret("used", TypeInteger, "累计已消费（微）"),
			ret("request_count", TypeInteger, "累计请求次数"),
			ret("key_count", TypeInteger, "名下 API 密钥数量（**含已停用**）"),
			ret("key_count_enabled", TypeInteger, "其中处于启用状态的数量（status=1）"),
			ret("email", TypeString, "绑定邮箱，未绑定为空串"),
			ret("phone", TypeString, "绑定手机号，未绑定为空串"),
			ret("must_change_password", TypeBoolean,
				"临时口令未改：为 true 时除改密/登出/踢会话外一律 403 password_change_required"),
			ret("auth_channel", TypeString, "本次调用用的凭证类型").
				WithEnum("session", "api_key").
				WithNote("读能力两者一致，写能力不同"),
			ret("session_expires_at", TypeString,
				"当前会话绝对过期时间（RFC3339）；仅会话凭证返回，API KEY 请求省略"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的 Authorization: Bearer"),
			errCode("session_expired", "凭证已过期，请重新登录"),
			errCode("user_disabled", "账号已被禁用"),
			errCode("forbidden", "所用 API 密钥未开启「允许查询账户额度」"),
		},
		RespExample: map[string]any{
			"id": 10001, "username": "demo_user", "balance": 12500000, "frozen": 0,
			"used": 3750000, "key_count": 2, "auth_channel": "api_key",
		},
		TrialRisk: RiskSafe,
	},

	"account.group_progress": {
		Returns: []Return{
			ret("enabled", TypeBoolean, "累计充值自动升级是否开启").
				WithNote("false 时其余字段无意义，客户端应整卡隐藏"),
			ret("manual", TypeBoolean, "分组是否由管理员手工设定").
				WithNote("true 表示不参与自动升降档，客户端不应展示「去充值升级」入口"),
			ret("total_paid", TypeInteger, "累计充值额度（**微**）：已支付充值订单实付 + 兑换码入账"),
			ret("next_group", TypeString, "下一档分组名；已达最高档为空串"),
			ret("remaining", TypeInteger, "距下一档还差的额度（微）；已达最高档为 0"),
			ret("top_threshold", TypeInteger, "最高档门槛（微），即进度条的满刻度"),
			ret("percent", TypeInteger, "0–100 的整体进度（`total_paid / top_threshold`）"),
			ret("levels", TypeArray, "里程碑列表，按门槛升序").
				WithNote("每项 `{group, threshold, discount, storage_mb, retention_days, reached, current}`；" +
					"`discount` 为微比例（1000000 = 不打折），与 `GET /api/user/self` 的 group_discount 同口径；" +
					"`storage_mb/retention_days` 为该档长期存储分配，0 表示未分配；" +
					"`storage_mb` 约束全部长期存储（素材库/对话附件/开放接口文件），`retention_days` 只约束开放接口上传的文件"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的 Authorization: Bearer"),
			errCode("session_expired", "凭证已过期，请重新登录"),
		},
		RespExample: map[string]any{
			"enabled": true, "manual": false, "total_paid": 128000000,
			"next_group": "vip", "remaining": 72000000,
			"top_threshold": 500000000, "percent": 25,
			"levels": []any{
				map[string]any{"group": "default", "threshold": 0, "discount": 1000000, "storage_mb": 5120, "retention_days": 180, "reached": true, "current": false},
				map[string]any{"group": "vip", "threshold": 200000000, "discount": 950000, "storage_mb": 10240, "retention_days": 360, "reached": false, "current": false},
			},
		},
		TrialRisk: RiskSafe,
	},

	"account.avatar_upload": {
		Params: []Param{
			form("file", TypeFile, ReqRequired, "头像图片文件（multipart/form-data 字段）").
				WithNote("PNG/JPEG/WebP，≤2MB；服务端居中裁切为 128×128 WebP 后入库，" +
					"响应 `avatar_url` 即入库值，可直接 `<img src>`"),
		},
		Returns: []Return{
			ret("avatar_url", TypeString, "当前头像（data URL）；与 `GET /api/user/self` 下发的同源"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的 Authorization: Bearer"),
			errCode("session_required", "所用凭证是 API KEY（自建或托管）：头像仅会话票可用，"+
				"请让用户登录后操作（PII 边界与 self 的 avatar_url 置空一致）"),
			errCode("session_expired", "会话票已过期，请重新登录"),
			errCode("file_missing", "请求不是 multipart/form-data 或缺 `file` 字段"),
			errCode("file_empty", "文件内容为空"),
			errCode("file_too_large", "文件超过 2MB（含超限后的 413 语义）"),
			errCode("file_type_unsupported", "只支持 PNG / JPEG / WebP（svg/gif/bmp 一律拒）"),
			errCode("invalid_param", "图片解析失败或编码后仍超限，请换一张"),
		},
		// multipart 端点的"请求示例"是字段占位：真实值是二进制文件，
		// 试运行面板会以文件选择器呈现（<binary> 是 OpenAPI 的约定占位写法）。
		ReqExample: map[string]any{"file": "<binary>"},
		RespExample: map[string]any{
			"avatar_url": "data:image/webp;base64,UklGRhIAAABXRUJQVlA4TAYAAAAvAAAAAAfQ//73v/+BiO/ClQ==",
		},
		TrialRisk:  RiskConfirm,
		SessionWhy: WhySession,
	},

	"account.avatar_delete": {
		Returns: []Return{
			ret("avatar_url", TypeString, "恒为空串；客户端据此回落默认头像").
				WithNote("不是 null：空串表示「确定没有头像」，null 会让接入方误判为字段缺失"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的 Authorization: Bearer"),
			errCode("session_required", "所用凭证是 API KEY（自建或托管）"),
			errCode("session_expired", "会话票已过期，请重新登录"),
		},
		RespExample: map[string]any{"avatar_url": ""},
		TrialRisk:   RiskConfirm,
		SessionWhy:  WhySession,
	},
}
