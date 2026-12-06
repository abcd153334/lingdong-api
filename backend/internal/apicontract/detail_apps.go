package apicontract

var detailApps = map[string]Detail{
	"apps.profile": {
		Params: []Param{
			path("slug", "应用标识（终端内置的那个串，不是应用名称）"),
		},
		Returns: []Return{
			ret("slug", TypeString, "应用标识（可用于校验拿到的是不是同一个应用）"),
			ret("brand.display_name", TypeString, "展示名称").
				WithNote("未配置时已回落为应用名称，可直接展示"),
			ret("brand.tagline", TypeString, "一句话标语；未配置为空串"),
			ret("brand.intro", TypeString, "简介；未配置为空串"),
			ret("brand.logo_url", TypeString, "图标地址；未配置为空串").
				WithNote("空串不表示加载失败，终端应回落到自己的默认图，不要重试"),
			ret("brand.contact_name", TypeString, "客服/联系人名称；未配置为空串"),
			ret("brand.contact_email", TypeString, "联系邮箱；未配置为空串"),
			ret("brand.support_url", TypeString, "帮助与支持地址；未配置为空串"),
			ret("brand.privacy_url", TypeString, "隐私政策地址；未配置为空串"),
			ret("brand.terms_url", TypeString, "服务条款地址；未配置为空串"),
			ret("maintenance.enabled", TypeBoolean, "是否处于维护模式"),
			ret("maintenance.message", TypeString, "维护提示文案；未配置为空串").
				WithNote("空串时请展示你自己的默认文案，不要把空字符串弹给用户"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在；标识格式不合法也返回此码（不区分，避免枚举）"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"slug": "default",
			"brand": map[string]any{
				"display_name": "灵动", "tagline": "一句话标语", "intro": "简介",
				"logo_url": "", "contact_name": "客服", "contact_email": "support@example.com",
				"support_url": "", "privacy_url": "", "terms_url": "",
			},
			"maintenance": map[string]any{"enabled": false, "message": ""},
		},
		TrialRisk: RiskSafe,
	},

	"apps.notices": {
		Params: []Param{
			path("slug", "应用标识（终端内置的那个串，不是应用名称）"),
		},
		Returns: []Return{
			ret("notices[].id", TypeInteger, "公告 ID"),
			ret("notices[].title", TypeString, "公告标题"),
			ret("notices[].content", TypeString, "公告正文（纯文本，按原样展示）"),
			ret("notices[].level", TypeString, "级别：`info` / `warn` / `critical`").
				WithNote("只用于决定提示样式；`critical` 应显著区别于 `info`，不要只改颜色"),
			ret("notices[].starts_at", TypeString, "生效开始时间（RFC3339）；`null` 表示立即生效"),
			ret("notices[].ends_at", TypeString, "失效时间（RFC3339）；`null` 表示长期有效"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在；标识格式不合法也返回此码（不区分，避免枚举）"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"notices": []any{map[string]any{
				"id": 12, "title": "本周末维护", "content": "周六 02:00–04:00 暂停服务",
				"level": "info", "starts_at": nil, "ends_at": nil,
			}},
		},
		TrialRisk: RiskSafe,
	},

	"apps.release": {
		Params: []Param{
			path("slug", "应用标识（终端内置的那个串，不是应用名称）"),
		},
		Returns: []Return{
			ret("release.version", TypeString, "最新已发布版本号；无已发布版本时 `release` 为 `null`"),
			ret("release.release_notes", TypeString, "更新说明"),
			ret("release.download_url", TypeString, "下载地址"),
			ret("release.force_update", TypeBoolean, "是否强制更新").
				WithNote("为 true 时请阻断旧版本继续使用，不要只弹一个可关闭的提示"),
			ret("release.published_at", TypeString, "发布时间（RFC3339）"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在；标识格式不合法也返回此码（不区分，避免枚举）"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"release": map[string]any{
				"version": "1.4.0", "release_notes": "修复若干问题",
				"download_url": "https://dl.example.com/app-1.4.0.apk",
				"force_update": false, "published_at": "2026-11-01T10:00:00Z",
			},
		},
		TrialRisk: RiskSafe,
	},

	"apps.site": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
		},
		Returns: []Return{
			ret("enabled", TypeBoolean, "官网是否上线；false 时只返回 brandName"),
			ret("brand.name", TypeString, "品牌展示名（来自应用品牌）"),
			ret("brand.logoUrl", TypeString, "品牌 Logo 绝对地址"),
			ret("hero.media.videoUrl", TypeString, "首屏背景视频绝对地址"),
			ret("hero.media.videoPosterUrl", TypeString, "首屏视频封面绝对地址"),
			ret("gallery[].videoUrl", TypeString, "作品视频绝对地址；空表示图片作品"),
			ret("tutorials[].url", TypeString, "教程地址"),
			ret("download.windowsUrl", TypeString, "Windows 下载地址；优先官网覆盖值，其次最新版本"),
			ret("download.version", TypeString, "最新已发布版本号"),
			ret("seo.title", TypeString, "SEO 标题"),
			ret("images", TypeObject, "页面图位覆盖 map（key → {url, alt}）"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"enabled": true,
			"brand": map[string]any{
				"name": "灵动", "tagline": "一句话标语", "description": "简介",
				"logoUrl":    "https://api.example.com/api/icons/b/logo",
				"faviconUrl": "https://api.example.com/api/apps/default/assets/01H...",
			},
			"download": map[string]any{
				"windowsUrl": "https://dl.example.com/app.exe", "macUrl": "",
				"version": "1.4.0", "releaseNotes": "修复若干问题",
			},
			"seo":    map[string]any{"title": "灵动", "description": "简介", "ogImageUrl": ""},
			"images": map[string]any{},
		},
		TrialRisk: RiskSafe,
	},
	"apps.asset": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("assetID", "媒资 ID（管理台上传后返回）"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("file_not_found", "媒资不存在"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
		},
		TrialRisk: RiskSafe,
	},

	"apps.list": {
		Returns: []Return{
			ret("items[].app_id", TypeInteger, "应用 ID"),
			ret("items[].slug", TypeString, "应用标识（用于签发托管密钥的路径段）"),
			ret("items[].name", TypeString, "应用名称"),
			ret("items[].key_id", TypeInteger, "当前托管密钥的 ID"),
			ret("items[].key_prefix", TypeString, "密钥前缀（可直接展示，不含秘密）"),
			ret("items[].scopes", TypeArray, "该密钥具备的权限点"),
			ret("items[].created_at", TypeString, "密钥签发时间（RFC3339）"),
			ret("items[].rotated_at", TypeString, "最近一次轮换时间，未轮换为 null"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"items": []any{map[string]any{
				"app_id": 7, "slug": "default", "name": "默认应用",
				"key_id": 42, "key_prefix": "ld-abc123", "scopes": []any{"billing:write"},
			}},
		},
		TrialRisk: RiskSafe,
	},

	"apps.local_models": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
		},
		Returns: []Return{
			ret("app_slug", TypeString, "应用标识"),
			ret("allowed", TypeBoolean, "当前用户是否可使用自定义模型"),
			ret("mode", TypeString, "策略模式：off / all / group"),
			ret("min_group", TypeString, "mode=group 时的最低用户组；其它模式为空串"),
			ret("current_group", TypeString, "当前用户的用户分组"),
			ret("reason", TypeString, "判定原因").WithNote("disabled / all / group_reached / group_not_reached / config_invalid"),
			ret("updated_at", TypeString, "应用行的最后更新时间（RFC3339）；零值时不出现"),
			ret("unlock", TypeObject, "分组解锁进度").WithNote(
				"仅 mode=group 且未达标时出现：required_group / required_threshold / total_paid / remaining / percent / levels；levels[] 含 group/threshold/discount/reached/current"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该应用标识不存在"),
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"app_slug": "default", "allowed": false, "mode": "group",
			"min_group": "vip", "current_group": "default",
			"reason": "group_not_reached", "updated_at": "2026-12-05T10:00:00Z",
		},
		TrialRisk: RiskSafe,
	},

	"apps.local_models_stream": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
		},
		Returns: []Return{
			ret("event", TypeString, "事件名").WithNote("policy / ping"),
			ret("data", TypeObject, "事件数据").WithNote(
				"policy 事件与 GET /api/user/apps/:slug/local-models 相同；ping 无业务数据"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该应用标识不存在"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		RespExample: map[string]any{
			"event": "policy",
			"data": map[string]any{
				"app_slug": "default", "allowed": false, "mode": "group",
				"min_group": "vip", "current_group": "default", "reason": "group_not_reached",
			},
		},
		TrialRisk: RiskSafe,
	},

	"apps.hosted_key": {
		Params: []Param{
			path("slug", "应用标识"),
			body("rotate", TypeBoolean, ReqOptional, "是否换成一把新密钥").
				WithDefault("false").
				WithNote("true 时立即签发新明文，**旧明文立即失效**（无重叠窗口）——" +
					"必须先分发新钥、确认生效后再轮换；false 且已持有可用钥时返回**实时明文**（解密回显）").
				WithExample(false),
			body("name", TypeString, ReqOptional, "密钥备注名").
				WithNote("只在首次签发时生效，轮换不改名").WithExample("生产环境"),
		},
		Returns: []Return{
			ret("app.id", TypeInteger, "应用 ID"),
			ret("app.slug", TypeString, "应用标识"),
			ret("app.name", TypeString, "应用名称"),
			ret("key.id", TypeInteger, "密钥 ID"),
			ret("key.prefix", TypeString, "密钥前缀"),
			ret("key.scopes", TypeArray, "该密钥具备的权限点（由契约派生，不可自定义）"),
			ret("key.created", TypeBoolean, "本次是否**新建**了密钥"),
			ret("key.rotated", TypeBoolean, "本次是否执行了轮换"),
			ret("key.issued_at", TypeString, "密钥签发时间"),
			ret("key.status", TypeInteger, "1 启用 / 2 禁用").
				WithNote("2 的唯一成因是 `admin_block`（管理员封禁）：被封的钥**不**回显明文、轮换**不会**解禁"),
			ret("key.expired_at", TypeString, "有效期").
				WithNote("**恒为 `null`**：托管密钥永不过期（字段保留为兼容）"),
			ret("key.amount_limit", TypeInteger, "消费上限（微）；0 = 不限制").
				WithNote("顶额且余额充足时会自动上调，硬顶为账户余额"),
			ret("key.used", TypeInteger, "该密钥累计消费（微）"),
			ret("key.rpm_limit", TypeInteger, "每分钟请求上限；0 = 不限制"),
			ret("key.previous_expires_at", TypeString, "上一把明文的最后可用时间（RFC3339）").
				WithNote("**恒为 `null`**：轮换无重叠窗口（旧明文轮换即失效），字段保留为兼容"),
			ret("plaintext", TypeString, "密钥明文").
				WithNote("**恒非空**（可用钥）：首签 = 新明文；已持有 = 解密回显。" +
					"每次明文交付都写 key.reveal 审计。取回是补救通道，接入方仍应在本地持久化凭证"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "应用标识不存在；或应用已停用且你**尚未**持有该应用的密钥"+
				"（两者合并返回，避免用两次请求枚举平台应用）"),
			errCode("session_required", "本端点只接受登录会话票，API 密钥不可用"),
			errCode("forbidden", "该应用已关闭自助签发（**只挡首次接入**；已持有密钥的轮换不受影响）"),
			errCode("invalid_param", "请求体不是合法 JSON"),
			errCode("key_rotate_busy", "另一个并发请求**已经完成**轮换并拿到新明文；你手里的旧明文（若在用）已作废。**不要重试**——先确认对方的分发已完成，或用 rotate=false 取回当前明文"),
			errCode("key_rotate_blocked", "该钥已被平台封禁：轮换与明文回显都被拒绝，需要平台解锁"+
				"；**409 而非 401** —— 你的登录会话是有效的，冲突在目标钥的状态上"),
			errCode("service_unavailable", "平台未声明任何写权限点，或密钥密文无法解密（部署/存储问题）"),
			errCode("internal_error", "服务端异常"),
		},
		ReqExample: map[string]any{"rotate": false, "name": "生产环境"},
		RespExample: map[string]any{
			"app": map[string]any{"id": 7, "slug": "default", "name": "默认应用"},
			"key": map[string]any{
				"id": 42, "prefix": "ld-abc123", "created": false, "rotated": false,
				"issued_at": "2026-11-03T10:00:00Z", "status": 1,
				"expired_at": nil, "amount_limit": 100000000,
				"previous_expires_at": nil,
				"used":                5000000, "rpm_limit": 600,
			},
			"plaintext": "ld-abc123def456",
		},
		SessionWhy: WhyKeyIssue,
	},
}
