// Package logs 是管理台调用日志查询面（S11）：明细/归档查询、CSV 导出、类型分布与错误排行。
// 事件类型由 status + http_status 在查询层派生（§4.9.9），不落冗余列。
package logs

import (
	"encoding/json"
	"time"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/taskview"
)

// 明细/归档范围。
const (
	ScopeHot     = "hot"
	ScopeArchive = "archive"
)

// Filter 是日志查询条件（明细与归档同构）。
type Filter struct {
	Scope     string
	UserID    uint64
	Model     string
	ChannelID uint64
	// AppID / AppScoped 是「按所属应用筛选」。
	//
	// 口径：应用由 `key_id → api_keys.app_id` 派生（appref 是唯一派生点），
	// 不落冗余列 —— 调用记录是超大表，加列要连带改归档表与 archiveColumns。
	// AppScoped 让「只看平台直连（app_id=0）」可表达；AppID 非 0 时按应用筛。
	AppID     uint64
	AppScoped bool
	// ChannelKeyID 精确筛「渠道里的哪把 key」（管理台排障用；门户不暴露该筛选）。
	ChannelKeyID string
	Modality     string
	Kind         string // 派生事件类型（consume/client_abort/error/upstream_error/pending/rejected:*）
	Status       string // 状态分组（ok/429/err/5xx）
	From         time.Time
	To           time.Time
	// 三个精确检索项（C1）：排障时最先拿到的是 request_id，其次是上游单号，
	// 最后才是「用户报的那条记录 id」。没有它们只能按时间和模型翻页找。
	RequestID         string
	UpstreamRequestID string
	UsageID           uint64
	// CallKind 过滤记录来源（sync/async/plugin/precheck）。
	CallKind string
}

// Item 是明细行视图（含解析出的用户/KEY/渠道展示名与派生事件类型）。
type Item struct {
	ID        uint64    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	UserID    uint64    `json:"user_id"`
	Username  string    `json:"username"`
	KeyID     uint64    `json:"key_id"`
	KeyName   string    `json:"key_name"`
	// AppID / AppName 是这条调用归属的应用（经 key_id 派生）。
	// app_id=0 = 平台直连（用户自建密钥）；AppName 只由 appref 批量补齐。
	// **门户投影不带这两个字段**：PortalItemOf 是逐字段白名单，不拷贝 Item。
	AppID   uint64 `json:"app_id"`
	AppName string `json:"app_name,omitempty"`
	Model   string `json:"model"`
	// ModelIconURL 是模型**生效**图标的可渲染地址（自有 → 供应商回落，见 iconindex）。
	// 历史行必须有图标：改完名字/图标后回看三天前的调用，认模型靠的就是这张图。
	ModelIconURL string `json:"model_icon_url"`
	ChannelID    uint64 `json:"channel_id"`
	// ChannelKeyID 是实际出站的上游渠道密钥标识（HMAC 指纹，非明文）。
	// **只在管理台出现**：门户投影必须清空 —— 它回答"走了哪把上游 key"，
	// 属于供应链信息，与 ChannelName 同一级别（portal_leak_test 守着）。
	ChannelKeyID string `json:"channel_key_id"`
	// ChannelName 只下发给管理台；门户详情必须清空（见 Detail 的门户裁剪）。
	ChannelName string `json:"channel_name"`
	// ChannelIconURL 同理只在管理台出现：门户投影一旦带出渠道信息，
	// 就等于把"这张请求走了哪个上游"泄露给终端用户（portal_leak_test 守着这条）。
	ChannelIconURL string `json:"channel_icon_url"`
	// AdapterID 用于区分 plugin:<id> 与内置适配器（插件排障第一步就是确认"这条是不是插件的"）
	AdapterID         string `json:"adapter_id"`
	Modality          string `json:"modality"`
	Kind              string `json:"kind"`
	Status            string `json:"status"`
	HTTPStatus        int    `json:"http_status"`
	PromptTokens      int64  `json:"prompt_tokens"`
	CompletionTokens  int64  `json:"completion_tokens"`
	TotalTokens       int64  `json:"total_tokens"`
	CacheTokens       int64  `json:"cache_tokens"`
	ImageTokens       int64  `json:"image_tokens"`
	AudioInputTokens  int64  `json:"audio_input_tokens"`
	AudioOutputTokens int64  `json:"audio_output_tokens"`
	// Charge / Cost 单位是**微**（1 货币单位 = 1e6 微）。
	Charge int64 `json:"charge"`
	Cost   int64 `json:"cost"`
	// LatencyMs 是**总耗时**（finished_at − started_at，含重试与排队）。
	// ElapsedMs 是"进行中"的实时值（finished_at 为空时按 now() 算）；终态两者相等。
	LatencyMs int   `json:"latency_ms"`
	ElapsedMs int64 `json:"elapsed_ms"`
	// UpstreamMs 是最后一次上游调用的耗时：与总耗时一起看才能判断慢在网关还是上游。
	UpstreamMs   int `json:"upstream_ms"`
	FirstTokenMs int `json:"first_token_ms"`
	Attempts     int `json:"attempts"`

	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`

	ErrorMsg  string `json:"error_msg"`
	IsStream  bool   `json:"is_stream"`
	IP        string `json:"ip"`
	RequestID string `json:"request_id"`
	// UpstreamRequestID 是上游开单号：与上游对账时唯一的共同标识。
	UpstreamRequestID string `json:"upstream_request_id"`
	// 计费口径（S8 整改）：来源 upstream|mixed|estimated|none|unknown；异常标记逗号分隔。
	UsageSource string `json:"usage_source,omitempty"`
	Anomaly     string `json:"anomaly,omitempty"`
	// CallKind 区分 sync/async/plugin/precheck；TaskID 指回异步任务（0 = 同步）。
	CallKind string `json:"call_kind"`
	// TaskID 是**内部自增号**，只做外键/排障用，`json:"-"` 保证它永远不会被
	// 当成任务号下发。对外任务号只有 TaskPublicID 一个来源。
	//
	// 为什么要显式写 json:"-"：结构体上原本是 `json:"task_id"`，一旦有人把这个
	// 内部结构直接序列化（debug 口、日志回放、导出），客户端拿到的就是
	// `task_id: 1024` —— 填回 /v1/tasks/1024 必然 400，而错误信息只说"任务号无效"。
	TaskID uint64 `json:"-"`
	// TaskPublicID 是任务号（`task_` 前缀），**只给控制面投影用**，不进 JSON：
	// 这个结构同时被管理台序列化，多一个键就是多一个没人读的字段。
	TaskPublicID string `json:"-"`
	Group        string `json:"group"`
	// Currency 是行内快照的结算币种：金额列必须用**当时的**币种展示，
	// 用当前值会让历史记录在改配置后自行"变价"，对账永远对不上。
	Currency string `json:"currency,omitempty"`
}

// KindStat 是事件类型分布项。
type KindStat struct {
	Label string `json:"label"`
	Value int64  `json:"value"`
}

// ErrorStat 是错误排行项（label + 次数 + 占比）。
type ErrorStat struct {
	Label string  `json:"label"`
	Value int64   `json:"value"`
	Share float64 `json:"share"`
}

// Analytics 是日志分析视图（类型分布 + 错误排行）。
type Analytics struct {
	Kinds  []KindStat  `json:"kinds"`
	Errors []ErrorStat `json:"errors"`
}

// elapsedExpr 返回"已进行多久"的毫秒表达式（数据库时钟）。
//
// 用 DB 时钟而不是应用时钟：多副本部署时各机器时钟可能差几秒，
// 前端再拿自己的时钟去补，三者叠加后"进行中 3s"这种短记录会跳来跳去。
// started_at 为 NULL 的历史行回落 created_at（Freeze 就是建行时刻，语义等价）。
const elapsedExpr = `(EXTRACT(EPOCH FROM (COALESCE(finished_at, now()) - COALESCE(started_at, created_at))) * 1000)::bigint`

const rawColumns = `id, created_at, user_id, key_id, channel_id, channel_key_id, adapter_id, model, modality, kind, status,
	http_status, prompt_tokens, completion_tokens, cache_tokens, image_tokens,
	audio_input_tokens, audio_output_tokens, charge, cost, latency_ms,
	error_msg, error_code, is_stream, ip, request_id, upstream_request_id,
	usage_source, anomaly, call_kind, task_id, "group",
	started_at, finished_at, upstream_ms, first_token_ms, attempts, currency,
	` + elapsedExpr + ` AS elapsed_ms`

// insufficientCond 是「额度不足」的判据片段（SQL 与 kindOf 共用一份语义）。
//
// 为什么不能只看 http_status：402 是内部码，协议面按兼容要求已改成 403，
// 于是 403 同时承载「余额不足」与「权限不足」。业务码落列之后按码判定，
// 历史行（error_code 为空）才退回 402。
const insufficientCond = `(COALESCE(error_code, '') IN ('insufficient_balance', 'request_quota_exceeded')` +
	` OR (COALESCE(error_code, '') = '' AND http_status = 402))`

/* ------------------------------ 查询 ------------------------------ */

// RawRow 是明细行的数据库形态（列清单见 rawColumns）。
//
// 必须是**导出**类型：详情查询用 `struct { RawRow; ... }` 内嵌它，
// 而 GORM 的 Scan 按字段的可导出性决定是否解析 —— 内嵌未导出类型会被整体跳过，
// 结果是「SQL 成功、结构体全零」，详情页一片空白却没有任何报错。
// 这条踩过：detail_test.go 的列对齐用例就是为了不再踩第二次。
type RawRow struct {
	ID                uint64
	CreatedAt         time.Time
	UserID            uint64
	KeyID             uint64
	ChannelID         uint64
	ChannelKeyID      string
	AdapterID         string
	Model             string
	Modality          string
	Kind              string
	Status            string
	HTTPStatus        int
	PromptTokens      int64
	CompletionTokens  int64
	CacheTokens       int64
	ImageTokens       int64
	AudioInputTokens  int64
	AudioOutputTokens int64
	Charge            int64
	Cost              int64
	LatencyMs         int
	ErrorMsg          string
	ErrorCode         string
	IsStream          bool
	IP                string
	RequestID         string
	UpstreamRequestID string
	UsageSource       string
	Anomaly           string
	CallKind          string
	TaskID            uint64
	Group             string
	StartedAt         *time.Time
	FinishedAt        *time.Time
	UpstreamMs        int
	FirstTokenMs      int
	Attempts          int
	ElapsedMs         int64
	// Currency 是本次调用的结算币种（空串 = 老行，按当前结算币种展示）。
	Currency string
}

// toItem 把数据库行转成对外视图（展示名由调用方补齐）。
func (r RawRow) toItem() Item {
	return Item{
		ID: r.ID, CreatedAt: r.CreatedAt,
		UserID: r.UserID, KeyID: r.KeyID,
		Model: r.Model, ChannelID: r.ChannelID, ChannelKeyID: r.ChannelKeyID, AdapterID: r.AdapterID,
		Modality: r.Modality,
		Kind:     kindOf(r.Status, r.HTTPStatus, r.ErrorCode), Status: r.Status, HTTPStatus: r.HTTPStatus,
		PromptTokens: r.PromptTokens, CompletionTokens: r.CompletionTokens,
		TotalTokens:       r.PromptTokens + r.CompletionTokens,
		CacheTokens:       r.CacheTokens,
		ImageTokens:       r.ImageTokens,
		AudioInputTokens:  r.AudioInputTokens,
		AudioOutputTokens: r.AudioOutputTokens,
		Charge:            r.Charge, Cost: r.Cost,
		LatencyMs: r.LatencyMs, ElapsedMs: r.ElapsedMs,
		UpstreamMs: r.UpstreamMs, FirstTokenMs: r.FirstTokenMs, Attempts: r.Attempts,
		StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
		ErrorMsg: r.ErrorMsg, IsStream: r.IsStream, IP: r.IP,
		RequestID: r.RequestID, UpstreamRequestID: r.UpstreamRequestID,
		UsageSource: r.UsageSource, Anomaly: r.Anomaly,
		CallKind: r.CallKind, TaskID: r.TaskID, Group: r.Group,
		Currency: currencyOr(r.Currency),
	}
}

/* ------------------------------ 详情 ------------------------------ */

// IOView 是 call_io 的对外视图（原始报文 + 媒体链接）。
//
// 报文随详情一次性返回而不是另开下载端点：单条上限 256 KiB（gzip 由中间件负责），
// 多一次往返换不来任何收益；「下载原文」在前端用 Blob 本地生成即可。
type IOView struct {
	ReqRaw       string `json:"req_raw,omitempty"`
	ReqBytes     int64  `json:"req_bytes"`
	ReqSHA256    string `json:"req_sha256,omitempty"`
	ReqTruncated bool   `json:"req_truncated"`
	RespRaw      string `json:"resp_raw,omitempty"`
	RespError    string `json:"resp_error,omitempty"`
	RespBytes    int64  `json:"resp_bytes"`
	// DeliveredRaw 是**客户端真正收到**的响应体（媒体直链改写 / 协议转码之后）。
	// 空 = 与 RespRaw 相同（普通透传不存第二份）。门户读它，管理台看 RespRaw。
	DeliveredRaw string            `json:"delivered_raw,omitempty"`
	SSEFrames    int               `json:"sse_frames"`
	Media        []model.MediaItem `json:"media,omitempty"`
	// ReqSource 说明 ReqRaw 的可信度：raw / rebuilt / submit_body / snapshot。
	// 空值表示 C1 之前的历史行（前端按 call_kind 推断后展示）。
	ReqSource string `json:"req_source,omitempty"`
	// ParamsSnapshot 是 tasks.request_params：**计费/展示快照，不是请求体**。
	// 只有 submit_body 缺失时才把它降级为 ReqRaw（ReqSource=snapshot）。
	ParamsSnapshot string `json:"params_snapshot,omitempty"`
	// RespSource 说明 RespRaw 的来源：raw / aggregate（流式拼接）/ usage / none。
	RespSource string `json:"resp_source,omitempty"`
	// BodyMode 是本行正文口径：full / meta（空 = 该列上线前的历史行）。
	//
	// 前端据此决定是否提示「这是结构摘要」—— 不再靠猜 JSON 里有没有 _meta。
	BodyMode string `json:"body_mode,omitempty"`

	// ---------- 实际出站报文 ----------
	//
	// 与 ReqRaw（客户端发进来的）分开展示：排障要能一眼看出平台改了什么。
	UpstreamRaw       string `json:"upstream_raw,omitempty"`
	UpstreamBytes     int64  `json:"upstream_bytes"`
	UpstreamTruncated bool   `json:"upstream_truncated"`
	// UpstreamSource：tap / tap-meta / tap-skipped / snapshot。
	UpstreamSource string `json:"upstream_source,omitempty"`
	UpstreamURL    string `json:"upstream_url,omitempty"`
	// UpstreamStatus 为 0 表示未收到响应（连接失败/超时）。
	UpstreamStatus   int `json:"upstream_status"`
	UpstreamAttempts int `json:"upstream_attempts"`
}

// Detail 是单条调用记录的完整视图。
type Detail struct {
	Item
	RequestDigest      string `json:"request_digest,omitempty"`
	RawUsage           string `json:"raw_usage,omitempty"`
	UsageSemantic      string `json:"usage_semantic,omitempty"`
	ImageSpec          string `json:"image_spec,omitempty"`
	ImageRatio         string `json:"image_ratio,omitempty"`
	ImageSpecSource    string `json:"image_spec_source,omitempty"`
	ImageQuality       string `json:"image_quality,omitempty"`
	ImageN             int64  `json:"image_n"`
	AudioDurationSecs  int64  `json:"audio_duration_secs"`
	AudioChars         int64  `json:"audio_chars"`
	RerankDocs         int64  `json:"rerank_docs"`
	VideoResolution    string `json:"video_resolution,omitempty"`
	VideoSeconds       int64  `json:"video_seconds"`
	VideoSecondsSource string `json:"video_seconds_source,omitempty"`
	RefImages          int64  `json:"ref_images"`
	RefVideos          int64  `json:"ref_videos"`
	RefAudios          int64  `json:"ref_audios"`
	RefVideoSeconds    int64  `json:"ref_video_seconds"`
	TierPrice          int64  `json:"tier_price"`
	TierSource         string `json:"tier_source,omitempty"`
	ChargeBeforeCap    int64  `json:"charge_before_cap"`
	CapReason          string `json:"cap_reason,omitempty"`
	Frozen             int64  `json:"frozen"`
	// BillingMode 是计费方式的对外口径：tokens / call / spec（与 models.billing_mode 同值）。
	//
	// 由定价快照的 billing_mode 派生后单独下发：门户拿不到快照（含单价等平台定价参数），
	// 但"这笔钱按什么算的"必须能解释 —— 给一个枚举就够了，既够生成结论句，也不泄漏单价。
	BillingMode string `json:"billing_mode,omitempty"`
	// Currency 是行内快照的结算币种（老行按当前结算币种展示）。
	Currency        string          `json:"currency,omitempty"`
	PricingSnapshot json.RawMessage `json:"pricing_snapshot,omitempty"`
	IO              *IOView         `json:"call_io,omitempty"`
	// Task 是关联的异步任务，形状与 /v1/tasks/{id} **同一个结构体**（taskview.View）。
	//
	// 以前这里是一个自造的 TaskRef（id 是数字、时间 RFC3339、error 是裸字符串、
	// contents 没有 url），于是"同一个任务"在调用记录与任务端点里长得不一样。
	// 形状只有 taskview 一处（logs 不能 import task：relay → logs → task → relay）。
	Task *taskview.View `json:"task,omitempty"`
	// TaskErrorMsg 是任务的**上游/平台原文**（仅管理台详情下发，门户投影不复制它）。
	//
	// 为什么单独一个字段而不是塞进 View：View 是**全站共用**的任务对象，
	// 门户/应用面读的是同一个结构体 —— 往里放原文字段等于把「上游域名 + 真实模型名」
	// 一起发给用户。原文只属于"排障视角"，跟着调用记录走。
	TaskErrorMsg string `json:"task_error_msg,omitempty"`
}
