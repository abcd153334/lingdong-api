package spec

import (
	"encoding/json"
	"errors"
	"lingdong-api/internal/pkg/taskstate"
	"lingdong-api/internal/relay"
	"regexp"
	"strings"
)

// 限额（与 schema 目录下发的 limits 同源，改动只改这里）。
const (
	MaxEndpoints    = 32
	MaxConstKeys    = 32
	MaxCopyKeys     = 32
	MaxArrays       = 8
	MaxArrayItems   = 16
	MaxStaticQuery  = 8
	MaxPathLen      = 512
	MaxSpecBytes    = 64 * 1024
	MaxSlugLen      = 32
	MaxLabelRunes   = 32
	PollKeySuffix   = "@poll"
	MaxJSONPathDeep = 6
	// MaxRequestFields 是一个端点最多声明几个「调用方可额外传」的字段。
	MaxRequestFields = 16
	// MaxRequestFieldEnum 是枚举类型字段的取值上限。
	MaxRequestFieldEnum = 32
	// MaxPathVars 是上游路径里最多几个占位符。
	MaxPathVars = 8
	// MaxFieldDescLen 是扩展字段说明的字数上限（它会进公网文档）。
	MaxFieldDescLen = 200
	// MaxSelectorWhere 是产物过滤条件的条数上限。
	MaxSelectorWhere = 4
)

// 异步规格的两种形态（AsyncSpec.Mode）。
const (
	// AsyncModeTask 是默认形态：提交只拿上游任务号，平台落 tasks 表，
	// 由 worker 按统一节奏轮询 —— 适合视频/音乐这类分钟级任务。
	AsyncModeTask = "task"
	// AsyncModeBridge 是**同步桥接**：提交后由本适配器在本次请求内自旋等待，
	// 拿到产物后直接作为同步响应返回。
	//
	// 为什么必须有它：大量厂商的 TTS/图像接口只有「提交 + 查询」两个端点，
	// 而 OpenAI 契约里 /v1/audio/speech 是同步二进制。没有桥接时这类厂商
	// 只能被写成内置适配器（改代码），规格 DSL 完全用不上 —— 这正是
	// 「AI 无法完成非标 API 接入」的结构性原因。
	AsyncModeBridge = "bridge"
)

// 桥接等待的默认值与边界（保存期校验与运行期共用同一份常量）。
const (
	// DefaultBridgeTimeoutSecs 是未声明 timeout_secs 时的等待上限。
	// 120s 覆盖 5 万字以内的 TTS（实测约 1 分钟），同时远小于 nginx 的 proxy_read_timeout。
	DefaultBridgeTimeoutSecs = 120
	// MaxBridgeTimeoutSecs 是等待上限的硬顶（必须小于反向代理超时，否则用户拿到代理的 504）。
	//
	// **改这个值必须同时改 worker.usageReclaimTTL**（要求 TTL > 本值 + 结算余量）：
	// TTL 短于等待上限时，在途请求会被回收任务提前结算，真结算静默失败。
	MaxBridgeTimeoutSecs    = 900
	DefaultBridgeIntervalMs = 1000
	MinBridgeIntervalMs     = 200
	MaxBridgeIntervalMs     = 5000
	// BridgeMaxArtifactBytes 是桥接下载产物的上限（音频/图片，32 MiB）。
	// 与内置 openai 适配器的 maxTTSBodyBytes 同值：两条链路对"多大算超限"必须一致。
	// BridgeMaxArtifactBytes 与二进制端点的读取上限同源（relay.MaxBinaryBodyBytes），
	// 两边各写一个 32MiB 的话，调大时必然漏掉其中一处。
	BridgeMaxArtifactBytes = relay.MaxBinaryBodyBytes
)

// StatusStates 是轮询状态全集（status_map 的键）。导出给字段字典用：
// 枚举只能有一处定义，否则文档写 four states 与实际校验分叉。
//
// canceled 是第五态：上游「已取消」既不是成功也不是失败，混进 failed 会让
// 台账分不清「用户取消」与「上游出错」，而取消是不该记渠道故障的。
var StatusStates = append([]string(nil), taskstate.All...)

// SlugPattern 是规格 slug 的格式（进 channels.adapter_id 的 spec:<slug>）。
// 导出后由 slugRe 编译、由字段字典下发 —— 两处用同一个字符串。
const SlugPattern = `^[a-z][a-z0-9-]{1,31}$`

// 鉴权头白名单：只允许这些头名承载渠道密钥。
//
// 为什么必须白名单：规格是运营/AI 写的数据，若允许任意头名，就能写
// `Host`、`X-Forwarded-For`、`Content-Length` 这类会改变请求语义的头，
// 等于把 HTTP 客户端的一部分控制权交给数据。
var allowedAuthHeaders = map[string]bool{
	"authorization":     true,
	"x-api-key":         true,
	"api-key":           true,
	"x-goog-api-key":    true,
	"x-dashscope-async": true,
	"x-auth-token":      true,
	"token":             true,
	"apikey":            true,
	"x-token":           true,
	"x-access-token":    true,
	"x-key":             true,
	"access-token":      true,
}

var (
	slugRe      = regexp.MustCompile(SlugPattern)
	identRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	jsonPath    = regexp.MustCompile(`^\$(\.[A-Za-z_][A-Za-z0-9_]*|\[[0-9]+\]|\[\*\])+$`)
	reqRefRe    = regexp.MustCompile(`^\$req\.[A-Za-z_][A-Za-z0-9_.]*$`)
	safePath    = regexp.MustCompile(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/{}<>-]*$`)
	clampName   = regexp.MustCompile(`[^A-Za-z0-9_.-]`)
	fieldNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)
	pathVarRe   = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	// pathVarValueRe 是**占位符取值**的白名单：路径段里不许出现斜杠、问号、井号、点段。
	pathVarValueRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~:@-]{0,127}$`)
)

// Spec 是一份规格的完整形状（对应 adapter_specs.spec 列）。
type Spec struct {
	// Slug 是规格的稳定标识，进 channels.adapter_id（spec:<slug>）；创建后不可改。
	Slug  string `json:"slug"`
	Label string `json:"label"`
	// Vendor 是 vendors.id，只用于展示与归组，不参与选路。
	Vendor    string              `json:"vendor,omitempty"`
	Endpoints map[string]Endpoint `json:"endpoints"`
}

// Endpoint 是一个端点的请求/响应映射规则。
type Endpoint struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	// Auth 缺省沿用规格级（本实现只支持端点级，缺省 = 用渠道密钥放在 Authorization: Bearer）。
	Auth *Auth `json:"auth,omitempty"`
	// Query 是常量查询参数（不超过 8 个）。
	Query map[string]string `json:"query,omitempty"`
	// RequestFields 声明「调用方在本接入上可以额外传哪些参数」。
	//
	// 它不是搬运规则：真正发给上游仍由 body.copy / body.arrays 与 path 占位符决定。
	// 它只解决三件事 —— 文档字段表要显示、调试台要出控件、缺必填要在平台侧拦下
	// （而不是等上游 400，再被折成一句「服务暂时不可用」）。
	RequestFields []RequestField `json:"request_fields,omitempty"`
	// Body 是请求体重建规则（同步端点用）。
	Body *BodySpec `json:"body,omitempty"`
	// Passthrough 表示「原样转发请求体」：仅 chat/completions 允许。
	//
	// 为什么只有 chat 允许：对话请求体里混着 tools/stream/stop 等十几项，
	// 逐字段映射既写不完也容易漏；而 OpenAI 兼容对话的差异通常只在域名与鉴权。
	// 非兼容的对话协议属于 L3，必须写内置适配器。
	Passthrough bool `json:"passthrough,omitempty"`
	// Extract 是响应取值规则。
	Extract Extract `json:"extract,omitempty"`
	// Errors 是成功判据（缺省 = HTTP 2xx）。
	Errors *ErrSpec `json:"errors,omitempty"`
	// Async 只出现在 submit 端点上：声明轮询端点与节奏。
	Async *AsyncSpec `json:"async,omitempty"`
	// StatusMap 只出现在 poll 端点上：上游状态值 → 平台四态。
	StatusMap map[string][]string `json:"status_map,omitempty"`
	// ContentType 覆盖请求体类型（缺省 application/json）。
	ContentType string `json:"content_type,omitempty"`
	// OmitModel 表示**不写**上游模型名字段。
	//
	// 缺省行为是「一律覆盖 model」（见 setUpstreamModel）：上游只认自己的型号名，
	// 透传平台模型 ID 会 404。但一部分厂商（如自建 TTS 服务）的请求体里根本没有
	// model 字段，多塞一个未知键会被严格校验的上游 400 —— 那类端点必须能声明"别写"。
	OmitModel bool `json:"omit_model,omitempty"`
	// ResponseType 是桥接下载体缺少 Content-Type 时使用的响应类型
	// （如 audio/wav）。有上游头时以上游为准，这里只是兜底。
	ResponseType string `json:"response_content_type,omitempty"`
	// Binary 由端点事实派生（不来自 JSON）：该端点的响应体是二进制（音频/图片）。
	//
	// 为什么需要它：同步二进制端点必须按产物上限读（32 MiB）、并把上游 Content-Type
	// 原样回给调用方。按 JSON 的 8 MiB 上限与 application/json 处理的话，
	// 长音频会被判"上游体过大"，短音频则被标成 JSON —— 播放器一个都打不开。
	Binary bool `json:"-"`
	// AcceptsAsync 由端点事实派生（不来自 JSON）：该端点默认同步、可加 async:true 转任务。
	//
	// 为什么需要它：这类端点的**两条形态共用一份声明**。声明 mode=task 表示
	// "async:true 交给平台任务队列"，但同一个路径在不传 async 时仍必须给出同步结果，
	// 所以同步面要桥接（见 forward）。判据只在 apidoc 的端点表里，规格不能自己声明。
	AcceptsAsync bool `json:"-"`
}

// Auth 描述渠道密钥放在哪里。
type Auth struct {
	// In: header | query | body；缺省 header。
	In     string `json:"in,omitempty"`
	Name   string `json:"name,omitempty"`
	Prefix string `json:"prefix,omitempty"`
}

// RequestField 是一个「本接入扩展字段」的声明。
//
// 为什么需要它：平台契约（apidoc.Field）是按端点固定的，而每一种非标上游都会
// 多要几个参数（参考音频地址、情绪权重、工作流参数）。没有它时，规格只能把
// 这些值猜着映射到已有字段上（真实事故：把「音色名」当「参考音频 URL」发出去），
// 而文档完全不会提到这些参数，用户只能靠试错。
//
// 它只被三处消费：文档字段投影、调试台表单、平台侧必填/类型校验。
type RequestField struct {
	// Name 是调用方传的字段名（小写字母开头的标识符）。
	Name string `json:"name"`
	// Type: string | number | integer | boolean | url。
	Type string `json:"type"`
	// Required 表示缺了就无法调用（与 Default 互斥）。
	Required bool `json:"required,omitempty"`
	// Default 是缺省值（类型必须与 Type 一致）。
	Default any `json:"default,omitempty"`
	// Enum 是枚举取值（仅 string）。
	Enum []string `json:"enum,omitempty"`
	// Desc 是给用户看的说明（进公网文档，不得写上上游地址或密钥前缀）。
	Desc string `json:"desc,omitempty"`
	// Example 是文档示例值。
	Example any `json:"example,omitempty"`
	// MaxLen 是字符串/URL 的最大长度（0 = 不限制）。
	MaxLen int `json:"max_len,omitempty"`
}

// 扩展字段的类型枚举（校验与字段字典共用同一份）。
var RequestFieldTypes = []string{"string", "number", "integer", "boolean", "url"}

// URLSelector 是「从响应里取产物链接」的规则。
//
// 两种 JSON 形态（自定义 Unmarshal 兼容，落库统一为对象形态）：
//
//	"result_urls": "$.data.results[*].url"
//	"result_urls": {"path":"$.data.results[*].url","where":{"type":"audio"}}
//
// where 只做「元素内字段精确相等」的过滤，不支持表达式：一旦有条件表达式，
// 这套 DSL 就变成「数据库里存代码」，评审与安全都失控。
type URLSelector struct {
	Path  string            `json:"path"`
	Where map[string]string `json:"where,omitempty"`
}

// IsZero 判断选择器是否为空（沿用 string 形态的空值语义）。
func (s *URLSelector) IsZero() bool { return s == nil || strings.TrimSpace(s.Path) == "" }

// UnmarshalJSON 同时接受字符串与对象。
func (s *URLSelector) UnmarshalJSON(raw []byte) error {
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		*s = URLSelector{Path: one}
		return nil
	}
	type alias URLSelector
	var obj alias
	if err := json.Unmarshal(raw, &obj); err == nil {
		*s = URLSelector(obj)
		return nil
	}
	return errors.New(`result_urls 必须是 "$.a[*].url" 或 {"path":"...","where":{...}}`)
}

// BodySpec 是请求体重建规则。
type BodySpec struct {
	Const  map[string]any        `json:"const,omitempty"`
	Copy   map[string]CopySource `json:"copy,omitempty"`
	Arrays map[string]ArraySpec  `json:"arrays,omitempty"`
	Drop   []string              `json:"drop,omitempty"`
}

// MaxCopyCandidates 是一个目标字段最多几个候选来源。
const MaxCopyCandidates = 4

// CopySource 是一个目标字段的候选来源列表（按顺序取第一个**存在**的）。
//
// 为什么需要候选链：同一语义在不同客户端里有不同字段名 ——
// 音色参考既可能是 `reference_audio`（自定义字段）也可能是 `voice`（OpenAI 标准），
// 而规格只能声明一份映射。只允许单来源时，另一种客户端会 400「缺少字段」，
// 而运营看到的却是"配置明明写了"。
//
// JSON 形状两种都接受：`"copy":{"a":"$req.x"}` 与 `"copy":{"a":["$req.x","$req.y"]}`。
type CopySource []string

// UnmarshalJSON 同时接受字符串与字符串数组。
func (c *CopySource) UnmarshalJSON(raw []byte) error {
	var one string
	if err := json.Unmarshal(raw, &one); err == nil {
		*c = CopySource{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err == nil {
		*c = CopySource(many)
		return nil
	}
	return errors.New(`copy 的来源必须是 "$req.<字段>" 或它的数组`)
}

// ArraySpec 把请求里的一个数组映射成上游的数组结构。
type ArraySpec struct {
	// From 只能是 `$req.<字段>`。
	From string `json:"from"`
	// Max 是该数组最多取几项（上游对张数通常有硬上限）。
	Max int `json:"max,omitempty"`
	// Item 是每个元素的目标形状，值只能用 `$value`。
	Item map[string]string `json:"item"`
}

// Extract 是响应取值规则（`$.a.b` / `$.a[0].b` / `$.a[*].b`）。
type Extract struct {
	// TaskID 用于 submit 端点：从响应里取上游任务号。
	TaskID string `json:"task_id,omitempty"`
	// Status / Progress / Error 用于 poll 端点。
	Status   string `json:"status,omitempty"`
	Progress string `json:"progress,omitempty"`
	Error    string `json:"error,omitempty"`
	// Results 是多产物链接（`$.data[*].url`），顺序即产物顺序。
	// 带 where 时按元素内字段过滤（例如只取 type=audio 的那一条）。
	Results *URLSelector `json:"result_urls,omitempty"`
	// Result 是同步端点的单产物链接（`$.data[0].url`）。
	Result string `json:"result,omitempty"`
	// Text 是同步端点的文本结果（歌词等）。
	Text string `json:"text,omitempty"`
	// Duration 是**产物时长**（秒）的取值路径，供按秒计费。
	// 上游多数返回小数（1.234），平台按四舍五入取整秒。
	//
	// 铁律：这里必须是「产物时长」，**不是任务耗时**。有的上游（如 AutoDL ComfyUI）
	// 在查询响应里给的是 duration=任务执行秒数，接进来会把 4 秒音频按 196 秒计费。
	// 分不清时宁可不配——桥接回的是完整音频，平台会自己探测时长。
	Duration string `json:"duration,omitempty"`
	// DurationUnit 是 duration 的单位：secs（缺省）| ms。
	//
	// 只有声明了 duration 才有意义（否则是永远不生效的开关，校验会拒绝）。
	DurationUnit string `json:"duration_unit,omitempty"`
}

// ErrSpec 是成功判据与错误信息提取。
type ErrSpec struct {
	// Success: http_2xx | body_code。
	Success     string   `json:"success,omitempty"`
	CodePath    string   `json:"code_path,omitempty"`
	OKCodes     []string `json:"ok_codes,omitempty"`
	MessagePath string   `json:"message_path,omitempty"`
}

// AsyncSpec 声明提交端点提交后如何取得结果。
//
// 两种形态（Mode）：
//   - task（默认）：只声明「轮询哪个端点」，节奏由平台统一调度
//     （worker/task_polling.go 的批次与 TTL）。给单渠道配独立节奏会绕开那套限流与公平性，
//     结果是一条渠道就能把轮询名额占满、其它渠道的任务集体饥饿。
//   - bridge：本适配器在**当前请求内**提交并轮询到终态，把产物作为同步响应返回。
//     只有这种形态需要 timeout_secs / interval_ms —— 它是这次 HTTP 请求的等待预算，
//     不参与平台的任务调度，因此不会与 worker 抢名额。
type AsyncSpec struct {
	// Mode: task | bridge；空串等价于 task（老规格不受影响）。
	Mode string `json:"mode,omitempty"`
	// Poll 指向同一规格里的 poll 端点键（`<endpoint>@poll`）。
	Poll string `json:"poll"`
	// TimeoutSecs 是 bridge 的等待上限（秒）；0 = 用默认值。
	TimeoutSecs int `json:"timeout_secs,omitempty"`
	// IntervalMs 是 bridge 的轮询间隔（毫秒）；0 = 用默认值。
	IntervalMs int `json:"interval_ms,omitempty"`
}

// IsBridge 表示这是同步桥接形态。
func (a *AsyncSpec) IsBridge() bool { return a != nil && a.Mode == AsyncModeBridge }

// IsTask 表示这是平台调度的任务形态（空 Mode 也是）。
func (a *AsyncSpec) IsTask() bool { return a != nil && a.Mode != AsyncModeBridge }
