package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"lingdong-api/internal/relay"
)

// Grsai 适配器：Grsai（grsaiapi.com）聚合上游，一个密钥可调视频与图像多类模型。
//
// 设计要点（改动前先读）：
//  1. **一个提交端点 + 一个查询端点**。内置默认档案共用 `POST /v1/api/generate`，
//     靠 `model` 与字段形状区分图像 / 视频，因此子协议（SubKind）只用于留痕与
//     日志归因，查询路径恒为 `GET /v1/api/result?id=<task_id>`（id 是**查询参数**，
//     不是路径段 —— 写成 `/{id}` 不会报错，只会让每次轮询 404、任务跑到超时退费）。
//  2. **出站体一律白名单重建**。平台在入口做过归一（duration→seconds、
//     image→input_reference、size 解析成 ImageSize），原样透传会把平台内部字段
//     塞给上游；没映射到的顶层键由 `relay.ForwardUnmapped` 原样补上
//     （厂家原生键如 `seed` / `promptSkill` / `outputFormat` 靠它透传）。
//  3. **对外接口与同一模型在其他渠道一致**。图像尺寸的「档位 → 像素」换算复用
//     `apidoc.GPTImageTierPixels`（唯一真相源），视频清晰度的「平台档 → 上游字面量」
//     走 `resolution_map`（与 metaso/autodl 同款机制），本适配器不另立表。
//  4. **参数错用 relay.CallerParamError**：任务服务据此短路候选循环、直接给调用方 400。
//     用错会把「用户的锅」变成「上游提交失败 502」，还会污染渠道健康度。
type Grsai struct{}

// 子协议标识（profile.Protocol / SubKind 共用一个值）。
const (
	// grsaiProtoImage 是六个 gpt-image 型号共用的一套形状（差别只在价目档位
	// 与「收不收比例写法」，由同一张像素表覆盖）。
	grsaiProtoImage = "image"
	// grsaiProtoImageNano 是 Nano Banana 系列（Gemini 图像）的协议：与 gpt-image 的
	// 差别是出站字段为 `imageSize` + `aspectRatio`（比例词），不是像素换算。
	grsaiProtoImageNano = "image.nano-banana"
	// 视频三协议唯一的差别是 `videos[]` 的元素形状与画幅表达方式：
	//   wan    元素只有 {url}，画幅是 6 个比例；
	//   agnes  元素带 startSeconds + requireAudio（字符串），画幅同上；
	//   minimax 没有 videos 字段，画幅只有 portrait / landscape，首尾帧必须成对。
	grsaiProtoVideoWan     = "video.wan"
	grsaiProtoVideoAgnes   = "video.agnes"
	grsaiProtoVideoMinimax = "video.minimax"
)

// 上游路径。
const (
	// grsaiSubmitPath 是所有 Grsai 模型唯一的提交端点。
	grsaiSubmitPath = "/v1/api/generate"
	// grsaiResultPath 是查询端点；任务号以 `?id=` 传入（不拼路径）。
	grsaiResultPath = "/v1/api/result"
)

// 配额与长度上限。
const (
	grsaiMaxOptionsBytes = 4096
	grsaiMaxPromptRunes  = 20000
	grsaiMaxTaskIDLen    = 128
	grsaiMaxPathLen      = 200
	// grsaiMaxRefImages / grsaiMaxRefAudios / grsaiMaxRefVideos 是**平台侧**的素材上限
	// （取所有模型里最宽的那个：happywan 50 图 / 10 音 / 10 视频）。
	//
	// 为什么不做成「按模型判张数」：上游对超量的回答是一句明确的 400，
	// 而平台替上游判能力会在上游扩容时先把自己的用户挡在门外。
	// 这里只挡「必然失败且会白占一次渠道健康」的明显超量。
	grsaiMaxRefImages = 50
	grsaiMaxRefAudios = 10
	grsaiMaxRefVideos = 10
)

// grsaiDefaultBase 是渠道默认 Base URL（全球节点；国内节点由运营改 base_url 即可，路径相同）。
const grsaiDefaultBase = "https://grsaiapi.com"

// grsaiDefaultAuthPrefix 是默认鉴权前缀（官方示例头是 `Authorization: Bearer sk-…`）。
const grsaiDefaultAuthPrefix = "Bearer "

// grsaiTaskIDPattern 限定上游任务号字符集：既挡注入，也让 URL 拼接无需担心路径穿越。
// 官方任务号形如 `14-5f3cf761-a4bb-486a-8016-77f490998f80`。
var grsaiTaskIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

var errGrsaiNoEndpoint = errors.New("适配器 grsai：不支持该端点（仅提供异步任务与图像同步桥接）")

// 编译期断言：改任何一个接口方法签名都会在这里报错，而不是等到线上类型断言失败。
var (
	_ relay.Adapter               = Grsai{}
	_ relay.TaskAdapter           = Grsai{} // 旧签名，PollTaskOf 的回落路径用
	_ relay.DetailedTaskPoller    = Grsai{} // 新接口，按 SubKind 选解析器
	_ relay.OptionsSupporter      = Grsai{} // adapter_options 由本适配器校验
	_ relay.EndpointSupporter     = Grsai{}
	_ relay.AsyncEndpointSupplier = Grsai{}
	_ relay.DeclarativeSupporter  = Grsai{}
	_ relay.ModelPreflighter      = Grsai{}
	_ relay.MultipartURLSupporter = Grsai{}
	_ relay.UnreplayableSupplier  = Grsai{}
)

func init() {
	// 注册失败只可能是命名冲突（编码错误），与其它适配器保持一致。
	_ = relay.RegisterAdapter(Grsai{})
}

// Name 返回适配器标识（对齐 channels.adapter_id）。
func (Grsai) Name() string { return grsaiAdapterID }

// grsaiAdapterID 是本适配器的渠道类型标识（与 Grsai.Name() 同值）。
const grsaiAdapterID = "grsai"

// Caps 返回能力子集：视频 + 图像 + 图生图。
//
// **不放 tts / music**：Grsai 没有任何音频模型，放进来会让同步 /v1/audio/speech
// 选到该渠道（adapterSupports 只看 caps），然后在 Forward 里抛协议错、把健康渠道熔断。
func (Grsai) Caps() []string { return []string{"video", "image", "edit_image"} }

// SupportsDeclarativeConfig 显式声明不支持声明式配置：路径与鉴权由本适配器固定，
// auth_header 之类的渠道级改写会让同渠道的模型互相污染。
func (Grsai) SupportsDeclarativeConfig() bool { return false }

// SupportsEndpoint 声明本适配器承接哪些**同步**端点。
//
// 只有图像两个端点：上游图像接口本身是异步的，这里承接的是同步桥接
// （提交 → 等终态 → 折成 OpenAI 形状，见 grsaiapi_image.go）。
// 其余端点必须保持 false，否则同步网关会把 chat 请求派过来。
func (Grsai) SupportsEndpoint(kind relay.EndpointKind) bool {
	switch kind {
	case relay.KindImagesGenerations, relay.KindImagesEdits:
		return true
	}
	return false
}

// AsyncEndpoints 声明本适配器承接的异步端点：视频生成与图像生成。
func (Grsai) AsyncEndpoints() []string {
	return []string{"video/generations", "images/generations"}
}

// UnreplayableSubKinds 声明不可重放的子协议。
//
// 本适配器的请求体全部由平台归一后的字段重建，原文重放安全 —— 唯一例外是
// 图像协议里的 `images[]`：它在平台侧被折进 `input_reference`，重放时不会重新
// 校验公网直链。但那属于上游/平台的差异，不影响「能不能重发」，因此不声明。
func (Grsai) UnreplayableSubKinds() []string { return nil }

// NeedsPublicURL 声明 edits 端点必须先做「文件 → 公网直链」转换。
//
// generations 是纯 JSON（image 直接给链接），不需要转换。
func (Grsai) NeedsPublicURL(kind relay.EndpointKind) bool {
	return kind == relay.KindImagesEdits
}

// ---------------------------------------------------------------- 模型档案

// grsaiProfile 是一个对外模型 ID 的上游档案。
//
// 只放**跨模型会变**的两件事：子协议（决定出站形状）与上游真名（绑定表未填时兜底）。
// 不放能力上限：上游扩容时不该由代码先把用户挡在门外（与 duomi 同一条教训）。
type grsaiProfile struct {
	// Protocol 是子协议：image / video.wan / video.agnes / video.minimax。
	Protocol string
	// Upstream 是上游模型名（绑定表 upstream_model 优先，这里作兜底与文档锚点）。
	Upstream string
	// Family 是族前缀推断命中的族名（精确表命中时为空，只用于日志与错误文案）。
	Family string
}

// grsaiModels 是对外模型 ID → 上游档案（内置默认档案，开箱可用）。
//
// 这张表只是**默认推断**，不是允许列表：厂商再出 `wan-3.1` / `happywan-2` /
// `nano-banana-4` / `gpt-image-2.7-sunburst` 时不需要改这里（族前缀推断）；
// 命名无法推断时，在渠道 adapter_options.model_overrides 里为该模型显式指定协议即可。
// 上游真名由绑定的 upstream_model 提供，这里只作兜底与文档锚点。
var grsaiModels = map[string]grsaiProfile{
	// 视频
	"wan-3.0":         {Protocol: grsaiProtoVideoWan, Upstream: "wan-3.0"},
	"happywan":        {Protocol: grsaiProtoVideoWan, Upstream: "happywan"},
	"agnes-video-2.5": {Protocol: grsaiProtoVideoAgnes, Upstream: "agnes-video-2.5"},
	"minimax-h3":      {Protocol: grsaiProtoVideoMinimax, Upstream: "minimax-h3"},
	// 图像（gpt-image：档位+画幅换算像素；nano-banana：imageSize + 比例）
	"gpt-image-2.5":          {Protocol: grsaiProtoImage, Upstream: "gpt-image-2.5"},
	"gpt-image-2.5-flare":    {Protocol: grsaiProtoImage, Upstream: "gpt-image-2.5-flare"},
	"gpt-image-2.5-sunburst": {Protocol: grsaiProtoImage, Upstream: "gpt-image-2.5-sunburst"},
	"gpt-image-2.6":          {Protocol: grsaiProtoImage, Upstream: "gpt-image-2.6"},
	"gpt-image-2.6-flare":    {Protocol: grsaiProtoImage, Upstream: "gpt-image-2.6-flare"},
	"gpt-image-2.6-sunburst": {Protocol: grsaiProtoImage, Upstream: "gpt-image-2.6-sunburst"},
	"nano-banana-3":          {Protocol: grsaiProtoImageNano, Upstream: "nano-banana-3"},
}

// grsaiProtocols / grsaiProtocolList 由 options_schema.go 的有序表派生，避免两处各写一份。
var grsaiProtocols = stringSet(grsaiProtocolOrder)

// grsaiProtocolList 是给运维看的协议枚举（同一份来源，不会与校验集合漂移）。
var grsaiProtocolList = strings.Join(grsaiProtocolOrder, " / ")

// grsaiPathKeys / grsaiPathKeyList 同上（路径键枚举）。
var grsaiPathKeys = stringSet(grsaiPathOrder)

// grsaiPathKeyList 是给运维看的路径键枚举。
var grsaiPathKeyList = strings.Join(grsaiPathOrder, " / ")

// grsaiFamilyOrder 是**族前缀推断**的声明顺序（顺序即匹配优先级）。
//
// 只作用于平台模型 ID：精确表优先，推断只补「表里没有、但命名明显同族」的缺口。
// `minimax` 放在 `wan` 之后不影响正确性（互不为前缀），顺序只为可读。
var grsaiFamilyOrder = []struct {
	Prefix   string
	Protocol string
	Name     string
}{
	{Prefix: "gpt-image", Protocol: grsaiProtoImage, Name: "gpt-image"},
	{Prefix: "nano-banana", Protocol: grsaiProtoImageNano, Name: "nano-banana"},
	{Prefix: "happywan", Protocol: grsaiProtoVideoWan, Name: "happywan"},
	{Prefix: "wan", Protocol: grsaiProtoVideoWan, Name: "wan"},
	{Prefix: "agnes", Protocol: grsaiProtoVideoAgnes, Name: "agnes"},
	{Prefix: "minimax", Protocol: grsaiProtoVideoMinimax, Name: "minimax"},
}

// grsaiFamilyList 是给运维看的族前缀清单（报错文案用）。
var grsaiFamilyList = func() string {
	parts := make([]string, 0, len(grsaiFamilyOrder))
	for _, f := range grsaiFamilyOrder {
		parts = append(parts, f.Prefix+"* → "+f.Protocol)
	}
	return strings.Join(parts, "，")
}()

// grsaiMatchFamily 按模型 ID 前缀推断协议（边界必须是 `-` / `.` / `_` 或结束）。
//
// 边界判定不做「任意子串匹配」：`swan-2` 里含 "wan"，按子串会把它当通义万相。
func grsaiMatchFamily(id string) (grsaiProfile, bool) {
	lower := strings.ToLower(strings.TrimSpace(id))
	if lower == "" {
		return grsaiProfile{}, false
	}
	for _, f := range grsaiFamilyOrder {
		if !strings.HasPrefix(lower, f.Prefix) {
			continue
		}
		rest := lower[len(f.Prefix):]
		if rest != "" && !strings.HasPrefix(rest, "-") && !strings.HasPrefix(rest, ".") &&
			!strings.HasPrefix(rest, "_") {
			continue
		}
		return grsaiProfile{Protocol: f.Protocol, Family: f.Name}, true
	}
	return grsaiProfile{}, false
}

// ---------------------------------------------------------------- 渠道私有配置

// grsaiOverride 是单个模型的协议覆盖（键 = 对外模型 ID）。
type grsaiOverride struct {
	Protocol string `json:"protocol"`
	// Upstream 是**已废弃键**，只为解码兼容保留：渠道级上游名曾经在这里配，
	// 但运行期永远不会生效 —— 平台在 relay/router.go 的 selectCandidates 里
	// 已经把空的 binding.upstream 回落成模型 ID，适配器收到的 UpstreamModel
	// 恒非空，这层覆盖没有机会被读到。
	//
	// 上游名的唯一来源是「模型 → 绑定」的 upstream_model（空 = 同名）。
	// 已从 grsaiOverrideKeyOrder 移除，前端不会再提示这个键；留字段是为了
	// 让历史配置（DisallowUnknownFields 严格解码）不至于整条渠道报配置错误。
	Upstream string `json:"upstream_model,omitempty"`
}

// grsaiOptions 是 channels.adapter_options 归一后的结果。
//
// 所有字段都有**自足的内置默认值**：管理台对未知配置形状的适配器不渲染表单、
// 也不下发配置（ChannelForm 的「需走 API」分支），因此「配置为空」必须是可跑状态。
type grsaiOptions struct {
	authPrefix string
	paths      map[string]string
	overrides  map[string]grsaiOverride
	// resolution 是「子协议 → 平台档位 → 上游字面量」（"" = 该档未开通）。
	//
	// 为什么按子协议分组而不是一张平表：同一个渠道可以同时挂 wan 与 minimax，
	// 而 `720p` 在 wan 上就是 `720p`、在 minimax 上必须是 `768p`。
	// 平表只能二选一，另一家的请求会带上它不认的档位（上游 400，账单却按 720p 收）。
	resolution map[string]map[string]string
}

// grsaiCfgErr 构造面型配置错误（Field 供管理台定位）。
func grsaiCfgErr(field, msg string) error {
	return &relay.ConfigError{Scope: "渠道适配器配置错误", Field: field, Msg: msg}
}

// grsaiDefaultResolution 是逐子协议的默认清晰度映射。
//
// 依据（官方文档原文）：
//   - wan-3.0：480p/720p/1080p；
//   - agnes-video-2.5：720p/1080p/2k；
//   - minimax-h3：480p/**768p**/1080p —— 平台档是 720p，上游只认 768p，
//     没有这层映射就是「同一档位在别的渠道能用、在这里 400」。
//
// 返回的是**深拷贝**（parseGrsaiOptions 与测试都要改它，共享 map 会互相污染）。
func grsaiDefaultResolution() map[string]map[string]string {
	return map[string]map[string]string{
		grsaiProtoVideoWan: {
			"480p": "480p", "720p": "720p", "1080p": "1080p",
		},
		grsaiProtoVideoAgnes: {
			"720p": "720p", "1080p": "1080p", "2k": "2k",
		},
		grsaiProtoVideoMinimax: {
			"480p": "480p", "720p": "768p", "1080p": "1080p",
		},
	}
}

// parseGrsaiOptions 是**唯一**的配置解析入口（保存期校验与运行期共用）。
// 空（nil/""/null/{}）= 全部使用内置默认。
func parseGrsaiOptions(raw []byte) (*grsaiOptions, error) {
	opts := &grsaiOptions{
		authPrefix: grsaiDefaultAuthPrefix,
		paths:      map[string]string{},
		overrides:  map[string]grsaiOverride{},
		resolution: grsaiDefaultResolution(),
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return opts, nil
	}
	if len(raw) > grsaiMaxOptionsBytes {
		return nil, grsaiCfgErr("adapter_options", fmt.Sprintf("配置过大（上限 %d 字节）", grsaiMaxOptionsBytes))
	}

	var doc struct {
		AuthPrefix     *string                      `json:"auth_prefix"`
		ModelOverrides map[string]grsaiOverride     `json:"model_overrides"`
		Paths          map[string]string            `json:"paths"`
		ResolutionMap  map[string]map[string]string `json:"resolution_map"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	// 未知字段必须报错：拼错一个键（如 path 少个 s）会让整段配置静默不生效，
	// 运营只能靠"结果不对"来发现。
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, grsaiCfgErr("adapter_options", "配置不是合法的 JSON 或含未知字段："+err.Error())
	}
	if dec.More() {
		return nil, grsaiCfgErr("adapter_options", "配置尾部有多余内容")
	}

	if doc.AuthPrefix != nil {
		p, perr := normalizeGrsaiAuthPrefix(*doc.AuthPrefix)
		if perr != nil {
			return nil, grsaiCfgErr("auth_prefix", perr.Error())
		}
		if len(p) > 32 {
			return nil, grsaiCfgErr("auth_prefix", "鉴权前缀过长（上限 32 字符）")
		}
		opts.authPrefix = p
	}

	for id, ov := range doc.ModelOverrides {
		key := strings.TrimSpace(id)
		if key == "" {
			return nil, grsaiCfgErr("model_overrides", "模型 ID 不能为空")
		}
		if ov.Protocol != "" && !grsaiProtocols[ov.Protocol] {
			return nil, grsaiCfgErr("model_overrides."+key+".protocol",
				fmt.Sprintf("协议 %q 不支持（可选：%s）", ov.Protocol, grsaiProtocolList))
		}
		opts.overrides[key] = grsaiOverride{
			Protocol: strings.TrimSpace(ov.Protocol),
			Upstream: strings.TrimSpace(ov.Upstream),
		}
	}

	for k, v := range doc.Paths {
		if !grsaiPathKeys[k] {
			return nil, grsaiCfgErr("paths."+k, "未知的路径键（可选："+grsaiPathKeyList+"）")
		}
		p := strings.TrimSpace(v)
		if !strings.HasPrefix(p, "/") {
			return nil, grsaiCfgErr("paths."+k, "路径必须以 / 开头")
		}
		// 查询串由适配器自己拼（`?id=`），配置里再带一个 `?` 会拼出两个问号，
		// 上游只会看到第一个参数之后的乱码 —— 表现为「任务一直查不到」。
		if strings.ContainsAny(p, "?#") {
			return nil, grsaiCfgErr("paths."+k, "路径不能包含查询串或锚点（查询串由适配器自己拼）")
		}
		if len(p) > grsaiMaxPathLen {
			return nil, grsaiCfgErr("paths."+k, fmt.Sprintf("路径过长（上限 %d 字符）", grsaiMaxPathLen))
		}
		opts.paths[k] = p
	}

	for proto, m := range doc.ResolutionMap {
		if !grsaiVideoProtocolSet[proto] {
			return nil, grsaiCfgErr("resolution_map."+proto,
				"只能配置视频子协议（可选："+grsaiVideoProtocolList+"）")
		}
		if opts.resolution[proto] == nil {
			opts.resolution[proto] = map[string]string{}
		}
		for tier, up := range m {
			key := strings.ToLower(strings.TrimSpace(tier))
			if !grsaiTierSet[key] {
				return nil, grsaiCfgErr("resolution_map."+proto+"."+tier,
					"未知的平台档位（可选："+grsaiTierOrderList+"）")
			}
			val := strings.TrimSpace(up)
			if !grsaiUpstreamSet[val] {
				return nil, grsaiCfgErr("resolution_map."+proto+"."+key,
					fmt.Sprintf("上游字面量 %q 不支持（可选：%s；空串表示该档未开通）", val, grsaiUpstreamList))
			}
			opts.resolution[proto][key] = val
		}
	}

	// 覆盖表不得把已知模型改成不兼容协议：运营把 wan-3.0 指向 image 这类错误，
	// 提交时才发现会把"配置错"表现成"上游拒绝"，排查成本极高。
	for id, ov := range opts.overrides {
		base, ok := grsaiModels[id]
		if !ok || ov.Protocol == "" {
			continue
		}
		if base.Protocol != ov.Protocol {
			return nil, grsaiCfgErr("model_overrides."+id+".protocol",
				fmt.Sprintf("模型 %s 属于 %s 协议，不能改成 %s（新增型号请换一个对外模型 ID）",
					id, base.Protocol, ov.Protocol))
		}
	}
	return opts, nil
}

// normalizeGrsaiAuthPrefix 归一鉴权前缀。
//
// 三条必须归一，否则表现为「鉴权失败」而运营完全看不出是自己填错了：
//  1. `-` 是「空前缀」的显式写法（表单里空字符串无法区分"未配置"）；
//  2. 重复的 `Bearer ` 只保留一个；
//  3. 自定义前缀**必须带尾随空格**，否则会拼成 `Tokenabc123`。
func normalizeGrsaiAuthPrefix(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if strings.ContainsAny(p, "\r\n") {
		return "", errors.New("鉴权前缀不能包含换行")
	}
	if p == "-" {
		return "", nil
	}
	bearer := false
	for {
		t := strings.TrimSpace(p)
		if len(t) >= 6 && strings.EqualFold(t[:6], "bearer") {
			rest := t[6:]
			if rest == "" || rest[0] == ' ' || rest[0] == '\t' {
				bearer = true
				p = strings.TrimSpace(rest)
				continue
			}
		}
		break
	}
	if p == "" {
		if bearer {
			return "Bearer ", nil
		}
		return "", nil
	}
	if bearer {
		return "Bearer " + p, nil
	}
	if !strings.HasSuffix(p, " ") {
		p += " "
	}
	return p, nil
}

// ValidateAdapterOptions 校验渠道私有配置（保存期）。
func (Grsai) ValidateAdapterOptions(raw []byte) error {
	_, err := parseGrsaiOptions(raw)
	return err
}

// ---------------------------------------------------------------- 档案解析

// grsaiResolveProfile 按「渠道覆盖 > 内置档案 > 族前缀推断」解析模型档案。
//
// 参数 modelID 是平台下发的对外模型 ID（不信任请求体），bodyModel 仅在 modelID 为空时兜底
// （重试路径的老任务可能没有 ModelID）。
func grsaiResolveProfile(opts *grsaiOptions, modelID, bodyModel string) (grsaiProfile, string, error) {
	id := strings.TrimSpace(modelID)
	if id == "" {
		id = strings.TrimSpace(bodyModel)
	}
	if id == "" {
		return grsaiProfile{}, "", &relay.CallerParamError{Msg: "请求缺少 model"}
	}

	// ① 骨架：内置精确表 → 族前缀推断 → 零值。
	p, hasBase := grsaiModels[id]
	if !hasBase {
		if fam, ok := grsaiMatchFamily(id); ok {
			p, hasBase = fam, true
		}
	}

	// ② 渠道覆盖是**字段级**的，永远是最后一步。
	ov, hasOv := opts.overrides[id]
	if !hasBase && !hasOv {
		return grsaiProfile{}, id, grsaiCfgErr("model_overrides", fmt.Sprintf(
			"模型 %s 无法确定协议（内置默认档案与族前缀均未命中）；"+
				"请在渠道 adapter_options.model_overrides 中为该模型指定 protocol"+
				"（内置档案只是默认，不是白名单；可用协议：%s）",
			id, grsaiProtocolList))
	}
	if hasOv {
		if ov.Protocol != "" {
			p.Protocol = ov.Protocol
			p.Family = "override"
		}
		// ov.Upstream 是废弃键：读进来只为解码兼容，**不再写入档案**。
		// 上游名由绑定决定（空 = 同名），写进来只会造出第二个真相源。
	}
	if p.Protocol == "" {
		return grsaiProfile{}, id, grsaiCfgErr("model_overrides", fmt.Sprintf("模型 %s 未配置协议", id))
	}
	if !grsaiProtocols[p.Protocol] {
		return grsaiProfile{}, id, grsaiCfgErr("model_overrides",
			fmt.Sprintf("模型 %s 的协议 %q 不支持", id, p.Protocol))
	}
	return p, id, nil
}

// ---------------------------------------------------------------- 提交

// SubmitTask 提交异步任务，返回上游任务号，并把子协议写回 req.SubKind。
func (Grsai) SubmitTask(ctx context.Context, cfg *relay.ChannelConfig, req *relay.TaskSubmitRequest) (string, error) {
	if cfg == nil {
		return "", grsaiCfgErr("channel", "渠道配置为空")
	}
	// 配置脏了必须在组装请求之前失败：按默认配置出网等于用错误的路径/鉴权跑生产。
	if cfg.OptionsErr != nil {
		return "", cfg.OptionsErr
	}
	apiKey := strings.TrimSpace(cfg.APIKey)
	if apiKey == "" {
		return "", grsaiCfgErr("keys", "渠道未配置密钥")
	}
	if strings.ContainsAny(apiKey, "\r\n") {
		return "", grsaiCfgErr("keys", "渠道密钥包含非法字符")
	}
	opts, err := parseGrsaiOptions(cfg.Options)
	if err != nil {
		return "", err
	}
	if req == nil {
		return "", &relay.CallerParamError{Msg: "请求体为空"}
	}
	var body grsaiBody
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return "", &relay.CallerParamError{Msg: "请求体不是合法的 JSON 对象"}
	}
	// 原始报文只挂一次：所有出站组装点都从 body.raw 取「未声明的顶层键」，
	// 不再层层传参（漏传不报错，只会静默丢字段）。
	body.raw = req.Body
	body.maskURL = strings.TrimSpace(req.MaskURL)
	// 蒙版出站字段只来自模型配置 maskField。
	body.maskField = req.MaskField

	// content[] 只属于火山方舟原生报文。这里拒收而不是透传：
	// Grsai 没有任何一条子协议认这个字段，转发过去会被当未知键丢掉 ——
	// 用户以为传了参考图、成片里却没有，而账单照收。
	if !isJSONAbsent(body.Content) {
		return "", &relay.CallerParamError{Msg: `"content" 只在使用火山方舟原生报文的模型上可用；` +
			`当前模型请改用 image / first_frame / last_frame / audio / video 传素材，并把画面描述写在 prompt 里`}
	}

	profile, modelID, err := grsaiResolveProfile(opts, req.ModelID, body.Model)
	if err != nil {
		return "", err
	}
	// 上游名由平台给：路由层已把空的绑定值回落成模型 ID（relay/router.go），
	// 所以这里拿到的**恒非空**。下面的档案兜底只服务"绕过路由直接调适配器"
	// （单测 / 探活），不要把它当成一条并行优先级。
	upstream := strings.TrimSpace(req.UpstreamModel)
	if upstream == "" {
		upstream = profile.Upstream
	}
	if upstream == "" {
		return "", grsaiCfgErr("upstream_model", fmt.Sprintf(
			"模型 %s 未配置上游模型名：请在「模型 → 绑定」里填写 upstream_model（留空 = 与模型 ID 同名）", modelID))
	}

	var payload map[string]any
	switch profile.Protocol {
	case grsaiProtoImage:
		payload, err = grsaiBuildImagePayload(&body, upstream, grsaiImageSizeOf(&body))
	case grsaiProtoImageNano:
		payload, err = grsaiBuildNanoImagePayload(&body, upstream, grsaiImageSizeOf(&body))
	default:
		payload, err = grsaiBuildVideoPayload(&body, opts, profile.Protocol, upstream, req)
	}
	if err != nil {
		return "", err
	}

	buf, err := grsaiSubmit(ctx, cfg, opts, payload)
	if err != nil {
		return "", err
	}
	taskID, err := grsaiTaskIDOf(buf)
	if err != nil {
		return "", err
	}
	req.SubKind = profile.Protocol
	return taskID, nil
}

// grsaiSubmit 发一次提交并返回响应体。
func grsaiSubmit(ctx context.Context, cfg *relay.ChannelConfig, opts *grsaiOptions, payload any) ([]byte, error) {
	path := opts.paths["submit"]
	if path == "" {
		path = grsaiSubmitPath
	}
	return grsaiDo(ctx, cfg, opts.authPrefix, http.MethodPost, path, payload)
}

// grsaiTaskIDOf 从提交响应里取任务号（严格解析：缺失即提交失败）。
//
// 上游的异步受理响应是 `{"id":"…","status":"running"}`。取不到 id 时**不能**当成功：
// 平台会落一条没有上游任务号的任务，轮询必然失败，最后按超时退费 ——
// 而上游其实已经建单并按分钟计费。
func grsaiTaskIDOf(buf []byte) (string, error) {
	var doc struct {
		ID     json.RawMessage `json:"id"`
		Status string          `json:"status"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(buf, &doc); err != nil {
		return "", fmt.Errorf("Grsai 提交响应不是合法 JSON：%s", snippet(buf))
	}
	id := strings.TrimSpace(grsaiRawString(doc.ID))
	if id == "" {
		if msg := errTextFromValue(doc.Error); msg != "" {
			return "", fmt.Errorf("Grsai 未返回任务号：%s", msg)
		}
		return "", fmt.Errorf("Grsai 未返回任务号（响应：%s）", snippet(buf))
	}
	if len(id) > grsaiMaxTaskIDLen || !grsaiTaskIDPattern.MatchString(id) {
		return "", fmt.Errorf("Grsai 返回的任务号格式不合法：%s", snippet([]byte(id)))
	}
	return id, nil
}

// ---------------------------------------------------------------- 轮询

// PollTask 实现旧签名（relay.PollTaskOf 在未实现 DetailedTaskPoller 时回落）。
func (g Grsai) PollTask(ctx context.Context, cfg *relay.ChannelConfig, upstreamTaskID string) (*relay.TaskStatus, error) {
	return g.PollTaskDetailed(ctx, cfg, &relay.TaskPollRequest{UpstreamTaskID: upstreamTaskID})
}

// PollTaskDetailed 查询任务状态。
//
// **不校验 OptionsErr**（与 metaso 一致）：配置在提交之后被改坏，不该让在途任务全部
// 轮询失败 —— 连续 N 次失败会判超时退费，等于把已经生成好的产物丢掉。
// 配置坏时用内置默认路径继续查。
func (Grsai) PollTaskDetailed(ctx context.Context, cfg *relay.ChannelConfig, req *relay.TaskPollRequest) (*relay.TaskStatus, error) {
	if cfg == nil {
		return nil, grsaiCfgErr("channel", "渠道配置为空")
	}
	if req == nil {
		return nil, errors.New("适配器 grsai：轮询请求为空")
	}
	id := strings.TrimSpace(req.UpstreamTaskID)
	if id == "" {
		return nil, errors.New("适配器 grsai：上游任务 ID 为空")
	}
	if len(id) > grsaiMaxTaskIDLen || !grsaiTaskIDPattern.MatchString(id) {
		return nil, errors.New("适配器 grsai：上游任务 ID 格式不合法")
	}
	opts, err := parseGrsaiOptions(cfg.Options)
	if err != nil {
		opts = &grsaiOptions{authPrefix: grsaiDefaultAuthPrefix, paths: map[string]string{}}
	}
	path := opts.paths["result"]
	if path == "" {
		path = grsaiResultPath
	}
	// 任务号是**查询参数**：上游没有 `/result/{id}` 这种形态，拼成路径段会 404，
	// 而 404 在轮询侧是「上游已不认这个任务号」→ 立即判失败并全额退款。
	buf, err := grsaiDo(ctx, cfg, opts.authPrefix, http.MethodGet,
		path+"?id="+url.QueryEscape(id), nil)
	if err != nil {
		return nil, err
	}
	return grsaiParseTask(buf)
}

// ---------------------------------------------------------------- 探活

// Test 探活：查一个必然不存在的任务号，用「路径是否命中 + 鉴权是否通过」判断渠道可用。
//
// 404 只有在响应体是 Grsai 信封时才判健康：否则运营少写一段路径前缀也会被当成
// 健康渠道，熔断中的渠道被误恢复。
func (Grsai) Test(ctx context.Context, cfg *relay.ChannelConfig) error {
	if cfg == nil {
		return grsaiCfgErr("channel", "渠道配置为空")
	}
	apiKey := strings.TrimSpace(cfg.APIKey)
	if apiKey == "" {
		return grsaiCfgErr("keys", "渠道未配置密钥")
	}
	opts, err := parseGrsaiOptions(cfg.Options)
	if err != nil {
		return err
	}
	path := opts.paths["result"]
	if path == "" {
		path = grsaiResultPath
	}
	resp, buf, doErr := grsaiDoRaw(ctx, cfg, opts.authPrefix, http.MethodGet, path+"?id=__grsai_probe__", nil)
	// 探活必须自己看状态码：grsaiDoRaw 对非 2xx 一律返回错误，但「4xx + 信封」
	// 恰恰说明路径与鉴权都是对的。只有拿不到响应（网络/构造失败）才算探活失败。
	if resp == nil {
		return doErr
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("适配器 grsai：鉴权失败（HTTP %d），请检查渠道密钥与 auth_prefix：%s",
			resp.StatusCode, snippet(buf))
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		if grsaiEnvelopeOK(buf) {
			return nil // 上游用信封表达了"任务不存在" = 路径与鉴权都对
		}
		return fmt.Errorf("适配器 grsai：查询接口路径不存在（HTTP %d），请检查 Base URL 与 paths.result：%s",
			resp.StatusCode, snippet(buf))
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	// 400/422/429 只有在响应体是 Grsai 信封时才说明「路径与鉴权都通了」。
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity ||
		resp.StatusCode == http.StatusTooManyRequests {
		if grsaiEnvelopeOK(buf) {
			return nil
		}
		return fmt.Errorf("适配器 grsai：探活返回 HTTP %d，但响应不是 Grsai 格式（可能 Base URL 写错或路径不符）：%s",
			resp.StatusCode, snippet(buf))
	}
	return fmt.Errorf("适配器 grsai：探活失败（HTTP %d）：%s", resp.StatusCode, snippet(buf))
}

// ---------------------------------------------------------------- 同步端点

// Chat 不承接同步对话。
func (Grsai) Chat(context.Context, *relay.ChannelConfig, *relay.RelayRequest) (*relay.RelayResponse, error) {
	return nil, errGrsaiNoEndpoint
}

// Embeddings 不承接向量请求。
func (Grsai) Embeddings(context.Context, *relay.ChannelConfig, *relay.RelayRequest) (*relay.RelayResponse, error) {
	return nil, errGrsaiNoEndpoint
}

// Completions 不承接旧版补全。
func (Grsai) Completions(context.Context, *relay.ChannelConfig, *relay.RelayRequest) (*relay.RelayResponse, error) {
	return nil, errGrsaiNoEndpoint
}

// StreamChat 不承接流式对话。
func (Grsai) StreamChat(context.Context, *relay.ChannelConfig, *relay.RelayRequest, func(relay.SSEFrame) error) (*relay.StreamResult, error) {
	return nil, errGrsaiNoEndpoint
}

// Forward 承接同步图像端点的桥接（generations / edits）。
//
// 其余路径必须继续报「不支持端点」：这两个以外的同步端点本适配器没有任何实现，
// 空实现成功会让调用方拿到一份不是图片的响应。
func (Grsai) Forward(ctx context.Context, cfg *relay.ChannelConfig, req *relay.RelayRequest, path string) (*relay.RawResponse, error) {
	switch strings.TrimRight(strings.TrimSpace(path), "/") {
	case "/v1/images/generations":
		return grsaiForwardImage(ctx, cfg, req, false)
	case "/v1/images/edits":
		return grsaiForwardImage(ctx, cfg, req, true)
	}
	return nil, errGrsaiNoEndpoint
}

// ---------------------------------------------------------------- 预检

// PreflightModel 告诉运营「这个模型能否被本渠道承接」（保存绑定时显示，不阻断）。
func (Grsai) PreflightModel(modelID string, rawOptions []byte) relay.ModelPreflight {
	opts, err := parseGrsaiOptions(rawOptions)
	if err != nil {
		return relay.ModelPreflight{OK: false, Reason: err.Error()}
	}
	p, id, err := grsaiResolveProfile(opts, modelID, "")
	if err != nil {
		return relay.ModelPreflight{OK: false, Reason: err.Error()}
	}
	note := "上游模型名取自「模型 → 绑定」的 upstream_model"
	if p.Upstream != "" {
		note += "，未填时回落到内置档案 " + p.Upstream
	}
	return relay.ModelPreflight{OK: true, Family: p.Protocol, Note: id + "：" + note}
}

// ---------------------------------------------------------------- HTTP

// grsaiDo 发起一次请求并返回响应体；HTTP 非 2xx 按状态码分档归因。
func grsaiDo(ctx context.Context, cfg *relay.ChannelConfig, authPrefix, method, path string, payload any) ([]byte, error) {
	_, buf, err := grsaiDoRaw(ctx, cfg, authPrefix, method, path, payload)
	return buf, err
}

// grsaiDoRaw 与 grsaiDo 相同，但同时返回响应（探活需要看状态码）。
func grsaiDoRaw(ctx context.Context, cfg *relay.ChannelConfig, authPrefix, method, path string, payload any) (*http.Response, []byte, error) {
	target, err := relay.BuildRawURL(cfg, path)
	if err != nil {
		return nil, nil, err
	}
	var rdr io.Reader
	if payload != nil {
		b, merr := json.Marshal(payload)
		if merr != nil {
			return nil, nil, fmt.Errorf("适配器 grsai：序列化请求体失败：%w", merr)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rdr)
	if err != nil {
		return nil, nil, fmt.Errorf("适配器 grsai：构造请求失败：%w", err)
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key := strings.TrimSpace(cfg.APIKey); key != "" && !strings.ContainsAny(key, "\r\n") {
		req.Header.Set("Authorization", authPrefix+key)
	}

	resp, err := client(cfg).Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("上游请求失败：%w", err)
	}
	defer resp.Body.Close()
	buf, err := readUpstreamBody(resp.Body, maxUpstreamBodyBytes)
	if err != nil {
		return resp, nil, fmt.Errorf("读取上游响应失败：%w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp, buf, grsaiHTTPError(resp.StatusCode, buf)
	}
	return resp, buf, nil
}

// grsaiHTTPError 按状态码分档归因（与 metaso / duomi 同口径）。
//
// 分档错误的代价不是文案难看：400 记成渠道故障会把一条健康渠道熔断，
// 401 记成参数错会让坏 key 永不冷却。
func grsaiHTTPError(status int, buf []byte) error {
	detail := upstreamDetail(buf, status)
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		// 业务拒绝细分：Grsai 在余额不足时也回 400，不能一律归为参数错。
		if classified := relay.ClassifyUpstreamRejection(detail); classified != nil {
			return classified
		}
		return &relay.CallerParamError{Msg: "Grsai 拒绝了本次参数（HTTP " + strconv.Itoa(status) + "）：" + detail}
	case http.StatusUnauthorized, http.StatusForbidden:
		return &relay.HTTPStatusError{Code: status,
			Note: "适配器 grsai：鉴权失败（HTTP " + strconv.Itoa(status) + "），请检查渠道密钥与 auth_prefix：" + detail}
	case http.StatusPaymentRequired:
		// 402 保持普通错误 → 记为上游故障，欠费渠道会被熔断下线，
		// 而不是永远留在候选里让每个请求都白撞一次。
		return &relay.UpstreamQuotaError{Note: fmt.Sprintf("适配器 grsai：上游余额不足（HTTP 402），请充值后重试：%s", detail)}
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return &relay.HTTPStatusError{Code: status,
			Note: "适配器 grsai：接口路径不存在（HTTP " + strconv.Itoa(status) + "），请检查 Base URL 与渠道 paths 配置：" + detail}
	case http.StatusTooManyRequests:
		return &relay.HTTPStatusError{Code: status, Note: "适配器 grsai：上游限流（HTTP 429）：" + detail}
	default:
		return relay.StatusError(status, detail)
	}
}

// grsaiEnvelopeOK 判断响应体是不是 Grsai 的错误信封（`{id,status,error}` 至少含两个键）。
//
// 只用来区分「路径/鉴权正确」与「打到了一个随便返回 404 的域名」：
// 用 HTML 错误页冒充信封会让一条错配的 Base URL 探活成功。
func grsaiEnvelopeOK(buf []byte) bool {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(buf, &doc); err != nil || doc == nil {
		return false
	}
	n := 0
	for _, k := range []string{"id", "status", "error", "results", "usage"} {
		if _, ok := doc[k]; ok {
			n++
		}
	}
	return n >= 2
}

// grsaiRawString 把任意 JSON 值读成字符串（非字符串返回空串）。
func grsaiRawString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	var v string
	if json.Unmarshal(raw, &v) == nil {
		return strings.TrimSpace(v)
	}
	return s
}

// grsaiHTTPURL 判断是否 http(s) 绝对链接。
func grsaiHTTPURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// grsaiPublicURL 校验并返回公网直链（拒绝 data: / 相对路径 / 非 http(s)）。
//
// 与其它适配器同口径：data: 内联不落库、重试时会静默丢素材，而上游按实际素材计费。
func grsaiPublicURL(raw, field string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", &relay.CallerParamError{Msg: field + " 不能为空"}
	}
	if strings.HasPrefix(strings.ToLower(s), "data:") {
		return "", &relay.CallerParamError{Msg: field + " 不支持 data: 内联，请先用 /v1/files 上传后改用公网直链"}
	}
	if !grsaiHTTPURL(s) {
		return "", &relay.CallerParamError{Msg: field + " 必须是 http(s) 公网直链"}
	}
	return s, nil
}

// grsaiRefURLs 校验一组链接（result 顺序即上游素材顺序）。
func grsaiRefURLs(raw []string, limit int, field string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if limit > 0 && len(raw) > limit {
		return nil, &relay.CallerParamError{Msg: fmt.Sprintf(
			"%s 最多 %d 张（当前 %d 张）", field, limit, len(raw))}
	}
	out := make([]string, 0, len(raw))
	for i, it := range raw {
		u, err := grsaiPublicURL(it, fmt.Sprintf("%s[%d]", field, i))
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, nil
}

// ---------------------------------------------------------------- 上游协议速查

// Grsai 协议速查（改动前先看这里，比翻 OpenAPI 快）：
//
//	提交  POST /v1/api/generate       体 {model, prompt, replyType:"async", …}
//	查询  GET  /v1/api/result?id=…    回 {id, status, results:[{url}], usage, progress, error}
//	状态  running / succeeded / failed / violation（**只有四个**，violation 是终态）
//
//	图像  gpt-image-*：{model, prompt, aspectRatio（比例或"宽x高"）, images:[url],
//	                    quality, background, outputFormat, replyType}
//	      **flare / sunburst 只收像素**（比例写法会被上游拒绝）；n 本上游不认。
//	视频  wan-3.0 / agnes-video-2.5：
//	      {model, prompt, aspectRatio（6 个比例）, resolution, duration,
//	       images:[url], audios:[url], videos:[…], firstFrame, lastFrame, seed, replyType}
//	      firstFrame / lastFrame 与 images、audios **互斥**；
//	      agnes 的 videos[] 元素必须带 requireAudio（**字符串**，不是布尔）。
//	视频  minimax-h3：
//	      {model, prompt, aspectRatio（只有 portrait / landscape）, resolution（480p/768p/1080p）,
//	       duration（1–15，1080p ≤10）, images, audios, firstFrame+lastFrame（必须成对）,
//	       seed, promptSkill, replyType}；**没有 videos 字段**。
