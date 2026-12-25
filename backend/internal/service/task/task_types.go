package task

import (
	"errors"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/metrics"
)

// RefSummary 是素材摘要（§4.7.2：仅 kind/sha256/size_bytes，不含素材本体）。
type RefSummary struct {
	Kind      string `json:"kind"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

// SubmitRequest 是异步任务提交的解析视图（§4.7.2 / §4.7.6）。
type SubmitRequest struct {
	Model      string
	Prompt     string
	Seconds    int64
	Resolution string // 归一化后的档位键：480p/720p/1080p（无法识别则原样，交由计价拒绝）
	Refs       []RefSummary
	Body       []byte // 原始请求体（转发用：model 字段由适配器按绑定别名替换）
	Params     params // 落库快照（仅参数 + 素材摘要）

	// RefVideoSeconds 是参考视频累计秒数（由 Submit 在冻结前探测后回填）。
	// 单值口径：不放进 RefSummary，避免「冻结」与「结算」出现两条聚合路径。
	RefVideoSeconds int64

	// SourceTaskRef 是再生成请求里的**平台**任务号原文（`task_` 前缀，不落库：
	// 落库的是换好的上游号）。
	//
	// 存原文而不是当场解析成数值：解析要查库、要判归属，而 Parse* 是纯函数；
	// 归属边界在 applyRegeneration 的 SQL 里（user_id + app_id 一起判）。
	SourceTaskRef string

	// links 为素材原始链接（与 Refs 同序；不落库、不对外），供 Submit 做 DNS 解析后 SSRF 校验（S8 补全）。
	links []string
	// hasInlineVideo 表示含 data: 内联参考视频（读不到时长 → 按秒计费时必须在冻结前拒）。
	hasInlineVideo bool

	// MaskURL 是图像蒙版地址（由模型配置 maskField 统一抽取，入站兼容 mask_url/mask）。
	//
	// 只用于提交前的公网校验：不落 params、不计入素材费；原文随 submit_body 落库，
	// 重试按当前模型配置重新抽取。出站字段名唯一来自模型配置 capabilities.image.maskField。
	MaskURL string

	// VideoMode 是客户端声明的视频模式（`video_mode` 控制字段）。
	//
	// 不转发给上游：入口解析后即删除，仅用于形状校验与计费归类
	// （i2v 主图按 frame 计，与修复前价格一致）。缺省 = 老客户端，行为不变。
	VideoMode string
}

// inputRefItem 是 input_reference 的一项（type + 三种链接字段）。
type inputRefItem struct {
	Type     string `json:"type"`
	ImageURL string `json:"image_url"`
	AudioURL string `json:"audio_url"`
	VideoURL string `json:"video_url"`
}

// refCollect 是一次素材解析的产物（三个视图同序，供计费与重放各自消费）。
type refCollect struct {
	refs       []RefSummary
	links      []string
	storedRefs []InputRefSummary
	hasInline  bool
	// hasInlineVideo 只标内联**参考视频**：参考视频按秒计费但内联体读不到时长，
	// 必须在冻结前拒（内联图片不受影响，它有固定单价）。
	hasInlineVideo bool
}

// InputRefSummary 是素材引用摘要（type + 可重放的 URL）。
//
// 与 RefSummary 的分工：RefSummary 只服务计费（kind/sha256/size），
// InputRefSummary 只服务「重试时重建上游请求」。两者并存是因为
// usageOf 的口径不能动（存量任务与对账都依赖它），而重放需要 type 与 URL。
type InputRefSummary struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

// params 是 tasks.request_params 的存储视图。
type params struct {
	Model      string         `json:"model"`
	Prompt     string         `json:"prompt,omitempty"`
	Seconds    int64          `json:"seconds"`
	Resolution string         `json:"resolution"`
	References []RefSummary   `json:"references,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"` // 厂商私有参数透传快照（D3：对齐 new-api 响应模型）
	// VideoMode 是视频模式审计字段（不参与重放、不影响计费：计费看 References[].kind）。
	VideoMode string `json:"video_mode,omitempty"`
	// InputRef 是 http(s) 素材引用（不含内联素材），供重试重建请求（v2 修复错账）。
	InputRef []InputRefSummary `json:"input_ref,omitempty"`
	// HasInline 表示请求里含 data: 内联素材：这类任务无法重放（内联体不落库），必须拒绝重试。
	HasInline bool `json:"has_inline,omitempty"`
	// Seed 是随机种子（顶层 seed 或 metadata.seed），任务表无独立列，靠它重放。
	Seed *int64 `json:"seed,omitempty"`
	// RefVideoSeconds 是参考视频累计秒数（冻结与结算共用这一个值）。
	RefVideoSeconds int64 `json:"ref_video_seconds,omitempty"`
	// Kind 是任务子类型："regeneration" 表示再生成；生成留空（旧任务天然兼容）。
	Kind string `json:"kind,omitempty"`
	// SecondsAuto 表示上游使用「智能时长」（如 Ark 的 duration=-1）。
	//
	// 为什么要独立字段而不是用 Seconds=-1 表达：
	//   - Seconds 是**计费基准**，必须是正数（0 或负会被 clamp 成 0 → 0 元冻结 → 白送）；
	//   - 上游参数需要的是 -1。两个语义必须分开存，否则总有一边是错的。
	// 重放（videoReplay）与结算（usageOf）分别读这两个字段。
	SecondsAuto bool `json:"seconds_auto,omitempty"`
	// SourceUpstream 是再生成源任务的**上游**任务号（重放用，平台任务号换成它才能再次提交）。
	SourceUpstream string `json:"source_upstream,omitempty"`
	// SeqImageGen / MaxImages / LayerDecomp 是「一次调用可能产出几张」的三个入参。
	//
	// 必须落库：提交期用它算冻结张数，重放与结算都要复原同一个数。
	// 以前异步链路根本不解析它们（直接 400 拒掉组图），因为冻结口径只有 relay 有。
	SeqImageGen string `json:"seq_image_gen,omitempty"`
	MaxImages   int64  `json:"max_images,omitempty"`
	LayerDecomp bool   `json:"layer_decomp,omitempty"`
	// LayerMaxImages 是 layer_decomposition_options.max_images（0 = 未指定）。
	LayerMaxImages int64 `json:"layer_max_images,omitempty"`
	// Anomaly 是提交期产生的对账标记（档位未配价、未传时长…），结算时并进 usages.anomaly。
	//
	// 参数不再被拦截之后，"平台按兜底口径计费"这件事只能靠标记留证：
	// 否则「请求 1440p、按 1080p 收」永远没人发现。
	Anomaly string `json:"anomaly,omitempty"`

	// ---- 多模态参数（图像 / 音乐 / 歌词）----
	//
	// 为什么要整体落库：tasks 表只存参数快照，不存原始请求体。这些字段不落库的话，
	// 重试（replayedBody）与结算（usageOf）都读不到——前者会把「2 张 2K」重放成「1 张默认」，
	// 后者会按错档位计价。全部带 omitempty，旧任务的反序列化结果与改造前逐字节一致。
	// ImageSpec 是**归一后的计费档位**（1K/2K/3K/4K；空 = 价目表推不出默认档）。
	//
	// 它只服务计费，绝不写回重放体：把用户的 2048x1152 重放成 "2K" 会让上游改出方形图，
	// 把原本没写 size 的请求重放成 "2K" 会让上游默认档被替换（nano-banana v1 甚至直接 400）。
	ImageSpec string `json:"image_spec,omitempty"`
	// SizeRaw / ResolutionRaw / ImageSizeRaw 是用户原文，重放体只认它们。
	SizeRaw       string `json:"size_raw,omitempty"`
	ResolutionRaw string `json:"resolution_raw,omitempty"`
	ImageSizeRaw  string `json:"image_size_raw,omitempty"`
	// ImageRatio / ImageExplicit / ImageSource 是归一结果的留痕（比例、是否用户显式指定、来源）。
	ImageRatio    string `json:"image_ratio,omitempty"`
	ImageExplicit bool   `json:"image_explicit,omitempty"`
	ImageSource   string `json:"image_source,omitempty"`
	// ImageN 是单次生成张数（0 视为未传，落库前归一为 1）。
	ImageN int64 `json:"image_n,omitempty"`
	// AspectRatio / Quality 只透传给上游，不参与计价（计价维度必须收敛在档位×张数上）。
	AspectRatio string `json:"aspect_ratio,omitempty"`
	Quality     string `json:"quality,omitempty"`
	// Background 是图像编辑参数（透明背景），只透传。
	//
	// 蒙版不在这里：它的平台契约名是 mask_url，原文随 tasks.submit_body 一起落库，
	// 再在快照里存一份同义字段就是第二个出处（改名时必然只改一处）。
	Background string `json:"background,omitempty"`
	// MusicMV / Tags / Title 是音乐生成参数（模型版本 / 风格标签 / 标题）。
	MusicMV string `json:"music_mv,omitempty"`
	// MusicAction 是这条音乐任务的**动作**（music / lyrics）。
	//
	// 必须落库：`/suno/fetch` 要回的是动作，而任务行里只有模态（都是 music）。
	// 靠产物是音频还是文本来反推在**未完成时**推不出来 —— 客户端恰恰在未完成时
	// 查得最频繁。
	MusicAction string `json:"music_action,omitempty"`
	// MusicClips 是**按条计费**（per_clip）音乐任务在冻结期写入的计费条数。
	//
	// 为什么落在 params 而不是 usages 新列：结算期 `usageOf(t)` 只有这一行可读，
	// 而 ImageN 已经在冻结/结算/回收三处打通 —— 把"件数"复用成同一个字段，
	// 口径就只可能有一套（per_image 是张、per_clip 是条）。
	MusicClips int64  `json:"music_clips,omitempty"`
	Tags       string `json:"tags,omitempty"`
	Title      string `json:"title,omitempty"`
}

// KindRegeneration 是再生成任务的 params.Kind 取值。
const KindRegeneration = "regeneration"

// SubmitInput 是提交入参（Key 提供归属与白名单，Group 为调用分组）。
type SubmitInput struct {
	Key       *model.APIKey
	Group     string
	IP        string
	RequestID string
	Req       *SubmitRequest
	// ExpectModality 是调用入口声明的模态（video/image/music/audio）：提交前与模型模态比对。
	//
	// 为什么必须在服务层再校验一次：relayRequest 的模态闸门只覆盖同步端点；
	// 异步端点直接进 Submit，若不校验，一个 quota_type=0 的 chat 模型被拿去建视频任务时
	// Estimate 恒为 0（异步链路不做 token 估算），跑完就是免费出片。
	ExpectModality string
	// EndpointKey 是**入站端点**（models.endpoints 写法，如 "video/generations"），
	// 由 controller 按路由填写，是能力判定与适配器出站的唯一依据。
	//
	// 为什么不让服务层按 modality 推：一个模态可能对应多个异步端点（video 有 generations
	// 与 regenerations，music 有 music 与 lyrics），按模态推会把再生成当普通生成提交。
	// 空串 = 重试路径：只要求「该适配器能做异步」。
	EndpointKey string
	// IdempotencyKey 是客户端声明的幂等键（B4-2，来自 Idempotency-Key 头）。
	//
	// 语义：同一 KEY + 同一幂等键只建一个任务，重复提交直接返回首次创建的任务行。
	// 为什么这个能力必须存在：提交是「冻结 + 上游建单」两步，客户端超时重试时
	// 第一次可能已经成功——不幂等就是上游双倍成本 + 用户被冻结两次。
	// 空串 = 不启用（既有行为逐字不变）。
	IdempotencyKey string
	// RawBody 是客户端提交的原始请求体，只用于调用记录（call_io）。
	//
	// 为什么在 controller 传而不是 service 里回读 gin.Context：
	// service 层不应该知道 HTTP 细节；而且 body 在 controller 里已经读出来
	// （readSubmitBody），再读一次只会拿到空。
	RawBody []byte
	// ReqSource 标注 RawBody 的形态：raw（客户端 JSON 原样）/
	// rebuilt（multipart 被平台重构成 JSON，文件已转 data:）。
	ReqSource string
}

// Scope 限定任务归属（0 表示该维度不限制）。
//
// 注意：**零值不等于「全表」**。空 Scope 在过去等价于「不加任何条件」，
// 那是一个危险默认 —— 未来新增一个 handler 忘了传归属，就是越权读写别人的任务，
// 而且不留痕迹。现在必须显式写 AllScope()，零值会被拒绝（见 ErrScopeRequired）。
type Scope struct {
	UserID uint64
	KeyID  uint64
	// All 是**显式**的「不限定归属」：只给管理端与签名媒体路径用。
	All bool
}

// AllScope 是显式的「不限定归属」。调用它就等于在代码里写明"我知道我在跨用户读"，
// 评审时能被看见；空 Scope 则会让评审以为「这里限定了，只是值恰好是 0」。
func AllScope() Scope { return Scope{All: true} }

// bounded 报告本作用域是否显式限定了归属。
func (s Scope) bounded() bool { return s.All || s.UserID != 0 || s.KeyID != 0 }

// ErrScopeRequired 表示调用方没给任何归属限制（编程错误，不是用户错误）。
//
// 对外不暴露：handler 应当把它当成 500 处理，并在日志里带上调用点。
var ErrScopeRequired = errors.New("task: 查询任务必须显式限定归属（管理端请用 AllScope()）")

// applyScope 把作用域条件挂到查询上。
func (s Scope) applyScope(q *gorm.DB) *gorm.DB {
	if s.UserID != 0 {
		q = q.Where("user_id = ?", s.UserID)
	}
	if s.KeyID != 0 {
		q = q.Where("key_id = ?", s.KeyID)
	}
	return q
}

// rejectEmptyScope 是所有「按 id/号查任务」入口的统一闸门。
//
// 返回 error 而不是 panic：panic 会丢掉整个请求上下文（谁在调、参数是什么），
// 而这正是一个越权 bug 最需要的信息。
func rejectEmptyScope(op string, scope Scope, id uint64) error {
	if scope.bounded() {
		return nil
	}
	logger.L().Error("任务查询未限定归属，已拒绝（请改用 task.AllScope()）",
		zap.String("op", op), zap.Uint64("task_id", id), zap.Bool("task_scope_missing", true))
	metrics.Inc(metrics.NameTaskScopeMissing, "op", op)
	return ErrScopeRequired
}

// ListFilter 是任务列表筛选（T21 分页 + 状态/模型/用户）。
//
// After 是游标（只取 id 更小的记录，配合 id DESC 的倒序），用于 /v1/tasks 的
// after/has_more 契约；与 Page 互斥，给了 After 就忽略 Page。
type ListFilter struct {
	Status   string
	Model    string
	Modality string
	UserID   uint64
	// AppID / AppScoped 按「任务归属的应用」过滤。
	// 归因链 tasks.key_id → api_keys.app_id（appref 是唯一派生点），不落冗余列。
	// AppScoped 让「只看平台直连（app_id=0）」可表达 —— 缺了它，0 只能当「没传」。
	AppID     uint64
	AppScoped bool
	Page      int
	PageSize  int
	After     uint64
	// OrderBy 是已过白名单校验的 ORDER BY 片段（空 = 历史默认 `id DESC`）。
	//
	// 只认"能安全拼进 SQL 的片段"：对外字段名到列的映射与白名单校验都在 handler
	// （pkg/sorting），service 不再看 `sort` 原文。
	// 给了 After（游标分页）时它会被忽略 —— 见 List 里的说明。
	OrderBy string
}
