package apidoc

var endpointDocsMediaFiles = map[Kind]EndpointDoc{
	// ══ 视频（仅平台自有端点）══
	//
	// 图片 / 视频提交 / 语音 / 音乐这几类**厂商协议端点不在这张表里**：
	// 同一个路由（如 `/v1/images/generations`）在各族是不同的协议，
	// 一篇共享文档必然对其中一族说谎。它们按族写在 family_*.go 里，
	// 由 family_endpoints.go 的登记表统一索引。

	KindVideoRegenerate: {
		Kind: KindVideoRegenerate, Name: "视频再生成（升档）",
		Summary: "基于一个已成功的任务重新生成（典型用法：低清成片升到 2K），或对一段已有视频做重绘。独立价目，返回新任务号。",
		Fields: []Field{
			plat("model", TypeString, ReqRequired, "—", "再生成模型；只有声明了再生成端点的模型可用。").withMembers(),
			plat("source_task_id", TypeString, ReqConditional, "—", "源任务号（`task_` 前缀，原样回传）。").
				withReq("与 base_video 二选一，同时给或都不给都直接 400。").
				withNote("填本平台的任务号；平台校验归属与状态后自动完成后续换算。"),
			plat("base_video", TypeString, ReqConditional, "—", "直接给一段视频做重绘，免去先建任务。").
				withReq("与 source_task_id 二选一。").
				withNote("公网 http(s) 直链。"),
			plat("prompt", TypeString, ReqOptional, "—", "仅 base_video 形态需要（源任务形态可沿用原提示词）。"),
			plat("resolution", TypeString, ReqRequired, "—", "再生成的目标档位，由模型价目决定。").
				withEnumFrom(EnumVideoTier),
			plat("input_reference", TypeArray, ReqOptional, "[]", "base_video 形态的承载方式。").
				withNote(`等价于顶层 base_video，写法 [{type:"base_video", video_url:"…"}]。`),
			vendor("metadata", TypeObject, ReqOptional, "—", "同生成接口：只允许白名单键。", "部分模型"),
		},
		Returns: TaskFlatFields(),
		Response: ResponseSpec{
			Variants: []ResponseVariant{{
				Status: 200, Label: "已受理",
				Returns: TaskFlatFields(),
				Example: TaskExampleFlatAccepted(),
				Notes: []string{
					"返回的是**新任务号**，与源任务号不同；后续查询与下载都用新的。",
				},
			}},
		},
		Example: Obj{
			{K: "model", V: "<model>"},
			{K: "source_task_id", V: flatExampleID},
			{K: "resolution", V: "2k"},
		},
		Example2: Obj{
			{K: "model", V: "<model>"},
			{K: "prompt", V: "同一镜头，改成黄昏光线"},
			{K: "base_video", V: "https://cdn.example.com/clip.mp4"},
			{K: "resolution", V: "2k"},
		},
		ExampleTitle2: "直接给视频重绘",
		Notes: []string{
			"source_task_id 与 base_video 必须二选一：两个都给（或都不给）直接 400，不做优先级兜底。",
			"只接受本人的、状态为 succeeded 的源任务；不是本人一律按「源任务不存在」处理，不泄露他人任务是否存在。",
			"源任务必须与再生成模型属于同一服务方，不一致时会被拒绝。",
			"base_video 形态的时长靠读取 mp4 头尾索引得到（读不到即 400）；源任务形态沿用源任务记录的秒数。",
			"查询与下载复用视频查询与下载接口，传的是新任务号。",
			"要关闭该能力：把再生成模型停用即可（独立模型，不影响生成主链路）。",
		},
		RunMode: RunJSON,
	},

	// ══ 内容安全 ══

	KindModerations: {
		Kind: KindModerations, Name: "内容审核",
		Summary: "检测文本风险类别，消耗极小，适合发帖 / 提问前预检。",
		Fields: []Field{
			plat("model", TypeString, ReqRequired, "—", "审核模型名（必填，网关不注入默认值）。").withMembers(),
			plat("input", TypeAny, ReqRequired, "—", "待检测内容。").withNote("字符串或字符串数组。"),
		},
		Returns: []Field{
			ret("results[].flagged", TypeBoolean, "true = 有风险，建议拦截。"),
			ret("results[].categories", TypeObject, "命中类别（布尔值）。"),
			ret("results[].category_scores", TypeObject, "各类别的风险分数。"),
		},
		Example: Obj{
			{K: "model", V: "omni-moderation-latest"},
			{K: "input", V: "这里放待检测的用户评论"},
		},
		RunMode: RunJSON,
	},

	// ══ 文件 ══

	KindFilesUpload: {
		Kind: KindFilesUpload, Name: "上传文件",
		Summary: "上传临时文件拿 24 小时直链，填进视频任务的素材数组即完成「上传素材」。",
		Fields: []Field{
			formParam(plat("file", TypeFile, ReqRequired, "—", "要上传的文件。")).
				withNote("表单字段名固定为 file；扩展名与文件头双重校验。"),
			formParam(std("purpose", TypeString, ReqOptional, "—", "OpenAI 兼容字段，本平台忽略。")),
		},
		Returns: []Field{
			ret("id", TypeString, "文件号。"),
			ret("url", TypeString, "文件地址，无需鉴权，填进素材数组即可。云端存储是对象存储的永久直链；本地存储是平台 `/f/{id}/{name}`。"),
			ret("size_bytes", TypeInteger, "文件大小（字节）。"),
			ret("content_type", TypeString, "内容类型。"),
			ret("filename", TypeString, "原始文件名。"),
			ret("safe_name", TypeString, "直链里用的安全文件名（非 ASCII 字符已替换为下划线）。"),
			ret("key_id", TypeInteger, "上传时使用的 API KEY 编号。"),
			// 时间字段是 RFC3339 字符串而不是 Unix 秒：`upload.Item` 用 time.Time，
			// Go 序列化成 `2026-01-01T00:00:00+08:00`。早先文档写成 integer，
			// 用户按数字解析会直接拿到一个字符串、比较永远为 false。
			ret("created_at", TypeString, "创建时间（RFC3339，带时区）。"),
			ret("expires_at", TypeString, "过期时间（RFC3339，带时区）。"),
			ret("remaining_seconds", TypeInteger, "距过期的剩余秒数；过期后按不存在处理。"),
		},
		// MaxBody 落 doc_endpoints.max_body，列宽 **varchar(32)**（model/doc_content.go:129）。
		// 写成一句长说明会在播种时炸 SQLSTATE 22001，整站种子全部落失败 ——
		// 所以这里只能是短值（「25MB」「1MB」同款）。长解释属于 deploy/README.md。
		MaxBody: "以系统配置为准（出厂 200MB）",
		Notes: []string{
			"限额由系统配置统一下发：单文件大小 / 每密钥每日次数 / 账号总存储 / 并发数，控制台改完即时生效。",
			"直链无需鉴权，厂商可直接拉取；按 IP 限流，视频任务一次提交多张图会并发取图，注意收敛。",
		},
		RunMode: RunJSON,
	},

	KindFilesList: {
		Kind: KindFilesList, Name: "文件列表",
		Summary: "分页列出本密钥未过期的文件。",
		Fields: []Field{
			queryParam(plat("page", TypeInteger, ReqOptional, "1", "页码。")),
			queryParam(plat("page_size", TypeInteger, ReqOptional, "20", "每页条数。")),
		},
		Returns: []Field{
			ret("data", TypeArray, "文件数组，字段同上传返回。"),
			ret("total", TypeInteger, "总条数。"),
		},
		RunMode: RunJSON,
	},

	// ── 单个文件的元信息与内容 ──
	//
	// 这两个端点解决的是「文件 id 才是引用凭据」：直链 24 小时失效、且不校验归属，
	// 把直链存进业务库第二天就全挂。有了 id 之后，元信息随查随有，内容随时取。
	KindFilesGet: {
		Kind: KindFilesGet, Name: "查询文件",
		Summary: "按文件号取元信息（大小 / 类型 / 过期时间），只认本密钥上传的文件。",
		Fields: []Field{
			pathParam(plat("id", TypeString, ReqRequired, "—", "文件号（上传返回的 id）。")),
		},
		Returns: []Field{
			ret("id", TypeString, "文件号。"),
			ret("filename", TypeString, "原始文件名。"),
			ret("safe_name", TypeString, "直链里使用的安全文件名。"),
			ret("size_bytes", TypeInteger, "文件大小（字节）。"),
			ret("content_type", TypeString, "内容类型。"),
			ret("url", TypeString, "当前可用的文件地址（与上传返回同源，按文件所在存储后端派生）。"),
			ret("key_id", TypeInteger, "上传时使用的 API KEY 编号。"),
			ret("created_at", TypeString, "创建时间（RFC3339，带时区）。"),
			ret("expires_at", TypeString, "过期时间（RFC3339，带时区）。"),
			ret("remaining_seconds", TypeInteger, "距过期的剩余秒数。"),
		},
		Notes: []string{
			"别的密钥上传的文件一律按 `404 file_not_found` 处理，不区分「不存在」与「不属于你」。",
			"过期文件同样返回 404（不是 410）：过期即不存在是本平台统一语义。",
		},
		// 可在线试跑：GET + 路径参数 + KEY，浏览器能构造完整请求。
		RunMode: RunJSON,
	},

	KindFilesContent: {
		Kind: KindFilesContent, Name: "下载文件内容",
		Summary: "按文件号下载内容（等价于 OpenAI 的 files.content），带密钥校验与断点续传。",
		Fields: []Field{
			pathParam(plat("id", TypeString, ReqRequired, "—", "文件号。")),
		},
		Returns: []Field{
			ret("（文件流）", TypeBinary, "文件本体；带 Range 时返回 206。"),
		},
		Response: ResponseSpec{ContentType: "按上传时的类型"},
		Notes: []string{
			"与直链地址的区别：这里要带 `Authorization` 且校验归属，地址本身永不变；直链不需要鉴权，但文件 24 小时后过期（云端地址指向对象存储，本地地址是 `/f/{id}/{name}`）。",
			"支持 `Range`（206 + `Content-Range`），越界返回 416；`HEAD` 返回长度但不返回内容。",
			"文件过期或不属于当前密钥时返回 `404 file_not_found`。",
		},
		// 响应是文件字节：只能按二进制渲染（契约里 Binary=true 的端点不许标 json）。
		RunMode: RunBinary,
	},

	KindFilesDelete: {
		Kind: KindFilesDelete, Name: "删除文件",
		Summary: "提前删除未过期的文件。",
		Fields: []Field{
			pathParam(plat("id", TypeString, ReqRequired, "—", "文件号。")),
		},
		Returns: []Field{
			ret("（无响应体）", TypeNone, "删除成功，此后一律 404。"),
		},
		// DELETE + 路径参数 + KEY：能试跑。真删是不可逆的，付费层由调试面板的二次确认兜。
		RunMode: RunJSON,
	},

	KindFileDirect: {
		Kind: KindFileDirect, Name: "文件直链下载",
		Summary: "本地存储记录的文件直链，无需鉴权（按 IP 限流）；云端记录在上传时已直接给出对象存储地址。",
		Fields: []Field{
			pathParam(plat("id", TypeString, ReqRequired, "—", "文件号。")),
			pathParam(plat("name", TypeString, ReqRequired, "—", "文件名，上传返回的 url 已拼好。")),
		},
		Returns: []Field{
			ret("（文件流）", TypeBinary, "文件本体；过期返回 410，按不存在处理。"),
		},
		Response: ResponseSpec{ContentType: "按上传时的类型"},
		Notes: []string{
			"云端记录会 302 到对象存储的公开地址（无 Range 时）；带 Range 或本地记录由平台代理输出。",
			"支持 HEAD 与 Range（206 + Content-Range），越界 Range 返回 416。",
			"按 IP 限流，超限返回 429。",
			"失败时返回的是 JSON `{code,message,error_code}`（不是文件流），调用方要先看状态码再决定是否读 body。",
		},
		// 唯一不可试跑的读面：直链挂在文件域（不是 API 域），浏览器从这里发不出去。
		// 理由是「域不同」，不是「没有输入框」—— 后者早就不成立了。
		RunMode: RunNone,
		RunHint: "文件直链由上传接口返回，请直接打开响应里的 url。",
	},
}
