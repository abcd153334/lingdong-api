// Package router 注册 HTTP 路由分组（step-00 §6.1）。
package router

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/controller"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/relay"
	_ "lingdong-api/internal/relay/adapters" // 注册内置渠道适配器（openai 等）
)

func mountGateway(r *gin.Engine) {
	// /v1：网关（API KEY）——S5 最小闭环端点；未实现端点由 NoRoute 前缀兜底返回 404
	//
	// AccessLog 必须排在 TokenAuth **之前**：TokenAuth 自身会返回 401，
	// 挂在其后的话鉴权失败请求完全不留痕（线上最常见的「key 怎么突然不能用了」就无迹可查）。
	v1 := r.Group("/v1")
	// PreflightRecorder 必须在 TokenAuth **之前**：401/403/429 由鉴权中间件直接返回，
	// 挂在后面就一条都记不到，而那正是预检失败里占比最高的一类。
	// 它只读响应状态与 error_code，不包装 Writer、不碰响应体（gzip/SSE 顺序不受影响）。
	//
	// IngressFormat 同样必须在 TokenAuth 之前：它决定错误体形状，
	// 挂晚了 401/403/429 就永远是 OpenAI 形状（Claude 客户端显示"未知错误"）。
	// 它只读已匹配路由并写 gin.Context，不碰请求体与响应。
	v1.Use(middleware.AccessLog(), middleware.IngressFormat(), relay.PreflightRecorder(), middleware.TokenAuth())
	v1.POST("/chat/completions", relay.ChatCompletions)
	v1.POST("/completions", relay.Completions)
	v1.POST("/embeddings", relay.Embeddings)
	// 图像生成：默认同步出图；请求带 `async:true` 时转任务（同一条路径）。
	//
	// 不另开 /images/generations/async：同步与异步在上游是同一套流程，只差平台等不等。
	// 两个入口会立刻长出两篇同字段文档、两个预设，并且用户永远要问「该用哪个」。
	v1.POST("/images/generations", controller.ImagesCreate)
	v1.POST("/images/edits", relay.ImagesEdits)
	// 旧别名：请求体可以是 JSON（见 relay.jsonBodyAllowed）。
	v1.POST("/edits", relay.ImagesEdits)
	v1.POST("/images/variations", relay.ImagesVariations)
	v1.POST("/audio/speech", relay.AudioSpeech)
	v1.POST("/audio/transcriptions", relay.AudioTranscriptions)
	v1.POST("/audio/translations", relay.AudioTranslations)
	// 音色资源（API KEY 面）：设计 / 复刻 / 列表 / 查询 / 更新 / 删除 / 预览。
	// 静态路径（/design、/clone）必须早于 /:id 注册；写操作单独限流桶。
	voiceWrite := middleware.RateLimitN(10, "audio_voice_write")
	voiceRead := middleware.RateLimitN(60, "audio_voice_read")
	v1.POST("/audio/voices/design", voiceWrite, controller.AudioVoiceDesign)
	v1.POST("/audio/voices/clone", voiceWrite, controller.AudioVoiceClone)
	v1.GET("/audio/voices", voiceRead, controller.AudioVoiceList)
	v1.GET("/audio/voices/:id", voiceRead, controller.AudioVoiceGet)
	v1.GET("/audio/voices/:id/preview", voiceRead, controller.AudioVoicePreview)
	v1.HEAD("/audio/voices/:id/preview", voiceRead, controller.AudioVoicePreview)
	v1.PATCH("/audio/voices/:id", voiceWrite, controller.AudioVoiceUpdate)
	v1.DELETE("/audio/voices/:id", voiceWrite, controller.AudioVoiceDelete)
	v1.POST("/moderations", relay.Moderations)
	v1.POST("/rerank", relay.Rerank)
	v1.GET("/account", relay.Account)
	v1.GET("/usage", relay.UsageQuery)
	// 网关只读目录（设计 §4.4.x / N10）：模型列表（含 pricing）、各模态默认（含 allowed）、KEY 维度用量汇总
	v1.GET("/models", controller.GatewayModels)
	v1.GET("/models/defaults", controller.GatewayModelDefaults)
	// D4 对齐 new-api / OpenAI 标准 models.retrieve（须在 /models/defaults 之后注册，静态优先）
	v1.GET("/models/:model", controller.GatewayModelGet)
	// Gemini 通配路径的 /v1 版本：兼容实现同时注册了 /v1beta/models/*path 与
	// /v1/models/*path，后者服务那些把 base_url 填成 `https://host/v1` 的客户端
	// （Gemini SDK 会在后面拼 `models/<name>:动作`，于是整条路径落在 /v1 下）。
	// 不注册的表现是 405（`:model` 路径已存在、方法不符）—— 一个"地址看着对、
	// 就是不通"的错误，而真实原因只是少写了一层路由。
	v1.POST("/models/:model", relay.GeminiCall)
	v1.GET("/usage/summary", relay.UsageSummary)
	// D1 对齐 new-api：billing 配额口（生态客户端余额显示依赖）
	v1.GET("/dashboard/billing/subscription", controller.BillingSubscription)
	v1.GET("/dashboard/billing/usage", controller.BillingUsage)
	// OpenAI 兼容新对话端点（设计 L383）：仅 OpenAI 兼容渠道，否则 400 endpoint_unsupported
	v1.POST("/responses", relay.Responses)
	// Codex 的上下文压缩：上游同名路径，响应形状与 responses 相同。
	v1.POST("/responses/compact", relay.ResponsesCompact)
	// Anthropic Messages 协议入站（与对话补全同一能力、不同线格式）。
	// count_tokens 显式返回 501：给错数字比不给更难查（客户端会按它管理上下文）。
	v1.POST("/messages", relay.Messages)
	v1.POST("/messages/count_tokens", relay.MessagesCountTokens)
	// Gemini 的遗留向量化路径：new-api 把它路由到 Gemini 处理器，存量客户端里有在用。
	// 请求体既可能是 Gemini 形状也可能是 OpenAI 形状（见 geminiconv.embedToUpstream）。
	v1.POST("/engines/:model/embeddings", relay.GeminiCall)
	// Codex 的 alpha 搜索（另有上游 /backend-api/codex/alpha/search）本平台不提供：
	// 交给 NoRoute 回 404 Invalid URL，与 new-api 的 404 一致。

	// 文件上传（S8）：24h 临时托管（KEY 鉴权，不接入计费、不受模型/模态白名单约束）
	v1.POST("/files", controller.FileUpload)
	v1.GET("/files", controller.FileList)
	// get / content 是 OpenAI SDK 的 files.retrieve / files.content 对应物。
	// 只有 upload/list/delete 时，SDK 能传能列能删，却读不回元信息、也下不了内容。
	v1.GET("/files/:id", controller.FileGet)
	v1.HEAD("/files/:id", controller.FileGet)
	v1.GET("/files/:id/content", controller.FileContent)
	v1.HEAD("/files/:id/content", controller.FileContent)
	v1.DELETE("/files/:id", controller.FileDelete)

	// 异步任务与视频生成（S7）：video 主端点 + Sora 别名层（共用 tasks 存储）
	v1.POST("/video/generations", controller.VideoCreate)
	// 再生成（升档）：独立端点，单独一个模型 ID 与价目；关掉该模型即可整体下线。
	v1.POST("/video/regenerations", controller.VideoRegenerate)
	// 查询 / 下载 / 取消全部走 /v1/tasks/*：视频不再有专属读面。
	// 保留一条读面（而不是两套 handler、两种响应形状）是"一个真相源"的要求：
	// 两套并存时，用户永远要问"我该用哪个"，而两套的字段还不一样。
	v1.POST("/videos", controller.VideoCreate)

	// 音乐 / 歌词的异步提交面（B6-2）。
	//
	// 为什么不复用 /v1/video/generations：模态闸门由入口声明（ExpectModality），
	// 复用会让「视频入口 + 音乐模型」按秒价冻结 —— 要么少收要么倒挂。
	// 读面统一走下面的 /v1/tasks（全模态同一套状态与产物接口）。
	v1.POST("/audio/music/generations", controller.MusicCreate)
	v1.POST("/audio/lyrics", controller.LyricsCreate)

	// 统一异步任务读面（B1-2）：全模态同一个入口，产物是独立资源。
	//
	// 这里曾有 `/tasks/:id/contents/:index`：它服务的是富对象 `task.View` 的
	// `contents[].url`，而那个形状已经不在协议面使用（`/v1` 统一扁平 `TaskFlat`）。
	// 保留它只会让「产物到底从哪取」有两个答案 —— 现在只有 artifacts 这一条。
	//
	// 只注册读面（查询/产物/取消）：写面（提交）由各模态专用端点负责，
	// 这样各模态的入参校验能保持在自己的 controller 里。
	if tasksAPIEnabled() {
		v1.GET("/tasks", controller.GatewayTaskList)
		v1.GET("/tasks/:id", controller.GatewayTaskGet)
		// 产物是**独立资源**（new-api 同构）：清单与字节分开取，
		// 轮询状态时不必把几十条产物一起拖回来。
		v1.GET("/tasks/:id/artifacts", controller.GatewayTaskArtifacts)
		// HEAD 与 GET 必须成对：CDN/监控用 `curl -I` 探活是常态，
		// 漏注册会落到 NoRoute（对 /v1 是 404「路径不存在」），把「接口正常」
		// 探成「接口没了」。handler 侧对 HEAD 走元信息轻路径，不读对象字节。
		v1.GET("/tasks/:id/artifacts/:key/content", controller.GatewayTaskArtifactContent)
		v1.HEAD("/tasks/:id/artifacts/:key/content", controller.GatewayTaskArtifactContent)
		v1.DELETE("/tasks/:id", controller.GatewayTaskCancel)
		// OpenAI Video 的读面（提交在下面与 /v1/video/generations 共用 handler）。
		// 与 /v1/tasks/* 同源，形状是视频对象；content 固定取第 0 个产物。
		v1.GET("/videos/:id", controller.GatewayVideoGet)
		v1.GET("/videos/:id/content", controller.GatewayVideoContent)
		v1.HEAD("/videos/:id/content", controller.GatewayVideoContent)
	}
	// 视频查询壳（与 POST /v1/video/generations 配对）：结构与 /v1/tasks/{id}
	// 同源，只多一层 {code,message,data} 与 result_url。
	//
	// 必须与 /v1/tasks 同一个开关：它是任务状态的另一条读面，开关关掉却还能读，
	// 等于"关不掉任务读面"（运维以为已经停止对外提供）。
	if tasksAPIEnabled() {
		v1.GET("/video/generations/:id", controller.GatewayVideoTaskGet)
	}

	// /suno：new-api 的 SUNO 协议面（**顶层路径，无 /v1 前缀**）。
	//
	// 为什么单独一个组：路径前缀由协议规定（已经按 new-api 写好的客户端把
	// `/suno/submit/music` 直接拼在 base_url 后面），而**成功/失败的信封**
	// 也不同（`{code,message,data}`）—— 整棵树必须是 NewAPI 形状。
	//
	// 中间件顺序与 /v1 一致，且 IngressFormat 同样必须在 TokenAuth **之前**：
	// 它决定 401/403 的错误体形状，挂晚了鉴权失败会退回平台信封。
	suno := r.Group("/suno")
	suno.Use(middleware.AccessLog(), middleware.IngressFormat(), relay.PreflightRecorder(), middleware.TokenAuth())
	suno.POST("/submit/:action", controller.SunoSubmit)
	// 读面与 /v1/tasks 同一个开关：运维关掉任务读面时，不该还有一条
	// `/suno/fetch` 能读到同样的东西（那等于关不掉）。
	if tasksAPIEnabled() {
		suno.GET("/fetch/:task_id", controller.SunoFetch)
		suno.POST("/fetch", controller.SunoFetchBatch)
	}

	// /v1beta：Gemini（Google Generative Language）协议面。
	//
	// 为什么单独一个组而不是挂到 /v1 下：路径前缀由协议规定（SDK 把它拼在 base_url 后面），
	// 而**错误体形状**也不同 —— 整棵树必须是 Gemini 形状，不能按端点逐个判。
	//
	// 中间件顺序与 /v1 一致，只有一处差别：GeminiSurface 替代 IngressFormat，
	// 且同样必须在 TokenAuth **之前**（否则 401 是 OpenAI 形状，SDK 只会显示 unknown error）。
	beta := r.Group("/v1beta")
	beta.Use(middleware.AccessLog(), middleware.GeminiSurface(), relay.PreflightRecorder(), middleware.TokenAuth())
	beta.GET("/models", controller.GeminiModelList)
	// 一条路由承接 :generateContent / :streamGenerateContent / :embedContent / :countTokens
	// —— 动作在 :model 参数里（gin 的 param 只以 `/` 终止），handler 切出来再分派。
	beta.POST("/models/:model", relay.GeminiCall)
	// Gemini 的「OpenAI 兼容」层：SDK 只改 base_url 就能用，因此它必须**保持 OpenAI 形状**
	// （错误体也必须是 OpenAI 的，见 middleware.GeminiSurface 的例外分支）。
	beta.GET("/openai/models", controller.GatewayModelsOpenAI)

	// D1 对齐 new-api：不带 /v1 前缀的 billing 口（部分客户端按 OpenAI 老习惯直连 /dashboard/billing/*）
	//
	// 中间件必须与 /v1 组**同一套**：同一份 handler 挂两处，链不同就会出现
	// 「有 request_id / 有调用记录」的差异，401 的错误体形状也会分叉（D6）。
	dash := r.Group("/dashboard")
	dash.Use(middleware.AccessLog(), middleware.IngressFormat(), relay.PreflightRecorder(), middleware.TokenAuth())
	dash.GET("/billing/subscription", controller.BillingSubscription)
	dash.GET("/billing/usage", controller.BillingUsage)
}
