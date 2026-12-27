// Package relay 是网关转发与选路的核心（S5 最小闭环）。
package relay

import (
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"lingdong-api/internal/db"
	"lingdong-api/internal/service/billing"
)

// 请求体上限与分页/重试的通用常量。
//
// 体上限常量的**唯一真相源在 middleware/bodylimit.go**（MaxRelayBodyBytes /
// MaxMultipartBodyBytes，本包引用）——门与内层分离改值时只改一处。
// 估算相关常量（token 系数、图片/音频折算、输出上限缺省与封顶）全部在
// estimate_consts.go —— 那里是唯一处，不要在这里再加。
const (
	defaultRetryTimes  = 3
	statusClientClosed = 499 // 客户端断开（门户调用记录语义）
	// imageStreamHeartbeat 是图片流式的心跳间隔。
	//
	// 15 秒：远小于任何一层代理/SDK 的默认空闲超时（常见 60–120s），
	// 又足够稀疏，不会把流量放大成「心跳占满带宽」。
	imageStreamHeartbeat = 15 * time.Second
)

// UsageInfo 的解析与计费口径在同一包内保持唯一真相源。

var (
	billOnce sync.Once
	billSvc  *billing.Service
)

// billingService 返回进程级计费服务（余额唯一写入口）。
func billingService() *billing.Service {
	billOnce.Do(func() { billSvc = billing.New(db.DB) })
	return billSvc
}

// readRequest 读取请求体并判定是否超限（多读 1 字节即可判定，不把整段超限体留在内存里）。
func readRequest(r io.Reader, limit int64) (body []byte, tooLarge bool, err error) {
	body, err = io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(body)) > limit {
		return nil, true, nil
	}
	return body, false, nil
}

// relayHead 是转发前的请求体关键字段（其余字段原样透传）。
// flexString 是「字符串或数字一律当字符串」的宽松类型。
//
// 为什么必须宽松：参数不再被拦截，但 `{"size":2048}` / `{"seconds":5}` 这类
// 写法会在 json.Unmarshal 阶段就让**整条请求**失败（报「参数不合法」），
// 等于在校验层之外又加了一道隐式拦截。数字转十进制文本、布尔/对象/null 视为空。
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	trimmed := strings.TrimSpace(string(b))
	switch {
	case trimmed == "" || trimmed == "null":
		*f = ""
	case trimmed[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return nil // 非法字符串按空处理，绝不因此打挂整条请求
		}
		*f = flexString(s)
	case trimmed == "true" || trimmed == "false":
		*f = ""
	default:
		*f = flexString(trimmed) // 数字原样（含负号/小数点）
	}
	return nil
}

func (f flexString) String() string { return string(f) }

// flexInt 是「整数 / 浮点 / 数字字符串一律当整数」的宽松类型，认不出按 0（= 未设置）。
//
// 与 flexString 同一个理由：`{"n":"2"}`、`{"max_tokens":"1000"}` 这类写法在
// json.Unmarshal 阶段会让**整条请求**失败，用户看到的是「参数不合法」，
// 而他永远不会想到问题出在一个可选字段的类型上。0 的语义是「没给」，
// 下游的默认值逻辑（冻结估算、张数上限）都按这个语义处理。
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	trimmed := strings.TrimSpace(string(b))
	*f = 0
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(b, &s) != nil {
			return nil // 非法字符串按未设置处理，绝不因此打挂整条请求
		}
		trimmed = strings.TrimSpace(s)
		if trimmed == "" {
			return nil
		}
	}
	// 只接受非负值：负的 max_tokens / n 没有合法语义，按未设置处理。
	// 上界用 float 比较，避免超大数转换溢出成负数。
	if v, err := strconv.ParseFloat(trimmed, 64); err == nil && v >= 0 && v < 9.2e18 {
		*f = flexInt(int64(v))
	}
	return nil
}

func (f flexInt) Int64() int64 { return int64(f) }

// flexBool 是「布尔 / "true" / 1」的宽松类型，认不出按 false。
type flexBool bool

func (f *flexBool) UnmarshalJSON(b []byte) error {
	trimmed := strings.TrimSpace(string(b))
	switch {
	case trimmed == "true" || trimmed == "1":
		*f = true
	case trimmed == "false" || trimmed == "0" || trimmed == "" || trimmed == "null":
		*f = false
	case trimmed[0] == '"':
		var s string
		if json.Unmarshal(b, &s) != nil {
			*f = false
			return nil
		}
		v := strings.TrimSpace(s)
		*f = flexBool(strings.EqualFold(v, "true") || v == "1")
	default:
		*f = false
	}
	return nil
}

func (f flexBool) Bool() bool { return bool(f) }

type relayHead struct {
	Model  string   `json:"model"`
	Stream flexBool `json:"stream"`
	// max_tokens 系三个字段只影响冻结估算，但类型必须宽松：
	// 它们是**可选**的，一个写错不该让整条请求变成 400。
	MaxTokens       flexInt `json:"max_tokens"`
	MaxOutputTokens flexInt `json:"max_output_tokens"` // Responses 端点输出上限（S9）
	// MaxCompletionTokens 是 OpenAI 新式输出上限字段（chat/completions 已推荐用它替代 max_tokens）。
	// 不识别它会让长输出请求按默认 1024 冻结 → 结算远超冻结额 → 余额穿透。
	MaxCompletionTokens flexInt         `json:"max_completion_tokens"`
	Messages            json.RawMessage `json:"messages"`
	Input               json.RawMessage `json:"input"`
	Prompt              json.RawMessage `json:"prompt"`
	// System 与 Tools 只影响**冻结估算**（不进任何计费公式）。
	//
	// 为什么必须读它们：工具 schema（JSON Schema 往往上万字符）与 system 提示
	// 都是真实的输入 token，此前完全没进估算 → 带工具/长 system 的请求冻结额
	// 低一个数量级，结算被 3 倍截顶后确定性少收。
	// Claude 入站更极端：它把 system 放在顶层、tools 是顶层数组，转换后是首条
	// system 消息 + messages 里的 tool 定义，两处都必须计入。
	System     json.RawMessage `json:"system"`
	Tools      json.RawMessage `json:"tools"`
	Size       flexString      `json:"size"`       // 图片尺寸（档位/WxH/auto/私有写法）
	Resolution flexString      `json:"resolution"` // 档位别名（图片侧仅用于折叠，视频侧是正式字段）
	// Ratio 是图片端点上的历史画幅别名，只作为 `aspect_ratio` 的兜底候选参与解析。
	//
	// 必须解析出来：不解析它，`billing.ParseImageSize` 就看不见这个键，
	// 而适配器又会在出站时删掉它 —— 用户写了 16:9、拿到一张方图，账单上一切正常。
	// 视频端点的 ratio 是正式入参，所以兜底只对图片分支生效（见 isImageKind 判定）。
	Ratio string `json:"ratio"`
	// ImageSize 是上游真正下发的档位字段（多米 nano 系只认它）。
	//
	// 必须单独解析：`billing.ParseImageSize` 按 **size → image_size → resolution**
	// 取第一个「具体意图」，少解析一个字段就会出现「按 size 计价、按 image_size 出图」的错档。
	ImageSize flexString `json:"image_size"`
	// AspectRatio 是画幅比例（"16:9"）。用 RawMessage 而不是 string：
	// 类型写错（`"aspect_ratio": 16` 或对象）会让整条 json.Unmarshal 失败，
	// 症状是「请求里有 model 和 prompt，却报参数不合法」——整条请求被一个可选字段打死。
	AspectRatio json.RawMessage `json:"aspect_ratio"`
	// FileBytes 是 multipart 请求里**上传文件的总字节数**（无文件为 0）。
	//
	// 只服务于音频按秒计费的冻结估算：ASR 的时长在冻结期根本不存在，
	// 拿不到正数冻结额就只能冻结 0，而冻结 0 会在结算时被「零冻结上限」截顶，
	// 系统性少收（长音频尤其明显）。
	FileBytes int64 `json:"-"`
	// AudioSeconds 是 ASR 上传文件按音频头探测出的真实时长（秒，0=探测不出）。
	// 冻结期优先用它而不是按字节数折算上限，避免高码率短音频被误判超 max_seconds。
	AudioSeconds int64           `json:"-"`
	Quality      flexString      `json:"quality"`
	N            flexInt         `json:"n"`
	Seconds      flexString      `json:"seconds"`   // 视频秒数（S7）
	Query        json.RawMessage `json:"query"`     // rerank 查询
	Documents    json.RawMessage `json:"documents"` // rerank 文档集
	// Image 是参考图原文（单个字符串或字符串数组），只用于数参考图张数。
	//
	// 用 RawMessage 而不是 []string：上游允许 "url" 与 ["url1","url2"] 两种形态，
	// 直接 Unmarshal 到 []string 对字符串形态会失败并静默返回 0 —— 于是
	// 「单图生组图」会被当成「文生组图」，冻结多算 1 张。
	Image json.RawMessage `json:"image"`
	// SeqImageGen 是组图开关（Ark 的 sequential_image_generation：auto / disabled）。
	SeqImageGen string `json:"sequential_image_generation"`
	// LayerDecomp 是图层拆分开关（Ark 的 layer_decomposition）。
	//
	// 用 RawMessage 而不是 bool：两种写法都出现过（`true` 与 `"true"`），
	// 声明成 bool 时字符串写法会让**整条** json.Unmarshal 失败 —— 头部解析一失败，
	// 后面所有判定都拿到零值，症状是"这个请求的参数全丢了"，极难定位。
	LayerDecomp json.RawMessage `json:"layer_decomposition"`
	// SeqOptions 必须是**嵌套**结构。
	//
	// 直接写扁平字段名（`json:"sequential_image_generation_options.max_images"`）
	// encoding/json 不会识别：编译通过、运行期恒 0，是典型的「看起来对、跑起来错」。
	SeqOptions struct {
		MaxImages int64 `json:"max_images"`
	} `json:"sequential_image_generation_options"`
	// LayerOptions 是图层拆分的 max_images（官方 5.5 新增）。
	//
	// 必须是嵌套结构：写扁平 tag 不会命中 encoding/json，运行期恒 0。
	LayerOptions struct {
		MaxImages int64 `json:"max_images"`
	} `json:"layer_decomposition_options"`
}
