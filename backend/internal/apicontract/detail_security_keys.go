package apicontract

import "lingdong-api/internal/pkg/modality"

var detailSecurityKeys = map[string]Detail{
	// ==================== 托管密钥自举（仅托管密钥） ====================
	//
	// 这两条的目标行由**鉴权时命中的那把钥**决定，请求里没有任何 id 参数 ——
	// 这是"不存在越权面"的结构性保证。对照 controller/user_key_self.go。

	"keys.self_rotate": {
		Returns: []Return{
			ret("key.id", TypeInteger, "密钥 ID"),
			ret("key.prefix", TypeString, "新的密钥前缀"),
			ret("key.scopes", TypeArray, "该密钥换到的权限点（契约 ∩ 平台策略）").
				WithNote("平台关掉 billing:write 时，轮换后该权限点会被裁掉 —— 配置说不要就是不要"),
			ret("key.status", TypeInteger, "1 启用 / 2 禁用").
				WithNote("2 的唯一成因是 `admin_block`（管理员封禁）：直接返回 401 key_disabled，不返回明文"),
			ret("key.expired_at", TypeString, "有效期").
				WithNote("**恒为 `null`**：托管密钥永不过期（字段保留为兼容）"),
			ret("key.previous_expires_at", TypeString, "上一把明文的最后可用时间（RFC3339）").
				WithNote("**恒为 `null`**：轮换无重叠窗口（旧明文轮换即失效），字段保留为兼容。" +
					"接入方必须在本地持久化凭证，丢了经 apps.hosted-key 重新取回"),
			ret("key.amount_limit", TypeInteger, "消费上限（微）；0 = 不限制"),
			ret("key.used", TypeInteger, "该密钥累计消费（微）"),
			ret("key.rpm_limit", TypeInteger, "每分钟请求上限；0 = 不限制"),
			ret("plaintext", TypeString, "新的密钥明文").
				WithNote("**恒非空**（每次轮换都生成新钥）。明文只返回给发起调用的这个实例"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少凭证，或用的是会话票/自建 KEY（本端点只认应用托管密钥）"),
			errCode("scope_denied", "凭证是一把**自建** API KEY，不是托管密钥"),
			errCode("key_disabled", "该钥已被平台封禁，轮换不会解除；请停止重试并联系平台"),
			errCode("key_rotate_busy", "另一个并发请求**已经完成**轮换并拿到新明文——你用来鉴权的这把旧明文已随之作废。**不要重试**：重试会在鉴权阶段 401；从对方的分发通道取新明文，或用会话票经签发端点（rotate=false）取回当前明文"),
			errCode("invalid_api_key", "该钥已不存在（鉴权后到轮换前被拆除）"),
			errCode("service_unavailable", "平台未声明任何写权限点，无法签发（部署配置问题）"),
			errCode("rate_limited", "超过该钥的 RPM/并发上限"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"key": map[string]any{
				"id": 42, "prefix": "ld-new789", "scopes": []any{"file:write", "task:write"},
				"status": 1, "expired_at": nil,
				"previous_expires_at": nil,
				"amount_limit":        100000000, "used": 5000000, "rpm_limit": 600,
			},
			"plaintext": "ld-new789abc",
		},
		// 浏览器无法提供托管密钥（只有会话 Cookie），文档页不提供试运行。
		SessionWhy: WhyHostedKey,
	},

	"keys.health": {
		Returns: []Return{
			ret("server_time", TypeString, "服务器当前时间（RFC3339）").
				WithNote("用它对齐服务器时间，不依赖调用方本机时钟"),
			ret("key.id", TypeInteger, "密钥 ID"),
			ret("key.prefix", TypeString, "密钥前缀"),
			ret("key.status", TypeInteger, "1 启用 / 2 禁用").
				WithNote("本端点只验明文、不看状态，所以**被禁用的钥也能查**它。这是它与数据端点的分界：它只解释原因，不放行任何调用"),
			ret("key.disabled_reason", TypeString, "禁用成因").
				WithNote("`admin_block` = 平台封禁（轮换不会解除，需联系平台）；空串 = 启用中。" +
					"闲置超期机制已移除（2026-12-02 起），不会再出现 `expired`"),
			ret("key.via_previous", TypeBoolean, "本次是否用**上一代明文**鉴权").
				WithNote("**恒为 `false`**：轮换无重叠窗口（字段保留为兼容）"),
			ret("key.expired_at", TypeString, "有效期；**恒为 `null`**（托管密钥永不过期，字段保留为兼容）"),
			ret("key.expires_in_seconds", TypeInteger, "距有效期末尾的秒数").
				WithNote("**恒为 `null`**（字段保留为兼容）"),
			ret("key.previous_expires_at", TypeString, "上一代明文的最后可用时间").
				WithNote("**恒为 `null`**：轮换无重叠窗口，旧明文轮换即失效（字段保留为兼容）"),
			ret("key.previous_expires_in_seconds", TypeInteger, "窗口剩余秒数").
				WithNote("**恒为 `null`**（字段保留为兼容）"),
			ret("key.scopes", TypeArray, "该密钥具备的权限点"),
			ret("key.allow_ips", TypeArray, "IP 白名单；空数组 = 不限制").
				WithNote("本端点**不校验 IP**，所以被 401 key_ip_denied 拒绝时也能查到这里，确认是不是白名单的问题"),
			ret("key.amount_limit", TypeInteger, "消费上限（微）；0 = 不限制"),
			ret("key.used", TypeInteger, "该密钥累计消费（微）"),
			ret("key.rpm_limit", TypeInteger, "每分钟请求上限；0 = 不限制"),
			ret("key.created_at", TypeString, "签发时间"),
			ret("key.reset_secret_at", TypeString, "最近一次轮换时间；`null` = 从未轮换"),
			ret("account.status", TypeInteger, "账号状态；1 正常 / 2 停用").
				WithNote("为 2 时**所有**调用都会被 403 `forbidden` 拒绝，与本钥无关"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少凭证，或用的是会话票/自建 KEY（本端点只认应用托管密钥）"),
			errCode("scope_denied", "凭证是一把**自建** API KEY，不是托管密钥"),
			errCode("invalid_api_key", "这把明文不对应任何密钥（含已被删除）"),
			errCode("rate_limited", "超过本端点的轮询频率上限"),
			errCode("service_unavailable", "认证依赖（数据库）暂时不可用，退避重试"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"server_time": "2026-11-03T22:30:00Z",
			"key": map[string]any{
				"id": 42, "prefix": "ld-abc123", "status": 1, "disabled_reason": "",
				"via_previous": false,
				"expired_at":   nil, "expires_in_seconds": nil,
				"previous_expires_at": nil, "previous_expires_in_seconds": nil,
				"scopes": []any{"file:write", "task:write"}, "allow_ips": []any{},
				"amount_limit": 100000000, "used": 5000000, "rpm_limit": 600,
				"created_at": "2026-05-02T10:00:00Z", "reset_secret_at": nil,
			},
			"account": map[string]any{"status": 1},
		},
		SessionWhy: WhyHostedKey,
	},

	// ==================== 安全（10 条，仅会话票） ====================
	//
	// 对照：controller/user_api.go（UserLogout / UserChangePassword /
	// UserRevokeSession / UserRevokeAllSessions）、controller/session.go（ListSessions）、
	// controller/mfa.go（MFA 5 条）。

	"security.logout": {
		NoData: true,
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的会话票"),
			errCode("session_required", "API 密钥不能用于本端点"),
		},
		SessionWhy: WhySession,
	},

	"security.password_change": {
		Params: []Param{
			body("old_password", TypeString, ReqRequired, "当前密码").WithExample("Passw0rd!"),
			body("new_password", TypeString, ReqRequired, "新密码").
				WithNote("成功后该账号的**全部**会话失效（含当前），必须重新登录").
				WithExample("NewPassw0rd!"),
		},
		Returns: []Return{
			ret("revoked_all", TypeBoolean, "恒为 true：表示已撤销全部会话").
				WithNote("客户端应把它当作「请重新登录」的信号，而不是可选项"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 old_password 或 new_password"),
			errCode("invalid_credential", "当前密码错误"),
			errCode("weak_password", "新密码强度不足"),
			errCode("session_required", "API 密钥不能改密"),
		},
		ReqExample:  map[string]any{"old_password": "Passw0rd!", "new_password": "NewPassw0rd!"},
		RespExample: map[string]any{"revoked_all": true},
		SessionWhy:  WhyCredential,
	},

	"security.contact_code": {
		Params: []Param{
			body("channel", TypeString, ReqRequired, "联系方式类型").WithEnum("email", "sms"),
			body("target", TypeString, ReqRequired, "新的邮箱或手机号").WithLimit("max_len", 254, "≤ 254"),
		},
		Returns: []Return{
			ret("expires_in", TypeInteger, "验证码有效期（秒）"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "channel 或 target 格式不正确"),
			errCode("session_required", "API 密钥不能换绑联系方式"),
			errCode("target_unchanged", "与当前绑定值相同"),
			errCode("bind_method_disabled", "该联系方式未启用"),
			errCode("verify_rate_limited", "发送过于频繁"),
			errCode("verify_unavailable", "发码服务暂不可用"),
		},
		ReqExample:  map[string]any{"channel": "email", "target": "new@example.com"},
		RespExample: map[string]any{"expires_in": 600},
		SessionWhy:  WhyCredential,
	},

	"security.contact_bind": {
		Params: []Param{
			body("channel", TypeString, ReqRequired, "联系方式类型").WithEnum("email", "sms"),
			body("target", TypeString, ReqRequired, "新的邮箱或手机号").WithLimit("max_len", 254, "≤ 254"),
			body("code", TypeString, ReqRequired, "收到的验证码").WithLimit("max_len", 8, "≤ 8"),
		},
		Returns: []Return{
			ret("email", TypeString, "换绑后的邮箱").WithNote("空串表示未绑定"),
			ret("phone", TypeString, "换绑后的手机号").WithNote("空串表示未绑定"),
			ret("revoked_keys", TypeInteger, "被禁用的 API 密钥数量").
				WithNote("换绑会禁用该账号全部密钥（账号接管止血）；大于 0 时请提示用户重建"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "参数缺失或格式不正确"),
			errCode("verify_code_invalid", "验证码错误或已过期"),
			errCode("target_taken", "该联系方式已被其他账号使用"),
			errCode("target_unchanged", "与当前绑定值相同"),
			errCode("session_required", "API 密钥不能换绑联系方式"),
		},
		ReqExample: map[string]any{"channel": "email", "target": "new@example.com", "code": "123456"},
		RespExample: map[string]any{
			"email": "new@example.com", "phone": "", "revoked_keys": 1,
		},
		SessionWhy: WhyCredential,
	},

	"security.sessions_list": {
		Returns: []Return{
			ret("sessions[].id", TypeInteger, "会话 ID（撤销时作为路径参数）"),
			ret("sessions[].current", TypeBoolean, "是否是本次请求所用的会话"),
			ret("sessions[].ip", TypeString, "登录时的出口 IP"),
			ret("sessions[].ua", TypeString, "登录时的 User-Agent"),
			ret("sessions[].created_at", TypeString, "登录时间（RFC3339）"),
			ret("sessions[].last_seen_at", TypeString, "最近一次活动时间"),
			ret("sessions[].expires_at", TypeString, "绝对过期时间"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的会话票"),
			errCode("session_required", "API 密钥不能管理会话"),
		},
		RespExample: map[string]any{
			"sessions": []any{map[string]any{
				"id": 88, "current": true, "ip": "203.0.113.7",
				"ua": "curl/8.4.0", "created_at": "2026-10-28T10:00:00+08:00",
			}},
		},
		SessionWhy: WhySession,
	},

	"security.sessions_revoke_all": {
		Returns: []Return{
			ret("revoked", TypeInteger, "被撤销的会话数量").
				WithNote("包含当前会话；返回后本张票立即失效"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的会话票"),
			errCode("session_required", "API 密钥不能管理会话"),
		},
		RespExample: map[string]any{"revoked": 3},
		SessionWhy:  WhySession,
	},

	"security.sessions_revoke": {
		Params: []Param{
			path("id", "会话 ID（取自设备列表）"),
		},
		NoData: true,
		Errors: []ErrCode{
			errCode("invalid_param", "id 不是正整数"),
			errCode("not_found", "会话不存在、已失效，或不属于当前账号"),
			errCode("session_required", "API 密钥不能管理会话"),
		},
		SessionWhy: WhySession,
	},

	"security.mfa_status": {
		Returns: []Return{
			ret("enabled", TypeBoolean, "是否已开启二次验证"),
			ret("policy", TypeString, "平台策略：是否强制、对哪些角色强制").
				WithEnum("off", "optional", "required_for_admin").
				WithNote("required_for_admin 时管理员访问管理面会被拦到设置页"),
			ret("backup_codes_left", TypeInteger, "剩余可用备份码数量").
				WithNote("接近 0 时应提示重新生成"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的会话票"),
			errCode("session_required", "API 密钥不能查看二次验证状态"),
		},
		RespExample: map[string]any{"enabled": true, "backup_codes_left": 8},
		SessionWhy:  WhyCredential,
	},

	"security.mfa_setup": {
		Params: []Param{
			body("password", TypeString, ReqRequired, "当前账户密码（重认证）").
				WithNote("会话被窃取时，绑定验证器等于把临时劫持变成永久接管"),
		},
		Returns: []Return{
			ret("secret", TypeString, "TOTP 密钥（Base32 明文）").
				WithNote("**只此一次**：之后库里只有密文，任何接口都不会再回显"),
			ret("otpauth_uri", TypeString, "otpauth:// 链接，可直接生成二维码"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的会话票"),
			errCode("invalid_credential", "当前密码错误"),
			errCode("mfa_already_enabled", "二次验证已开启，需先关闭才能重新生成"),
			errCode("session_required", "API 密钥不能操作二次验证"),
		},
		ReqExample: map[string]any{"password": "your-password"},
		RespExample: map[string]any{
			"secret":      "JBSWY3DPEHPK3PXP",
			"otpauth_uri": "otpauth://totp/Example:demo_user?secret=JBSWY3DPEHPK3PXP",
		},
		SessionWhy: WhyCredential,
	},

	"security.mfa_enable": {
		Params: []Param{
			body("code", TypeString, ReqRequired, "用上一步的密钥在验证器里算出的一次性码").
				WithNote("6 位；同一时间步只能消费一次").WithExample("123456"),
			body("password", TypeString, ReqRequired, "当前账户密码（重认证）"),
		},
		Returns: []Return{
			ret("backup_codes", TypeArray, "10 个备份码，每个只能使用一次").
				WithNote("**只此一次**：遗失后只能重新生成，旧码会立即失效"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 code 或 password"),
			errCode("invalid_credential", "当前密码错误"),
			errCode("mfa_code_invalid", "动态码错误"),
			errCode("mfa_already_enabled", "已经开启过"),
			errCode("session_required", "API 密钥不能操作二次验证"),
		},
		ReqExample:  map[string]any{"code": "123456", "password": "your-password"},
		RespExample: map[string]any{"backup_codes": []any{"abcde-fghjk", "lmnop-qrstu"}},
		SessionWhy:  WhyCredential,
	},

	"security.mfa_disable": {
		Params: []Param{
			body("code", TypeString, ReqRequired, "当前动态码或任一未使用的备份码").
				WithExample("123456"),
		},
		NoData: true,
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 code"),
			errCode("mfa_code_invalid", "动态码或备份码错误"),
			errCode("mfa_not_enabled", "当前未开启二次验证"),
			errCode("session_required", "API 密钥不能操作二次验证"),
		},
		ReqExample: map[string]any{"code": "123456"},
		SessionWhy: WhyCredential,
	},

	"security.mfa_backup_codes": {
		Params: []Param{
			body("code", TypeString, ReqRequired, "当前动态码或任一未使用的备份码").
				WithExample("123456"),
		},
		Returns: []Return{
			ret("backup_codes", TypeArray, "10 个新备份码").
				WithNote("**非幂等**：每次调用都会让旧的立即失效，新码只返回这一次"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 code"),
			errCode("mfa_code_invalid", "动态码或备份码错误"),
			errCode("mfa_not_enabled", "当前未开启二次验证"),
			errCode("session_required", "API 密钥不能操作二次验证"),
		},
		ReqExample:  map[string]any{"code": "123456"},
		RespExample: map[string]any{"backup_codes": []any{"k1l2m3n4o5", "p6q7r8s9t0"}},
		SessionWhy:  WhyCredential,
	},

	// ==================== 密钥（7 条，仅会话票） ====================
	//
	// 对照：controller/api_key.go（keyReq / keyItem / parseKeyReq / ownEditableKey）。
	// 注意：这 7 条都对**应用托管密钥**返回 409 hosted_key_managed ——
	// 托管密钥只能由应用自己轮换，门户重置会让应用静默断流。

	"keys.list": {
		Returns: []Return{
			ret("items[].id", TypeInteger, "密钥 ID"),
			ret("items[].key_prefix", TypeString, "密钥前缀（可直接展示）").
				WithNote("列表**永不返回明文**，只给前缀"),
			ret("items[].kind", TypeString, "密钥类型").
				WithEnum("user", "hosted").
				WithNote("hosted 表示由接入应用托管，本组端点对它一律 409"),
			ret("items[].app_id", TypeInteger, "归属应用 ID；0 表示平台直连（门户自建）"),
			ret("items[].scopes", TypeArray, "权限点，只对托管密钥有意义（自建密钥恒为空数组）"),
			ret("items[].name", TypeString, "备注名"),
			ret("items[].group", TypeString, "生效分组（= 账号当前分组）").
				WithNote("密钥不能单独设分组；这里回的是计费侧实际使用的那个值"),
			ret("items[].status", TypeInteger, "状态：1 启用，2 停用"),
			ret("items[].amount_limit", TypeInteger, "额度上限（微）；0 表示不限制"),
			ret("items[].used", TypeInteger, "已消费（微）"),
			ret("items[].models_allowed", TypeArray, "模型白名单；空数组表示不限制"),
			ret("items[].modalities_allowed", TypeArray, "模态白名单；空数组表示不限制"),
			ret("items[].allow_ips", TypeArray, "IP 白名单（CIDR）；空数组表示不限制"),
			ret("items[].rpm_limit", TypeInteger, "每分钟请求上限；0 表示不限制"),
			ret("items[].concurrency_limit", TypeInteger, "并发上限；0 表示不限制"),
			ret("items[].expired_at", TypeString, "过期时间；null 表示永不过期"),
			ret("items[].allow_user_quota_query", TypeBoolean, "是否允许用这把密钥查询账户额度"),
			ret("items[].created_at", TypeString, "创建时间（RFC3339）"),
			ret("items[].reset_secret_at", TypeString, "最近一次重置时间；null 表示从未重置"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的会话票"),
			errCode("session_required", "API 密钥不能列出 API 密钥"),
		},
		RespExample: map[string]any{"items": []any{map[string]any{
			"id": 42, "key_prefix": "ld-abc123", "kind": "user", "app_id": 0,
			"name": "生产环境", "status": 1, "amount_limit": 0, "used": 1250000,
		}}},
		SessionWhy: WhyKeyManage,
	},

	"keys.create": {
		Params: []Param{
			body("name", TypeString, ReqRequired, "备注名").
				WithExample("生产环境").WithLimit("max_len", 30, "≤ 30 字"),
			// 分组已改为**账号**属性：传非空值一律 400 invalid_param。
			// 它同时决定折扣倍率与可用渠道池，能自填=能给自己打折。
			body("group", TypeString, ReqOptional, "分组（已废弃，请勿传）").
				WithNote("分组由账号决定，传非空值返回 invalid_param；生效值见「列出我的 API 密钥」"),
			body("amount_limit", TypeInteger, ReqOptional, "额度上限（**微**，1 单位货币 = 1000000）").
				WithDefault("0").WithNote("0 表示不限制").WithExample(0),
			body("expired_at", TypeString, ReqOptional, "过期日期").
				WithNote("格式 YYYY-MM-DD，服务端按当天 23:59:59 UTC 生效；不传表示永不过期").
				WithExample("2027-12-31").
				WithLimit("pattern", 0, `^\d{4}-\d{2}-\d{2}$`),
			body("models_allowed", TypeArray, ReqOptional, "模型白名单").
				WithNote("空数组表示不限制；传了就只能调这些模型"),
			body("modalities_allowed", TypeArray, ReqOptional, "模态白名单").
				WithEnum(modality.All...).
				WithNote("取值越界直接 400；空数组表示不限制"),
			body("allow_ips", TypeArray, ReqOptional, "IP 白名单（CIDR 或单 IP）").
				WithNote("格式非法直接 400，不会静默丢弃").WithExample([]any{"203.0.113.0/24"}),
			body("rpm_limit", TypeInteger, ReqOptional, "每分钟请求上限").
				WithDefault("0").WithNote("0 表示不限制").WithExample(0),
			body("concurrency_limit", TypeInteger, ReqOptional, "并发上限").
				WithDefault("0").WithNote("0 表示不限制").WithExample(0),
			body("allow_user_quota_query", TypeBoolean, ReqOptional, "是否允许用这把密钥查询账户余额").
				WithDefault("true").WithNote("关掉后 GET /api/user/self 会返回 forbidden").WithExample(true),
		},
		Returns: []Return{
			ret("key", TypeObject, "新密钥的元数据，字段同 keys.list 的 items[]"),
			ret("plaintext", TypeString, "密钥明文").
				WithNote("**只在这条响应里返回一次**，之后只能靠 keys.plaintext 回显"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "name 为空或过长、额度为负、IP 段非法、模态越界、日期格式错"),
			errCode("key_conflict", "连续多次生成的密钥哈希碰撞（极低概率，可重试）"),
			errCode("session_required", "API 密钥不能创建 API 密钥"),
		},
		ReqExample: map[string]any{
			"name": "生产环境", "amount_limit": 0, "rpm_limit": 0,
			"concurrency_limit": 0, "allow_user_quota_query": true,
		},
		RespExample: map[string]any{"plaintext": "ld-abc123def456", "key": map[string]any{"id": 43}},
		SessionWhy:  WhyKeyManage,
	},

	"keys.update": {
		Params: []Param{
			path("id", "密钥 ID"),
			body("name", TypeString, ReqRequired, "备注名（必填：本端点是整体替换）").
				WithExample("生产环境").
				WithLimit("max_len", 30, "≤ 30 字"),
			body("group", TypeString, ReqOptional, "分组（已废弃，请勿传）").
				WithNote("分组由账号决定，传非空值返回 invalid_param"),
			body("amount_limit", TypeInteger, ReqOptional, "额度上限（微）；0 表示不限制").
				WithNote("本端点整体替换：不传会被重置为 0（= 不限制），不是「保持不变」"),
			body("expired_at", TypeString, ReqOptional, "过期日期 YYYY-MM-DD").
				WithNote("不传 = 永不过期"),
			body("models_allowed", TypeArray, ReqOptional, "模型白名单").
				WithNote("不传 = 清空（变成不限制）"),
			body("modalities_allowed", TypeArray, ReqOptional, "模态白名单"),
			body("allow_ips", TypeArray, ReqOptional, "IP 白名单"),
			body("rpm_limit", TypeInteger, ReqOptional, "每分钟请求上限；0 表示不限制"),
			body("concurrency_limit", TypeInteger, ReqOptional, "并发上限；0 表示不限制"),
			body("allow_user_quota_query", TypeBoolean, ReqOptional, "是否允许查询账户余额").
				WithNote("不传 = 恢复默认（允许）"),
		},
		NoData: true,
		Errors: []ErrCode{
			errCode("invalid_param", "字段越界（同 keys.create）"),
			errCode("not_found", "密钥不存在或不属于当前账号"),
			errCode("hosted_key_managed", "该密钥由接入应用托管，请在应用侧轮换"),
			errCode("session_required", "API 密钥不能修改 API 密钥"),
		},
		ReqExample: map[string]any{"name": "生产环境", "amount_limit": 0, "rpm_limit": 60},
		SessionWhy: WhyKeyManage,
	},

	"keys.status": {
		Params: []Param{
			path("id", "密钥 ID"),
			body("status", TypeInteger, ReqRequired, "目标状态").
				WithEnum("1", "2").
				WithNote("1 启用，2 停用；其它值一律 400").WithExample(2),
		},
		NoData: true,
		Errors: []ErrCode{
			errCode("invalid_param", "status 缺失或不等于 1/2"),
			errCode("not_found", "密钥不存在或不属于当前账号"),
			errCode("hosted_key_managed", "该密钥由接入应用托管，停用会让应用立刻断流"),
			errCode("session_required", "API 密钥不能修改 API 密钥"),
		},
		ReqExample: map[string]any{"status": 2},
		SessionWhy: WhyKeyManage,
	},

	"keys.reset": {
		Params: []Param{
			path("id", "密钥 ID"),
		},
		Returns: []Return{
			ret("plaintext", TypeString, "新密钥明文").
				WithNote("**只返回一次**；旧密钥在同一事务里立即失效"),
		},
		Errors: []ErrCode{
			errCode("not_found", "密钥不存在或不属于当前账号"),
			errCode("hosted_key_managed", "该密钥由接入应用托管，重置会让应用立刻 401"),
			errCode("key_conflict", "新密钥哈希碰撞（极低概率，可重试）"),
			errCode("session_required", "API 密钥不能重置 API 密钥"),
		},
		RespExample: map[string]any{"plaintext": "ld-new789xyz"},
		SessionWhy:  WhyKeyManage,
	},

	"keys.plaintext": {
		Params: []Param{
			path("id", "密钥 ID"),
		},
		Returns: []Return{
			ret("plaintext", TypeString, "密钥明文").
				WithNote("只对**本人在门户创建**的密钥有效；托管密钥返回 409"),
		},
		Errors: []ErrCode{
			errCode("not_found", "密钥不存在或不属于当前账号"),
			errCode("hosted_key_managed", "该密钥由接入应用托管：门户不回显它的明文，"+
				"接入方可用会话票调 apps.hosted-key（rotate=false）随时取回"),
			errCode("session_required", "API 密钥不能回显 API 密钥"),
		},
		RespExample: map[string]any{"plaintext": "ld-abc123def456"},
		SessionWhy:  WhyKeyManage,
	},

	"keys.delete": {
		Params: []Param{
			path("id", "密钥 ID"),
		},
		NoData: true,
		Errors: []ErrCode{
			errCode("not_found", "密钥不存在、已删除，或不属于当前账号"),
			errCode("hosted_key_managed", "该密钥由接入应用托管，删除会让应用立刻断流"),
			errCode("session_required", "API 密钥不能删除 API 密钥"),
		},
		SessionWhy: WhyKeyManage,
	},
}
