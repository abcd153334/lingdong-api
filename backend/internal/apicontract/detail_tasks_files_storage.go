package apicontract

var detailTasksFilesStorage = map[string]Detail{
	// ==================== 任务（4 条） ====================
	//
	// 对照：controller/portal_task.go（PortalTaskList / PortalTaskGet /
	// PortalTaskCancel / PortalTaskContentAtForAPI）+ service/task/portal.go（PortalItem）。

	"tasks.list": {
		Params: []Param{
			query("status", TypeString, ReqOptional, "按任务状态过滤").
				WithNote("传未知值不会报错（作为普通筛选值处理，结果为空）"),
			query("model", TypeString, ReqOptional, "按模型名精确过滤"),
			query("key_id", TypeInteger, ReqOptional, "按密钥过滤").
				WithNote("不是正整数返回 400"),
			query("page", TypeInteger, ReqOptional, "页码，从 1 开始").WithDefault("1").WithExample(1),
			query("page_size", TypeInteger, ReqOptional, "每页条数").WithDefault("20").WithExample(20),
		},
		Returns: append([]Return{
			ret("total", TypeInteger, "总条数"),
			ret("page", TypeInteger, "当前页码"),
			ret("page_size", TypeInteger, "每页条数"),
		}, portalTaskReturns("items[].")...),
		Errors: []ErrCode{
			errCode("invalid_param", "key_id 非数字，或分页越界"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		RespExample: map[string]any{
			"total": 12, "page": 1, "page_size": 20,
			"items": []any{map[string]any{
				"id": taskIDExample, "object": "task", "model": "suno-v4", "modality": "music",
				"status": "succeeded", "kind": "music", "progress": 100,
				"created_at": 1762318830, "error": nil, "contents": []any{},
				"usage":   map[string]any{"images": 0, "seconds": 0, "ref_images": 0},
				"frozen":  500000,
				"settled": 500000,
			}},
		},
		TrialRisk: RiskSafe,
		// Sortable 是**唯一**的白名单来源：handler 据此校验、文档据此渲染
		// 可选值、OpenAPI 据此生成 enum。加字段时只改这里。
		Sortable: []string{"created_at"},
	},

	"tasks.detail": {
		Params: []Param{
			path("id", "任务 ID（`task_` 前缀，原样回传）"),
		},
		Returns: portalTaskReturns(""),
		Errors: []ErrCode{
			errCode("invalid_param", "id 不是 `task_` 前缀的合法任务号"),
			errCode("not_found", "任务不存在或不属于当前账号"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		RespExample: map[string]any{
			"id": taskIDExample, "object": "task", "model": "suno-v4", "modality": "music",
			"status": "succeeded", "kind": "music", "progress": 100,
			"created_at": 1762318830, "completed_at": 1762318992, "error": nil,
			"contents": []any{map[string]any{
				"index": 0, "url": "https://api.example.com/api/user/tasks/" + taskIDExample + "/contents/0",
				"content_type": "audio/mpeg", "bytes": 3145728, "kind": "audio",
			}},
			"usage":   map[string]any{"images": 0, "seconds": 0, "ref_images": 0},
			"frozen":  500000,
			"settled": 500000,
		},
		TrialRisk: RiskSafe,
	},

	"tasks.content": {
		Params: []Param{
			path("id", "任务 ID（`task_` 前缀，原样回传）"),
			path("index", "产物序号，从 0 开始；取自 tasks.detail 的 contents[].index"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "id 或 index 不是整数"),
			errCode("not_found", "任务不存在或不属于当前账号"),
			errCode("task_not_terminal", "任务尚未结束，产物还不存在"),
			errCode("range_not_satisfiable", "Range 头超出产物长度"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		TrialRisk: RiskSafe,
		// 成功时是字节流（真实 MIME + nosniff + 支持 Range 206）；
		// 失败时是 JSON 信封。调用方必须按 Content-Type 分流。
	},

	"tasks.cancel": {
		Params: []Param{
			path("id", "任务 ID（`task_` 前缀，原样回传）"),
		},
		// 取消返回**整个任务对象**（不是 {id,status} 摘要）：客户端不该为
		// "取消成功" 再写一个解析分支。status 恒为 canceled，其余字段原样回显。
		Returns: portalTaskReturns(""),
		Errors: []ErrCode{
			errCode("invalid_param", "id 不是 `task_` 前缀的合法任务号"),
			errCode("not_found", "任务不存在或不属于当前账号"),
			errCode("task_not_cancelable", "任务已开始执行或已结束，无法取消"),
			errCode("scope_denied", "所用凭证没有 task:write 权限"),
		},
		RespExample: map[string]any{
			"id": taskIDExample, "object": "task", "model": "kling-v3", "modality": "video",
			"status": "canceled", "kind": "video", "progress": 100,
			"created_at": 1762318830, "error": nil, "contents": []any{},
			"usage":   map[string]any{"images": 0, "seconds": 5, "ref_images": 0},
			"frozen":  0,
			"settled": 0,
		},
		TrialRisk:     RiskConfirm,
		ScopeEnforced: true,
	},

	// ==================== 文件（2 条） ====================
	//
	// 对照：controller/portal_file.go（PortalFileList / PortalFileDelete）
	// + service/upload（ListFilter / Item / Delete）。
	//
	// 注意 PortalFileDelete 的返回是 `c.Status(204)` —— **真的没有响应体**，
	// 不是 `{"code":0}`。文档若写成 200 有 data，生成的 SDK 会去解一个空 body。

	"files.list": {
		Params: []Param{
			query("key_id", TypeInteger, ReqOptional, "按密钥过滤").
				WithNote("不是正整数返回 400").WithExample(42),
			query("page", TypeInteger, ReqOptional, "页码，从 1 开始").WithDefault("1").WithExample(1),
			query("page_size", TypeInteger, ReqOptional, "每页条数").WithDefault("20").WithExample(20),
		},
		Returns: []Return{
			ret("total", TypeInteger, "总条数"),
			ret("page", TypeInteger, "当前页码"),
			ret("page_size", TypeInteger, "每页条数"),
			ret("items[].id", TypeString, "文件 ID（字符串，不是数字）"),
			ret("items[].filename", TypeString, "原始文件名"),
			ret("items[].safe_name", TypeString, "落盘安全名"),
			ret("items[].size_bytes", TypeInteger, "字节数"),
			ret("items[].content_type", TypeString, "MIME 类型"),
			ret("items[].url", TypeString, "直链").
				WithNote("域名由平台配置决定，不要用响应里的 Host 推断"),
			ret("items[].key_id", TypeInteger, "上传时所用的密钥 ID"),
			ret("items[].key_name", TypeString, "密钥备注名"),
			ret("items[].created_at", TypeString, "上传时间"),
			ret("items[].expires_at", TypeString, "过期时间").
				WithNote("过期后列表里不再出现，删除也按「不存在」处理。永久保存的文件（素材库、对话附件）不返回本字段"),
			ret("items[].remaining_seconds", TypeInteger, "剩余可用秒数").WithNote("永久保存的文件不返回本字段"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "key_id 非数字，或分页越界"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		RespExample: map[string]any{
			"total": 2, "page": 1, "page_size": 20,
			"items": []any{map[string]any{
				"id": "f_abc123", "filename": "ref.png", "size_bytes": 20480,
				"content_type": "image/png", "remaining_seconds": 86000,
			}},
		},
		TrialRisk: RiskSafe,
		// Sortable 是**唯一**的白名单来源：handler 据此校验、文档据此渲染
		// 可选值、OpenAPI 据此生成 enum。加字段时只改这里。
		Sortable: []string{"created_at", "size"},
	},

	"files.delete": {
		Params: []Param{
			path("id", "文件 ID（字符串形态）"),
		},
		Errors: []ErrCode{
			errCode("file_not_found", "文件不存在、已过期，或不属于当前账号"),
			errCode("scope_denied", "所用凭证没有 file:write 权限"),
		},
		TrialRisk:     RiskConfirm,
		ScopeEnforced: true,
		// 成功是 **204 无响应体**（不是 `{"code":0}`），失败才是 JSON 信封。
		// 这条由 catalog 的 Media=empty 表达，不声明 Returns、不标 NoData。
	},

	// ==================== 长期存储（5 条） ====================
	// 对照：controller/longterm_file.go + service/upload/longterm.go。
	// 容量/有效期来自 group_discount；压缩/类型/单文件上限复用 uploads 配置。
	"storage.upload": {
		Params: []Param{
			form("file", TypeFile, ReqRequired, "原文件（multipart/form-data 字段）").
				WithNote("允许的后缀与单文件上限由系统「文件上传」配置决定；图片会按同一配置压缩"),
		},
		Returns: []Return{
			ret("id", TypeString, "文件 ID（字符串，不是数字）"),
			ret("filename", TypeString, "落库文件名").
				WithNote("压缩改变格式时后缀会同步变化（如 .png → .jpg）"),
			ret("safe_name", TypeString, "落盘安全名"),
			ret("size_bytes", TypeInteger, "实际写入存储的字节数（压缩后）"),
			ret("content_type", TypeString, "MIME 类型").WithNote("由后缀派生，不信任客户端上传的 Content-Type"),
			ret("url", TypeString, "直链").WithNote("统一为平台 /sf/{id}/{name}，由平台代理读取并校验过期"),
			ret("key_id", TypeInteger, "上传时所用的密钥 ID；会话票上传为 0"),
			ret("key_name", TypeString, "密钥备注名"),
			ret("created_at", TypeString, "上传时间"),
			ret("expires_at", TypeString, "过期时间").WithNote("由上传时用户所在分组的有效期决定，改组不重算"),
			ret("remaining_seconds", TypeInteger, "剩余可用秒数"),
		},
		Errors: []ErrCode{
			errCode("storage_disabled", "当前用户分组未分配长期存储"),
			errCode("storage_quota_exceeded", "写入后超过分组容量上限"),
			errCode("file_too_large", "超过单文件上限"),
			errCode("file_type_unsupported", "扩展名/魔数不在允许范围内"),
			errCode("file_empty", "文件内容为空"),
			errCode("file_missing", "未携带 file 字段"),
			errCode("storage_unavailable", "存储服务暂时不可用"),
			errCode("storage_not_configured", "平台尚未配置存储位置"),
			errCode("storage_backend_missing", "记录所在的存储后端已不可用"),
			errCode("scope_denied", "所用凭证没有 file:write 权限"),
		},
		RespExample: map[string]any{
			"id": "01J...", "filename": "photo.jpg", "safe_name": "photo.jpg",
			"size_bytes": 204800, "content_type": "image/jpeg",
			"url":    "https://cdn.example.com/longterm/42/01J.../photo.jpg",
			"key_id": 7, "key_name": "网页应用A",
			"expires_at": "2027-12-05T10:00:00Z", "remaining_seconds": 31536000,
		},
		ReqExample:    map[string]any{"file": "<binary>"},
		TrialRisk:     RiskConfirm,
		ScopeEnforced: true,
	},
	"storage.list": {
		Params: []Param{
			query("key_id", TypeInteger, ReqOptional, "按密钥过滤").
				WithNote("不是正整数返回 400"),
			query("page", TypeInteger, ReqOptional, "页码，从 1 开始").WithDefault("1"),
			query("page_size", TypeInteger, ReqOptional, "每页条数").WithDefault("20"),
		},
		Returns: []Return{
			ret("total", TypeInteger, "总条数"),
			ret("page", TypeInteger, "当前页码"),
			ret("page_size", TypeInteger, "每页条数"),
			ret("items[].id", TypeString, "文件 ID"),
			ret("items[].filename", TypeString, "落库文件名"),
			ret("items[].safe_name", TypeString, "落盘安全名"),
			ret("items[].size_bytes", TypeInteger, "字节数（压缩后）"),
			ret("items[].content_type", TypeString, "MIME 类型"),
			ret("items[].url", TypeString, "直链"),
			ret("items[].key_id", TypeInteger, "上传时所用的密钥 ID"),
			ret("items[].key_name", TypeString, "密钥备注名"),
			ret("items[].created_at", TypeString, "上传时间"),
			ret("items[].expires_at", TypeString, "过期时间").
				WithNote("仅开放接口上传的文件按分组有效期返回；永久保存的文件（素材库、对话附件）不返回本字段"),
			ret("items[].remaining_seconds", TypeInteger, "剩余可用秒数").WithNote("永久保存的文件不返回本字段"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "key_id 非数字，或分页越界"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		TrialRisk: RiskSafe,
		Sortable:  []string{"created_at", "size"},
	},
	"storage.get": {
		Params: []Param{
			path("id", "文件 ID（字符串形态）"),
		},
		Returns: []Return{
			ret("id", TypeString, "文件 ID"),
			ret("filename", TypeString, "落库文件名"),
			ret("safe_name", TypeString, "落盘安全名"),
			ret("size_bytes", TypeInteger, "字节数（压缩后）"),
			ret("content_type", TypeString, "MIME 类型"),
			ret("url", TypeString, "直链"),
			ret("key_id", TypeInteger, "上传时所用的密钥 ID"),
			ret("key_name", TypeString, "密钥备注名"),
			ret("created_at", TypeString, "上传时间"),
			ret("expires_at", TypeString, "过期时间").
				WithNote("永久保存的文件（素材库、对话附件）不返回本字段；仅开放接口上传的文件按分组有效期返回"),
			ret("remaining_seconds", TypeInteger, "剩余可用秒数").WithNote("永久保存的文件不返回本字段"),
		},
		Errors: []ErrCode{
			errCode("file_not_found", "文件不存在、已过期，或不属于当前账号"),
		},
		TrialRisk: RiskSafe,
	},
	"storage.delete": {
		Params: []Param{
			path("id", "文件 ID（字符串形态）"),
		},
		Errors: []ErrCode{
			errCode("file_not_found", "文件不存在、已过期，或不属于当前账号"),
			errCode("storage_file_in_use", "文件仍被素材库或对话附件引用，请从来源删除"),
			errCode("storage_unavailable", "存储服务暂时不可用，记录已保留"),
			errCode("storage_backend_missing", "记录所在的存储后端已不可用，请联系管理员"),
			errCode("scope_denied", "所用凭证没有 file:write 权限"),
		},
		TrialRisk:     RiskConfirm,
		ScopeEnforced: true,
		// 成功 204 无响应体，不声明 Returns。
	},
	"storage.usage": {
		Returns: []Return{
			ret("enabled", TypeBoolean, "当前分组是否分配了长期存储"),
			ret("group", TypeString, "用户当前分组"),
			ret("quota_mb", TypeInteger, "分组容量上限（MB）").WithNote("未分配时为 0"),
			ret("retention_days", TypeInteger, "分组有效期（天）").WithNote("未分配时为 0"),
			ret("state", TypeString, "配额状态机：ok / full / over / disabled"),
			ret("used_bytes", TypeInteger, "统一口径已用字节数（长期活跃 + 项目可计费）").
				WithNote("排除 .agent/.preview/project.json；Y.Doc 与临时区只展示不计配额"),
			ret("remaining_bytes", TypeInteger, "剩余可用字节数").WithNote("未分配或已超限时为 0"),
			ret("over_bytes", TypeInteger, "超出套餐容量的字节数").WithNote("state=over 时大于 0"),
			ret("file_count", TypeInteger, "活跃长期文件数"),
			ret("longterm", TypeObject, "长期存储分组：used_bytes/file_count 与按来源字节/数量、expired_pending_bytes"),
			ret("projects", TypeObject, "云端项目占用：used_bytes/billable_bytes/internal_bytes/document_bytes/project_count/blob_count"),
			ret("temp", TypeObject, "临时区占用（不占长期配额）：uploads/artifacts 字节与数量"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		TrialRisk: RiskSafe,
	},
	"files.config": {
		Returns: []Return{
			ret("enabled", TypeBoolean, "上传功能是否启用"),
			ret("daily_limit_per_key", TypeInteger, "每日上传次数上限"),
			ret("retention_hours", TypeInteger, "临时文件保留小时数"),
			ret("user_total_mb", TypeInteger, "账号文件容量上限（MB）"),
			ret("concurrency", TypeInteger, "上传并发上限"),
			ret("today_count", TypeInteger, "今日已上传次数"),
			ret("total_bytes", TypeInteger, "当前占用字节数"),
			ret("types", TypeArray, "允许的上传类型与单文件上限"),
			ret("limits", TypeObject, "各类型限额"),
			ret("llm", TypeObject, "LLM 附件策略（version/kinds/数量/上限）"),
			ret("quota_scope", TypeString, "今日次数统计主体"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "仅会话票可用"),
		},
		RespExample: map[string]any{
			"enabled": true, "daily_limit_per_key": 500, "retention_hours": 24,
			"user_total_mb": 1024, "concurrency": 3, "today_count": 0, "total_bytes": 0,
			"types": []any{}, "limits": map[string]any{}, "llm": map[string]any{}, "quota_scope": "account",
		},
		TrialRisk:  RiskSafe,
		SessionWhy: WhySession,
	},
	"media.ticket": {
		Returns: []Return{
			ret("media_ticket", TypeString, "会话级媒体能力 mt（会话内恒定，随会话撤销/过期失效）"),
			ret("expires_in", TypeInteger, "旧客户端刷新提示秒数（能力本身随会话失效，非 10 分钟过期）"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "仅会话票可用"),
			errCode("auth_unavailable", "票据签发服务暂不可用"),
		},
		RespExample: map[string]any{"media_ticket": "ldm_...", "expires_in": 600},
		TrialRisk:   RiskConfirm,
		SessionWhy:  WhySession,
	},

	// ==================== 对话（6 条，仅会话票） ====================
	"chat.session_get": {
		Returns: []Return{
			ret("schema_version", TypeInteger, "会话结构版本"),
			ret("sessionId", TypeString, "会话 ID"),
			ret("modelEntryId", TypeString, "当前模型条目"),
			ret("messages", TypeArray, "消息列表"),
			ret("updatedAt", TypeInteger, "更新时间（毫秒）"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "仅会话票可用"),
		},
		RespExample: map[string]any{
			"schema_version": 1, "sessionId": "ucs_...", "modelEntryId": "cloud:deepseek",
			"messages": []any{}, "updatedAt": 1762318830,
		},
		TrialRisk:  RiskSafe,
		SessionWhy: WhySession,
	},
	"chat.session_model": {
		Params: []Param{
			body("modelEntryId", TypeString, ReqRequired, "模型条目 ID").WithExample("cloud:deepseek"),
		},
		Returns: []Return{
			ret("schema_version", TypeInteger, "会话结构版本"),
			ret("sessionId", TypeString, "会话 ID"),
			ret("modelEntryId", TypeString, "当前模型条目"),
			ret("messages", TypeArray, "消息列表"),
			ret("updatedAt", TypeInteger, "更新时间（毫秒）"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少或非法 modelEntryId"),
			errCode("canvas_session_busy", "上一条消息仍在生成"),
			errCode("session_required", "仅会话票可用"),
		},
		ReqExample:  map[string]any{"modelEntryId": "cloud:deepseek"},
		RespExample: map[string]any{"schema_version": 1, "sessionId": "ucs_...", "modelEntryId": "cloud:deepseek", "messages": []any{}, "updatedAt": 1762318830},
		TrialRisk:   RiskConfirm,
		SessionWhy:  WhySession,
	},
	"chat.session_reset": {
		Returns: []Return{
			ret("schema_version", TypeInteger, "会话结构版本"),
			ret("sessionId", TypeString, "会话 ID"),
			ret("modelEntryId", TypeString, "保留的模型条目"),
			ret("messages", TypeArray, "清空后的消息列表"),
			ret("updatedAt", TypeInteger, "更新时间（毫秒）"),
		},
		Errors: []ErrCode{
			errCode("canvas_session_busy", "上一条消息仍在生成"),
			errCode("session_required", "仅会话票可用"),
		},
		RespExample: map[string]any{"schema_version": 1, "sessionId": "ucs_...", "modelEntryId": "cloud:deepseek", "messages": []any{}, "updatedAt": 1762318830},
		TrialRisk:   RiskConfirm,
		SessionWhy:  WhySession,
	},
	"chat.attachments": {
		Params: []Param{
			form("file", TypeFile, ReqRequired, "附件文件（multipart/form-data 字段）"),
		},
		Returns: []Return{
			ret("id", TypeString, "附件 ID"),
			ret("name", TypeString, "文件名"),
			ret("kind", TypeString, "附件类别"),
			ret("mime", TypeString, "MIME 类型"),
			ret("format", TypeString, "格式"),
			ret("size", TypeInteger, "字节数"),
			ret("storageKey", TypeString, "服务端存储键"),
			ret("url", TypeString, "可选访问地址"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少附件、类型不支持或内容不匹配"),
			errCode("file_too_large", "超过附件体积上限"),
			errCode("session_required", "仅会话票可用"),
		},
		ReqExample:  map[string]any{"file": "<binary>"},
		RespExample: map[string]any{"id": "lca_...", "name": "a.png", "kind": "image", "mime": "image/png", "size": 1024, "storageKey": "lca_...", "format": "png"},
		TrialRisk:   RiskConfirm,
		SessionWhy:  WhySession,
	},
	"chat.send": {
		Params: []Param{
			body("content", TypeString, ReqOptional, "消息文本（与 attachmentIds 至少一个非空）"),
			body("attachmentIds", TypeArray, ReqOptional, "附件 ID 列表"),
		},
		Returns: []Return{
			ret("event", TypeString, "SSE 事件名（delta/done）"),
			ret("data", TypeObject, "事件载荷"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "消息为空、过长或附件非法"),
			errCode("canvas_session_busy", "上一条消息仍在生成"),
			errCode("session_required", "仅会话票可用"),
		},
		ReqExample:  map[string]any{"content": "你好", "attachmentIds": []any{}},
		RespExample: map[string]any{"event": "done", "data": map[string]any{}},
		TrialRisk:   RiskConfirm,
		SessionWhy:  WhySession,
	},
	"chat.cancel": {
		Params: []Param{
			body("sessionId", TypeString, ReqRequired, "会话 ID"),
		},
		Returns: []Return{
			ret("ok", TypeBoolean, "是否已取消"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 sessionId"),
			errCode("session_required", "仅会话票可用"),
		},
		ReqExample:  map[string]any{"sessionId": "ucs_..."},
		RespExample: map[string]any{"ok": true},
		TrialRisk:   RiskConfirm,
		SessionWhy:  WhySession,
	},
}
