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
			ret("brand.help_url", TypeString, "帮助文档链接；未配置为空串"),
			ret("brand.web_url", TypeString, "网页端链接；未配置为空串"),
			ret("brand.wechat_qr_url", TypeString, "微信二维码地址；未配置为空串"),
			ret("brand.qq", TypeString, "QQ 号；未配置为空串"),
			ret("brand.icp_filing", TypeString, "ICP 备案；未配置为空串"),
			ret("brand.wangxin_filing", TypeString, "网信算备；未配置为空串"),
			ret("brand.model_filing", TypeString, "模型备案；未配置为空串"),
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
				"help_url": "", "web_url": "", "wechat_qr_url": "", "qq": "", "icp_filing": "",
				"wangxin_filing": "", "model_filing": "",
			},
			"maintenance": map[string]any{"enabled": false, "message": ""},
		},
		TrialRisk: RiskSafe,
	},

	"apps.docs": {
		Params: []Param{
			path("slug", "应用标识（终端内置的那个串，不是应用名称）"),
		},
		Returns: []Return{
			ret("docs[].key", TypeString, "文档标识：terms / privacy / recharge / disclaimer / about"),
			ret("docs[].title", TypeString, "文档标题（固定文案）"),
			ret("docs[].content", TypeString, "生效正文（纯文本/轻量格式；未自定义时为内置模板）"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在；标识格式不合法也返回此码（不区分，避免枚举）"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"docs": []any{map[string]any{
				"key": "terms", "title": "用户协议", "content": "欢迎使用示例应用……",
			}},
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

	"apps.ads": {
		Params: []Param{
			path("slug", "应用标识（终端内置的那个串，不是应用名称）"),
		},
		Returns: []Return{
			ret("ads[].id", TypeInteger, "广告 ID"),
			ret("ads[].slot", TypeString, "广告位：`home_top_banner`（顶部通栏）/ `home_create_cards`（新建项目卡片）"),
			ret("ads[].title", TypeString, "标题与管理名称，同时作为图片 alt"),
			ret("ads[].image_url", TypeString, "图片地址（`/api/icons/` 规则地址，终端按当前 API 基址重基）"),
			ret("ads[].image_width", TypeInteger, "图片自然宽（仅客户端预占位提示，不限制比例/尺寸）；未知为 0"),
			ret("ads[].image_height", TypeInteger, "图片自然高（仅客户端预占位提示，不限制比例/尺寸）；未知为 0"),
			ret("ads[].link_type", TypeString, "链接类型：`none` / `external` / `internal`"),
			ret("ads[].link_url", TypeString, "外链 http(s) 或内链白名单路径；`none` 时为空串"),
			ret("ads[].open_mode", TypeString, "打开方式：`new` / `same`"),
			ret("ads[].platforms", TypeString, "目标平台：`all` / `web` / `desktop`，终端按自身平台过滤"),
			ret("ads[].sort_order", TypeInteger, "排序值，越小越靠前；同值按 id 升序"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在；标识格式不合法也返回此码（不区分，避免枚举）"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"ads": []any{map[string]any{
				"id": 12, "slot": "home_top_banner", "title": "首页顶部活动",
				"image_url":   "https://api.example.com/api/icons/u/abc",
				"image_width": 1920, "image_height": 240,
				"link_type": "external", "link_url": "https://example.com/activity",
				"open_mode": "new", "platforms": "all", "sort_order": 0,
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

	"apps.plugin_catalog": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
		},
		Returns: []Return{
			ret("schema", TypeInteger, "目录结构版本号"),
			ret("app", TypeString, "应用标识"),
			ret("updated_at", TypeString, "最近发布时间（RFC3339）；无已发布版本时不出现"),
			ret("packages[].key", TypeString, "插件键（kind:slug）"),
			ret("packages[].kind", TypeString, "类型：skill / agent / node / tool"),
			ret("packages[].slug", TypeString, "插件标识"),
			ret("packages[].display_name", TypeString, "展示名称"),
			ret("packages[].description", TypeString, "简介（最长 500 字符）"),
			ret("packages[].author", TypeString, "作者；未配置时不出现"),
			ret("packages[].icon_url", TypeString, "图标绝对地址；未配置时不出现"),
			ret("packages[].versions[].id", TypeString, "版本记录 ID（用于安装）"),
			ret("packages[].versions[].version", TypeString, "版本号"),
			ret("packages[].versions[].platform", TypeString, "平台：all / win32 / darwin / linux"),
			ret("packages[].versions[].size", TypeInteger, "包体字节数"),
			ret("packages[].versions[].sha256", TypeString, "包体摘要"),
			ret("packages[].versions[].file_name", TypeString, "文件名"),
			ret("packages[].versions[].download_url", TypeString, "包体下载绝对地址"),
			ret("packages[].versions[].published_at", TypeString, "发布时间（RFC3339）"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"schema": 1,
			"app":    "default",
			"packages": []any{map[string]any{
				"key": "skill:demo", "kind": "skill", "slug": "demo",
				"display_name": "示例技能", "description": "示例简介", "author": "官方",
				"icon_url": "https://api.example.com/api/apps/default/assets/01H...",
				"versions": []any{map[string]any{
					"id": "01H...", "version": "1.0.0", "platform": "all",
					"size": 1024, "sha256": "…", "file_name": "demo-1.0.0.zip",
					"download_url": "https://api.example.com/api/apps/default/assets/01H...",
					"published_at": "2026-12-01T10:00:00Z",
				}},
			}},
		},
		TrialRisk: RiskSafe,
	},
	"apps.asset": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("assetID", "插件资产 ID（插件包或图标上传后返回）"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("file_not_found", "资产不存在"),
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

	"apps.works_meta": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
		},
		Returns: []Return{
			ret("categories[].id", TypeString, "分类标识"),
			ret("categories[].name", TypeString, "分类名称（可直接展示）"),
			ret("limits.max_cover_bytes", TypeInteger, "封面大小上限（字节）"),
			ret("limits.max_video_bytes", TypeInteger, "演示视频大小上限（字节）"),
			ret("limits.max_project_bytes", TypeInteger, "项目包大小上限（字节）"),
			ret("limits.max_project_files", TypeInteger, "项目包最大文件数"),
			ret("limits.allowed_cover_exts", TypeArray, "允许的封面后缀（由平台 uploads 配置派生）"),
			ret("limits.allowed_video_exts", TypeArray, "允许的视频后缀（同上）"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"categories": []any{map[string]any{"id": "drama", "name": "短剧"}},
			"limits": map[string]any{
				"max_cover_bytes": 5242880, "max_video_bytes": 524288000,
				"max_project_bytes": 536870912, "max_project_files": 20000,
				"allowed_cover_exts": []any{"jpeg", "jpg", "png", "webp"},
				"allowed_video_exts": []any{"mp4", "webm"},
			},
		},
		TrialRisk: RiskSafe,
	},
	"apps.works_list": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
		},
		Returns: []Return{
			ret("page", TypeInteger, "当前页码"),
			ret("page_size", TypeInteger, "每页条数（≤48）"),
			ret("total", TypeInteger, "已通过审核的作品总数"),
			ret("list[].id", TypeString, "作品 ID（ULID）"),
			ret("list[].title", TypeString, "作品标题"),
			ret("list[].category_id", TypeString, "分类标识"),
			ret("list[].category_name", TypeString, "分类名称"),
			ret("list[].cover_path", TypeString, "封面相对路径"),
			ret("list[].author_name", TypeString, "作者名；注销用户为「已注销用户」"),
			ret("list[].clone_count", TypeInteger, "被拉取次数"),
			ret("list[].published_at", TypeString, "通过审核时间（RFC3339）"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"page": 1, "page_size": 24, "total": 1,
			"list": []any{map[string]any{
				"id": "01HZZZZZZZZZZZZZZZZZZZZZZZ", "title": "示例作品",
				"category_id": "drama", "category_name": "短剧",
				"cover_path":  "/api/apps/default/works/01HZZZZZZZZZZZZZZZZZZZZZZZ/assets/cover",
				"author_name": "alice", "clone_count": 3, "published_at": "2026-12-11T10:00:00Z",
			}},
		},
		TrialRisk: RiskSafe,
	},
	"apps.works_detail": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
		},
		Returns: []Return{
			ret("id", TypeString, "作品 ID"),
			ret("title", TypeString, "作品标题"),
			ret("category_id", TypeString, "分类标识"),
			ret("category_name", TypeString, "分类名称"),
			ret("cover_path", TypeString, "封面相对路径"),
			ret("author_name", TypeString, "作者名"),
			ret("clone_count", TypeInteger, "被拉取次数"),
			ret("published_at", TypeString, "通过审核时间"),
			ret("description", TypeString, "作品描述"),
			ret("video_path", TypeString, "演示视频相对路径"),
			ret("project_name", TypeString, "项目名称"),
			ret("project_size_bytes", TypeInteger, "项目包大小（字节）"),
			ret("schema_version", TypeInteger, "项目文件版本"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("work_not_found", "作品不存在、未通过审核或已下架"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"id": "01HZZZZZZZZZZZZZZZZZZZZZZZ", "title": "示例作品", "description": "一句话描述",
			"video_path":   "/api/apps/default/works/01HZZZZZZZZZZZZZZZZZZZZZZZ/assets/video",
			"project_name": "示例项目", "project_size_bytes": 10485760, "schema_version": 1,
		},
		TrialRisk: RiskSafe,
	},
	"apps.works_asset_cover": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("work_not_found", "作品不存在、未通过审核或已下架"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
		},
		TrialRisk: RiskSafe,
	},
	"apps.works_asset_video": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("work_not_found", "作品不存在、未通过审核或已下架"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
		},
		TrialRisk: RiskSafe,
	},
	"apps.works_download": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("work_not_found", "作品不存在、未通过审核或已下架"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
		},
		TrialRisk: RiskSafe,
	},
	"apps.canvas_skills": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
		},
		Returns: []Return{
			ret("[].slug", TypeString, "内置技能标识"),
			ret("[].displayName", TypeString, "展示名称"),
			ret("[].description", TypeString, "简介"),
			ret("[].version", TypeString, "版本号"),
			ret("[].source", TypeString, "固定为 builtin"),
			ret("[].agents", TypeArray, "关联的内置智能体 ID 列表"),
			ret("[].category", TypeString, "分类"),
			ret("[].tags", TypeArray, "标签"),
			ret("[].installedAt", TypeString, "固定为空串（内置项不区分安装时间）"),
			ret("[].sha256", TypeString, "固定为空串（内置项无市场包摘要）"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk: RiskSafe,
	},
	"apps.canvas_skill_files": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("skill", "内置技能标识"),
		},
		Returns: []Return{
			ret("[].path", TypeString, "技能包内相对路径"),
			ret("[].size", TypeInteger, "文件字节数"),
			ret("[].kind", TypeString, "文件类型：file"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("canvas_plugin_not_found", "内置技能不存在"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk: RiskSafe,
	},
	"apps.canvas_skill_file": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("skill", "内置技能标识"),
			query("path", TypeString, ReqRequired, "技能包内相对路径，例如 SKILL.md"),
		},
		Returns: []Return{
			ret("data", TypeString, "技能文本文件内容"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("canvas_plugin_not_found", "内置技能或文件不存在"),
			errCode("canvas_path_invalid", "路径为空、绝对路径或包含越级片段"),
			errCode("canvas_file_too_large", "文件超过 256KB 上限"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{"data": "# 示例技能\n"},
		TrialRisk:   RiskSafe,
	},
	"apps.canvas_agents": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
		},
		Returns: []Return{
			ret("[].id", TypeString, "内置智能体标识"),
			ret("[].displayName", TypeString, "展示名称"),
			ret("[].description", TypeString, "简介"),
			ret("[].version", TypeString, "版本号"),
			ret("[].skills", TypeArray, "关联技能列表"),
			ret("[].delegates", TypeArray, "委托智能体 ID 列表"),
			ret("[].instructions", TypeString, "指令正文"),
			ret("[].source", TypeString, "固定为 builtin"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk: RiskSafe,
	},
	"apps.canvas_agent": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("id", "内置智能体标识"),
		},
		Returns: []Return{
			ret("id", TypeString, "内置智能体标识"),
			ret("displayName", TypeString, "展示名称"),
			ret("description", TypeString, "简介"),
			ret("instructions", TypeString, "指令正文"),
			ret("source", TypeString, "固定为 builtin"),
		},
		Errors: []ErrCode{
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("not_found", "内置智能体不存在"),
			errCode("canvas_path_invalid", "智能体标识格式不合法"),
			errCode("rate_limited", "单 IP 请求过于频繁"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"id": "canvas-director", "displayName": "画布导演", "description": "简介",
			"instructions": "……", "source": "builtin",
		},
		TrialRisk: RiskSafe,
	},
	"works.mine": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
		},
		Returns: []Return{
			ret("[].id", TypeString, "作品 ID"),
			ret("[].title", TypeString, "标题"),
			ret("[].status", TypeString, "draft/pending/approved/rejected/offline"),
			ret("[].reject_reason", TypeString, "驳回/下架原因；无则为空"),
			ret("[].cover_path", TypeString, "封面相对路径（草稿可能为空）"),
			ret("[].created_at", TypeString, "创建时间（RFC3339）"),
			ret("[].published_at", TypeString, "通过审核时间"),
			ret("[].clone_count", TypeInteger, "被拉取次数"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("app_not_found", "该标识不存在或不是默认应用"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk: RiskSafe,
	},
	"works.create": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			body("title", TypeString, ReqRequired, "作品标题（≤80 字）"),
			body("description", TypeString, ReqOptional, "作品描述（≤500 字）"),
			body("category_id", TypeString, ReqRequired, "分类标识（来自 works/meta）"),
			body("license_version", TypeString, ReqRequired, "分享协议版本"),
			body("agreed", TypeBoolean, ReqRequired, "是否同意分享协议（必须为 true）"),
			body("project_name", TypeString, ReqRequired, "项目名称"),
			body("schema_version", TypeInteger, ReqRequired, "项目文件版本"),
			body("project_sha256", TypeString, ReqRequired, "项目包 sha256（打包阶段计算）"),
		},
		Returns: []Return{
			ret("id", TypeString, "作品 ID"),
			ret("title", TypeString, "标题"),
			ret("status", TypeString, "固定为 draft"),
			ret("created_at", TypeString, "创建时间"),
			ret("clone_count", TypeInteger, "固定为 0"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "本端点只接受登录会话票，API 密钥不可用"),
			errCode("invalid_param", "字段校验失败"),
			errCode("work_duplicate", "该项目已在待审或已发布"),
			errCode("work_quota_exceeded", "待审数量已达上限"),
			errCode("internal_error", "服务端异常"),
		},
		ReqExample: map[string]any{
			"title": "示例作品", "description": "一句话描述", "category_id": "drama",
			"license_version": "2026-12-11", "agreed": true,
			"project_name": "示例项目", "schema_version": 1,
			"project_sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		},
		TrialRisk:  RiskConfirm,
		SessionWhy: WhySession,
	},
	"works.asset_cover": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
		},
		Returns: []Return{
			ret("id", TypeString, "资产 ID"),
			ret("kind", TypeString, "固定为 cover"),
			ret("size_bytes", TypeInteger, "落库大小"),
			ret("sha256", TypeString, "内容摘要"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "本端点只接受登录会话票，API 密钥不可用"),
			errCode("invalid_param", "缺少 Content-Length 或文件为空"),
			errCode("file_too_large", "超过封面上限"),
			errCode("file_type_unsupported", "后缀或魔数不在允许范围"),
			errCode("work_not_found", "作品不存在或不属于当前用户"),
			errCode("work_state_invalid", "当前状态不允许替换资产"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk:  RiskConfirm,
		SessionWhy: WhySession,
	},
	"works.asset_video": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
		},
		Returns: []Return{
			ret("id", TypeString, "资产 ID"),
			ret("kind", TypeString, "固定为 video"),
			ret("size_bytes", TypeInteger, "落库大小"),
			ret("sha256", TypeString, "内容摘要"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "本端点只接受登录会话票，API 密钥不可用"),
			errCode("invalid_param", "缺少 Content-Length 或文件为空"),
			errCode("file_too_large", "超过视频上限"),
			errCode("file_type_unsupported", "后缀或魔数不在允许范围"),
			errCode("work_not_found", "作品不存在或不属于当前用户"),
			errCode("work_state_invalid", "当前状态不允许替换资产"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk:  RiskConfirm,
		SessionWhy: WhySession,
	},
	"works.asset_project": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
		},
		Returns: []Return{
			ret("id", TypeString, "资产 ID"),
			ret("kind", TypeString, "固定为 project"),
			ret("size_bytes", TypeInteger, "落库大小"),
			ret("sha256", TypeString, "内容摘要（提交时与草稿声明比对）"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "本端点只接受登录会话票，API 密钥不可用"),
			errCode("invalid_param", "缺少 Content-Length 或文件为空"),
			errCode("file_too_large", "超过项目包上限"),
			errCode("file_type_unsupported", "不是合法 ZIP"),
			errCode("work_not_found", "作品不存在或不属于当前用户"),
			errCode("work_state_invalid", "当前状态不允许替换资产"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk:  RiskConfirm,
		SessionWhy: WhySession,
	},
	"works.upload_session_create": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
			path("kind", "资产种类：cover / video / project"),
		},
		Returns: []Return{
			ret("sessionId", TypeString, "上传会话 ID"),
			ret("chunkSize", TypeInteger, "分片字节数"),
			ret("uploaded", TypeArray, "已上传分片序号列表（续传用）"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "本端点只接受登录会话票，API 密钥不可用"),
			errCode("invalid_param", "大小/摘要/扩展名不合法"),
			errCode("file_too_large", "超过该资产大小上限"),
			errCode("file_type_unsupported", "后缀不在允许范围"),
			errCode("work_not_found", "作品不存在或不属于当前用户"),
			errCode("work_state_invalid", "当前状态不允许传入资产"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk:  RiskConfirm,
		SessionWhy: WhySession,
	},
	"works.upload_session_get": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
			path("kind", "资产种类：cover / video / project"),
			path("sid", "上传会话 ID"),
		},
		Returns: []Return{
			ret("sessionId", TypeString, "上传会话 ID"),
			ret("chunkSize", TypeInteger, "分片字节数"),
			ret("uploaded", TypeArray, "已上传分片序号列表"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "本端点只接受登录会话票，API 密钥不可用"),
			errCode("invalid_param", "会话不存在或已过期"),
			errCode("work_not_found", "作品不存在或不属于当前用户"),
			errCode("work_state_invalid", "当前状态不允许传入资产"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk:  RiskConfirm,
		SessionWhy: WhySession,
	},
	"works.upload_session_chunk": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
			path("kind", "资产种类：cover / video / project"),
			path("sid", "上传会话 ID"),
			path("index", "分片序号（从 0 开始）"),
		},
		Returns: []Return{
			ret("index", TypeInteger, "分片序号"),
			ret("size", TypeInteger, "分片字节数"),
			ret("sha256", TypeString, "分片摘要"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "本端点只接受登录会话票，API 密钥不可用"),
			errCode("invalid_param", "分片序号/长度不合法或会话已过期"),
			errCode("work_not_found", "作品不存在或不属于当前用户"),
			errCode("work_state_invalid", "当前状态不允许传入资产"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk:  RiskConfirm,
		SessionWhy: WhySession,
	},
	"works.upload_session_complete": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
			path("kind", "资产种类：cover / video / project"),
			path("sid", "上传会话 ID"),
		},
		Returns: []Return{
			ret("id", TypeString, "资产 ID"),
			ret("kind", TypeString, "资产种类"),
			ret("size_bytes", TypeInteger, "落库大小"),
			ret("sha256", TypeString, "完整文件摘要"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "本端点只接受登录会话票，API 密钥不可用"),
			errCode("invalid_param", "分片不完整/完整性校验失败"),
			errCode("file_type_unsupported", "后缀或魔数不在允许范围"),
			errCode("work_not_found", "作品不存在或不属于当前用户"),
			errCode("work_state_invalid", "当前状态不允许替换资产"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk:  RiskConfirm,
		SessionWhy: WhySession,
	},
	"works.submit": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
		},
		Returns: []Return{
			ret("submitted", TypeBoolean, "固定为 true"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "本端点只接受登录会话票，API 密钥不可用"),
			errCode("invalid_param", "资产缺失或摘要不一致"),
			errCode("work_not_found", "作品不存在或不属于当前用户"),
			errCode("work_state_invalid", "当前状态不允许提交"),
			errCode("work_quota_exceeded", "当日提交次数已达上限"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk:  RiskConfirm,
		SessionWhy: WhySession,
	},
	"works.delete": {
		Params: []Param{
			path("slug", "应用标识（默认内置应用为 default）"),
			path("wid", "作品 ID"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "本端点只接受登录会话票，API 密钥不可用"),
			errCode("work_not_found", "作品不存在或不属于当前用户"),
			errCode("work_state_invalid", "仅草稿/已驳回可删"),
			errCode("internal_error", "服务端异常"),
		},
		TrialRisk:  RiskConfirm,
		SessionWhy: WhySession,
	},
}
