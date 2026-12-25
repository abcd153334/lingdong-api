package task

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"lingdong-api/internal/pkg/ssrf"
	"lingdong-api/internal/relay"
)

// ParseSubmit 解析并校验提交请求：参数 + 素材摘要（素材默认透传原 URL，仅做 SSRF 校验）。
// 入口先做 new-api 兼容别名归一（D2：duration→seconds、width×height→resolution、image→首帧参考），
// 归一后的请求体同时用于解析与转发，上游只会收到本平台规范字段。
//
// 这里**只做解析，不做模态相关的必填校验**：同一个端点承载视频/图像/音乐，
// "seconds 必填"只对视频成立，而 modality 要到 Submit 里查模型才知道。
// 模态校验见 validateModality（非法值仍在此处 400，例如 seconds="abc"）。
func ParseSubmit(body []byte) (*SubmitRequest, error) {
	body, err := normalizeSubmitBody(body)
	if err != nil {
		// 归一阶段自己的参数错（image_urls 与 image 冲突、元素类型错）必须原样上抛：
		// 折成通用的「参数不合法」会让用户只能靠猜。
		if errors.Is(err, ErrInvalidParam) {
			return nil, err
		}
		return nil, ErrInvalidParam
	}
	var raw struct {
		Model   string          `json:"model"`
		Prompt  string          `json:"prompt"`
		Seconds json.RawMessage `json:"seconds"`
		// Duration 是厂商原生时长字段（Ark 的 duration）。
		//
		// 必须认它：原生体（content[] 形态）里没有 seconds，只有 duration。
		// 不认的后果是「照着官方文档粘贴的请求在本平台 400 必须指定 seconds」，
		// 而用户看不出这两者是同一个语义。
		Duration    json.RawMessage `json:"duration"`
		Size        string          `json:"size"`
		ImageSize   string          `json:"image_size"`
		Resolution  string          `json:"resolution"`
		Seed        json.RawMessage `json:"seed"`
		Metadata    map[string]any  `json:"metadata"`
		InputRef    []inputRefItem  `json:"input_reference"`
		N           json.RawMessage `json:"n"`
		AspectRatio string          `json:"aspect_ratio"`
		Quality     string          `json:"quality"`
		// 组图 / 图层：决定「一次调用最多产出几张」，冻结要用，必须一并解析。
		SeqImageGen string          `json:"sequential_image_generation"`
		LayerDecomp json.RawMessage `json:"layer_decomposition"`
		SeqOptions  struct {
			MaxImages json.RawMessage `json:"max_images"`
		} `json:"sequential_image_generation_options"`
		LayerOptions struct {
			MaxImages json.RawMessage `json:"max_images"`
		} `json:"layer_decomposition_options"`
		Background string `json:"background"`
		// 蒙版：默认名 mask，mask_url 是兼容别名；实际出站字段由模型能力配置 maskField 决定。
		// 两者只用于提交前公网校验，不改变出站字段与计费。
		MaskURL string `json:"mask_url"`
		Mask    string `json:"mask"`
		MV      string `json:"mv"`
		Tags    string `json:"tags"`
		Title   string `json:"title"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, ErrInvalidParam
	}
	if strings.TrimSpace(raw.Model) == "" {
		return nil, ErrInvalidParam
	}
	// 三态：缺失（present=false）不再报错，但**类型非法仍 400**。
	// 两者必须分开：把 "" / "abc" 当成"未传"会静默按 0 秒冻结（等于白送），
	// 把"未传"当非法又会挡掉图像/音乐（它们本来就没有秒数概念）。
	secs, present, ok := parseSeconds(raw.Seconds)
	if !ok {
		return nil, ErrInvalidParam
	}
	if !present {
		// seconds 缺失时回落到 duration（原生体的写法）。两者都是「时长」，
		// 但计费基准只有一个：先到先得，绝不相加或取最大。
		secs, _, ok = parseSeconds(raw.Duration)
		if !ok {
			return nil, ErrInvalidParam
		}
	}
	// 档位此处**不做归一**：视频档位（480p/720p/1080p）与图像档位（1K/2K/4K）
	// 语义完全不同，在解析阶段统一压成视频档会让图像档位信息不可恢复
	// （1024x1024 → 1080p 之后，图像永远命中不了 1K 档）。归一延后到 validateModality。
	resolution := firstNonEmpty(raw.Resolution, raw.Size)
	// 图像尺寸的解析与归一都在 billing（与同步链路同一个函数），这里只保留原文。
	//
	// 原文必须留：重放体要用它（见 params.SizeRaw 的注释），而归一后的档位只进计费。
	// 归一本身在 validateImageModality 做 —— 那里才有模型价目表（决定「卖哪几档」）。

	col, err := collectRefs(raw.InputRef)
	if err != nil {
		return nil, err
	}
	// 厂商原生体（Ark 的 content[]）：素材写在 content 数组里，input_reference 为空。
	//
	// 必须在**提交时**抽取并落库（而不是留给适配器）：结算是读 request_params 的，
	// 素材个数不落库 = 参考图/参考视频全部计 0（配了 ref_image_price 也全免），
	// 并且 SSRF 校验被整条绕过（原生体能让上游去抓内网地址）。
	//
	// 两条素材写法互斥：同时接受会造出「按 content 计费、按 input_reference 出站」的
	// 双重口径（Ark 原生通道只认 content，input_reference 会被原样发过去成未知字段）。
	if items, native, nerr := nativeContentItems(body); nerr != nil {
		return nil, nerr
	} else if native {
		if len(raw.InputRef) > 0 {
			return nil, fmt.Errorf("%w：content[] 与 input_reference 只能二选一（content[] 是厂商原生体写法）", ErrInvalidParam)
		}
		if col, err = collectRefs(items); err != nil {
			return nil, err
		}
	}

	seed, serr := parseSeed(raw.Seed, raw.Metadata)
	if serr != nil {
		return nil, ErrInvalidParam
	}
	// 张数宽松解析：类型不符按未传（图像之外的模态根本不认这个字段）。
	n := parseLooseInt(raw.N)

	return &SubmitRequest{
		Model: raw.Model, Prompt: raw.Prompt, Seconds: secs, Resolution: resolution,
		Refs: col.refs, Body: body, links: col.links, hasInlineVideo: col.hasInlineVideo,
		MaskURL: firstNonEmpty(strings.TrimSpace(raw.MaskURL), strings.TrimSpace(raw.Mask)),
		Params: params{
			Model: raw.Model, Prompt: raw.Prompt, Seconds: secs, Resolution: resolution,
			References: col.refs, Metadata: raw.Metadata,
			InputRef: col.storedRefs, HasInline: col.hasInline, Seed: seed,
			ImageN:  n,
			SizeRaw: strings.TrimSpace(raw.Size), ResolutionRaw: strings.TrimSpace(raw.Resolution),
			ImageSizeRaw: strings.TrimSpace(raw.ImageSize),
			SeqImageGen:  strings.TrimSpace(raw.SeqImageGen), MaxImages: parseLooseInt(raw.SeqOptions.MaxImages),
			LayerDecomp: looseTrue(raw.LayerDecomp), LayerMaxImages: parseLooseInt(raw.LayerOptions.MaxImages),
			AspectRatio: strings.TrimSpace(raw.AspectRatio), Quality: strings.TrimSpace(raw.Quality),
			Background: strings.TrimSpace(raw.Background),
			MusicMV:    strings.TrimSpace(raw.MV), Tags: strings.TrimSpace(raw.Tags), Title: strings.TrimSpace(raw.Title),
		},
	}, nil
}

// ParseVideoSubmit 是**视频提交**的解析入口。
//
// 与 ParseSubmit 的唯一差别：在通用归一之前，把厂商原生的顶层 `image_urls`
// 折叠成 `input_reference`（type=image）。
//
// 为什么必须折叠而不是原样透传（那是本轮整改前的做法）：
//   - 平台只对 `in.Req.links` 做 SSRF 校验，而 links 只从 input_reference 归集 ——
//     顶层数组会被整条绕过，上游可以拿它去抓内网地址；
//   - 结算读的是落库的 input_reference（参考图张数与单价），顶层数组不落库
//     ⇒ 参考图全部计 0，而账单照收。
//
// 为什么只在视频入口做：图像端点的 `image_urls` 是另一套语义（部分适配器把它当
// 上游原生字段直接转发），在这里一并折叠会改变那些模型的行为。
func ParseVideoSubmit(body []byte) (*SubmitRequest, error) {
	// 模式是控制字段：先取出并删除，绝不随请求体转发给上游。
	body, mode, err := takeVideoMode(body)
	if err != nil {
		return nil, err
	}
	body, err = foldVideoImageURLs(body)
	if err != nil {
		return nil, err
	}
	// 视频入口专属归一（别名删键 + role 翻译），详见 video_ref.go。
	// 放在 ParseSubmit 之前：里面会再跑一次 normalizeSubmitBody，那时别名已删、
	// role 已翻译，它变成幂等空操作。
	body, err = normalizeVideoBody(body)
	if err != nil {
		return nil, err
	}
	req, err := ParseSubmit(body)
	if err != nil {
		return nil, err
	}
	req.VideoMode = mode
	req.Params.VideoMode = mode
	return req, nil
}

// videoSubmitModes 是 `video_mode` 的封闭集；写错直接 400，不猜测。
var videoSubmitModes = map[string]struct{}{
	"text_only": {}, "image_to_video": {}, "first_last_frame": {},
	"multi_ref": {}, "library_multi_ref": {},
}

// takeVideoMode 读取并移除视频模式控制字段。
//
// 为什么在这里删：`video_mode` 不是契约参数，也不是上游字段。
// 留着会被适配器的未知键闸门拒绝（AutoDL），或者被原样透传给上游。
func takeVideoMode(body []byte) ([]byte, string, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, "", ErrInvalidParam
	}
	raw, ok := m["video_mode"]
	if !ok {
		return body, "", nil
	}
	text, ok := raw.(string)
	if !ok {
		return nil, "", fmt.Errorf("%w：video_mode 必须是字符串", ErrInvalidParam)
	}
	mode := strings.TrimSpace(text)
	if mode != "" {
		if _, valid := videoSubmitModes[mode]; !valid {
			return nil, "", fmt.Errorf("%w：video_mode 不支持 %q", ErrInvalidParam, mode)
		}
	}
	delete(m, "video_mode")
	out, err := json.Marshal(m)
	if err != nil {
		return nil, "", ErrInvalidParam
	}
	return out, mode, nil
}

// foldVideoImageURLs 把顶层 image_urls 折叠成 input_reference 并删掉原键。
//
// 三条规则（每条都对应一类真实故障）：
//  1. 有 `content[]` 时原样返回：那是厂商原生体，`image_urls` 不属于它的语义，
//     折叠进去会造出两套素材口径；
//  2. 与 `input_reference` 同时出现 ⇒ 400：两种素材写法并存时，"按哪套计费、
//     按哪套出站"没有隐式优先级 —— content[] 与 input_reference 已经是这个口径；
//  3. 元素必须是非空字符串：静默跳过会让用户以为图传上了（而计费按张数）。
func foldVideoImageURLs(body []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, ErrInvalidParam
	}
	if _, hasContent := m["content"]; hasContent {
		return body, nil
	}
	raw, ok := m["image_urls"]
	if !ok {
		return body, nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%w：image_urls 必须是字符串数组", ErrInvalidParam)
	}
	if _, hasRef := m["input_reference"]; hasRef {
		return nil, fmt.Errorf("%w：image_urls 与 input_reference 只能二选一", ErrInvalidParam)
	}
	// `image` 现在也接受数组，两者是同一个语义的两种载体。
	// 同时给就是"两份多图列表"，按哪份出站、按哪份计费没有隐式优先级 ——
	// 与 image_urls + input_reference 同一口径。
	if _, hasImage := m["image"]; hasImage {
		return nil, fmt.Errorf("%w：image_urls 与 image 只能二选一", ErrInvalidParam)
	}
	refs := make([]any, 0, len(arr))
	for _, v := range arr {
		s, isStr := v.(string)
		if !isStr || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("%w：image_urls 的每个元素都必须是非空字符串（公网直链）", ErrInvalidParam)
		}
		refs = append(refs, map[string]any{"type": "image", "image_url": strings.TrimSpace(s)})
	}
	delete(m, "image_urls")
	if len(refs) > 0 {
		m["input_reference"] = refs
	}
	return json.Marshal(m)
}

// ParseRegenerate 解析再生成请求（POST /v1/video/regenerations）。
//
// 与 ParseSubmit 的差别只有三处：**不要求 seconds**（由源任务或 base_video 决定）、
// 要求 source_task_id 或 base_video 之一、params.Kind 固定为 regeneration。
func ParseRegenerate(body []byte) (*SubmitRequest, error) {
	body, err := normalizeSubmitBody(body)
	if err != nil {
		return nil, ErrInvalidParam
	}
	var raw struct {
		Model        string          `json:"model"`
		Prompt       string          `json:"prompt"`
		Size         string          `json:"size"`
		Resolution   string          `json:"resolution"`
		SourceTaskID json.RawMessage `json:"source_task_id"`
		Metadata     map[string]any  `json:"metadata"`
		InputRef     []inputRefItem  `json:"input_reference"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, ErrInvalidParam
	}
	if strings.TrimSpace(raw.Model) == "" {
		return nil, ErrInvalidParam
	}
	// 档位同样不在这里归一：配了 resolution_fixed 的模型（可灵）请求根本不传档位，
	// 在这里要求必填会让再生成直接 400。归一与兜底统一由 validateModality 负责。
	resolution := firstNonEmpty(raw.Resolution, raw.Size)
	srcRef := strings.Trim(strings.TrimSpace(string(raw.SourceTaskID)), `"`)
	if srcRef == "null" {
		srcRef = ""
	}
	if srcRef != "" && !IsPublicID(srcRef) {
		// 形态错就是参数错：让它走到「二选一」分支会被答成"缺 source_task_id"，
		// 而真实原因是号写错了（例如把上游单号填了进来）。
		return nil, fmt.Errorf("%w：source_task_id 必须是本平台的任务号（task_ 开头）", ErrInvalidParam)
	}
	col, err := collectRefs(raw.InputRef)
	if err != nil {
		return nil, err
	}
	hasBaseVideo := false
	for _, r := range col.storedRefs {
		if r.Type == "base_video" {
			hasBaseVideo = true
			break
		}
	}
	if srcRef == "" && !hasBaseVideo {
		return nil, fmt.Errorf("%w：再生成需要 source_task_id 或 base_video 之一", ErrInvalidParam)
	}
	if srcRef != "" && hasBaseVideo {
		return nil, fmt.Errorf("%w：source_task_id 与 base_video 只能二选一", ErrInvalidParam)
	}

	return &SubmitRequest{
		Model: raw.Model, Prompt: raw.Prompt, Resolution: resolution,
		Refs: col.refs, Body: body, links: col.links, SourceTaskRef: srcRef,
		Params: params{
			Model: raw.Model, Prompt: raw.Prompt, Resolution: resolution,
			References: col.refs, Metadata: raw.Metadata,
			InputRef: col.storedRefs, HasInline: col.hasInline, Kind: KindRegeneration,
		},
	}, nil
}

// collectRefs 把 input_reference 解析成三个视图（计费 / 链接 / 重放）。
func collectRefs(items []inputRefItem) (*refCollect, error) {
	out := &refCollect{
		refs:       make([]RefSummary, 0, len(items)),
		links:      make([]string, 0, len(items)),
		storedRefs: make([]InputRefSummary, 0, len(items)),
	}
	for _, r := range items {
		kind, link := refKind(r.Type, r.ImageURL, r.AudioURL, r.VideoURL)
		if kind == "" || strings.TrimSpace(link) == "" {
			return nil, ErrInvalidParam
		}
		// 素材链接按形态分三档，**判定只有这一处**（出站抓取与重放都按它走）：
		//   - inline：data: 内联体，不落 URL 也不出网；
		//   - asset：上游素材库 ID（Ark 的 asset://，预置素材/虚拟人像），既不是 URL
		//     也不该被 SSRF 拒绝 —— 它是上游自己的标识，平台只负责原样转发；
		//   - remote：http(s)，必须过 SSRF 校验（防内网探测 / DNS rebinding）。
		switch refLinkScheme(link) {
		case "inline":
		case "asset":
		case "remote":
			if ssrf.ValidatePublicURL(link) != nil {
				return nil, ErrReferenceInvalid
			}
		default:
			// file:// / ftp:// / 无 scheme 等一律拒：上游抓不到，且这类写法
			// 唯一的现实用途就是绕开 SSRF 校验（形如 file:///etc/passwd）。
			return nil, ErrReferenceInvalid
		}
		out.refs = append(out.refs, RefSummary{Kind: kind, SHA256: refDigest(link), SizeBytes: refSize(link)})
		out.links = append(out.links, link)
		if refLinkScheme(link) == "inline" {
			// 内联素材不落 URL：9 张图 + 3 段音频的 base64 会把 request_params 撑到几 MB。
			// 但必须记住「有过内联素材」，否则重试会静默退化成纯文本请求。
			out.hasInline = true
			if kind == "video" {
				// 参考视频按秒计费：内联体读不到时长，必须在冻结前拒（见 probeRefVideos）。
				out.hasInlineVideo = true
			}
			continue
		}
		out.storedRefs = append(out.storedRefs, InputRefSummary{Type: inputRefType(r.Type, kind), URL: link})
	}
	return out, nil
}

// refLinkScheme 归一素材链接的形态：inline / asset / remote / ""（非法）。
//
// 三档判定必须唯一：SSRF 校验、参考视频探测、素材落库都读它，
// 任何一处另写 `strings.HasPrefix(link, "data:")` 都会漏掉 asset:// 那一档。
func refLinkScheme(link string) string {
	l := strings.ToLower(strings.TrimSpace(link))
	switch {
	case strings.HasPrefix(l, "data:"):
		return "inline"
	case strings.HasPrefix(l, "asset://"):
		return "asset"
	case strings.HasPrefix(l, "http://"), strings.HasPrefix(l, "https://"):
		return "remote"
	default:
		return ""
	}
}

// nativeContentItems 把厂商原生体的 content[] 归一成平台素材项（type + 链接）。
//
// 只做**形态**归一，不做语义判定：SSRF、内联体、素材摘要全部交给 collectRefs，
// 保证原生体与规范体走同一条素材管道（两条管道的结果必然是「一条漏校验、一条漏计费」）。
//
// 「是不是原生体」的判据与适配器完全一致（content 能解成非空数组），
// 判定分叉的后果是「平台按规范体计费、适配器按原生体出站」—— 两边都自洽，账是错的。
//
// 不认识的内容类型直接 400：静默跳过等于「用户以为素材进去了、平台按 0 个素材计费」。
func nativeContentItems(body []byte) ([]inputRefItem, bool, error) {
	var probe struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return nil, false, nil
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(probe.Content, &raws); err != nil || len(raws) == 0 {
		return nil, false, nil
	}
	items := make([]inputRefItem, 0, len(raws))
	for _, raw := range raws {
		var it struct {
			Type     string          `json:"type"`
			Role     string          `json:"role"`
			ImageURL json.RawMessage `json:"image_url"`
			VideoURL json.RawMessage `json:"video_url"`
			AudioURL json.RawMessage `json:"audio_url"`
		}
		if err := json.Unmarshal(raw, &it); err != nil {
			return nil, false, fmt.Errorf("%w：content[] 的元素必须是对象", ErrInvalidParam)
		}
		switch strings.ToLower(strings.TrimSpace(it.Type)) {
		case "text", "draft_task":
			// 文本与样片任务 ID 不是素材：不占素材费，也不需要落库重放。
			continue
		case "image_url":
			u := contentURL(it.ImageURL)
			if u == "" {
				return nil, false, fmt.Errorf("%w：content[] 的 image_url 缺少 url", ErrInvalidParam)
			}
			items = append(items, inputRefItem{Type: inputRefType(it.Role, "image"), ImageURL: u})
		case "video_url":
			u := contentURL(it.VideoURL)
			if u == "" {
				return nil, false, fmt.Errorf("%w：content[] 的 video_url 缺少 url", ErrInvalidParam)
			}
			items = append(items, inputRefItem{Type: "video", VideoURL: u})
		case "audio_url":
			u := contentURL(it.AudioURL)
			if u == "" {
				return nil, false, fmt.Errorf("%w：content[] 的 audio_url 缺少 url", ErrInvalidParam)
			}
			items = append(items, inputRefItem{Type: "audio", AudioURL: u})
		default:
			return nil, false, fmt.Errorf("%w：content[] 含不支持的内容类型 %q（支持 text / image_url / video_url / audio_url / draft_task）",
				ErrInvalidParam, it.Type)
		}
	}
	return items, true, nil
}

// contentURL 读取 content 元素里的链接：官方形态是 {"url": "..."}，
// 也接受裸字符串写法（客户端常把它当字段而不是对象传）。
func contentURL(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var obj struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return strings.TrimSpace(obj.URL)
	}
	return ""
}

// inputRefType 归一素材类型（供重放；别名与适配器保持一致）。
func inputRefType(typ, kind string) string {
	switch t := strings.ToLower(strings.TrimSpace(typ)); t {
	case "first-frame":
		return "first_frame"
	case "last-frame":
		return "last_frame"
	case "":
		return kind
	default:
		return t
	}
}

// parseSeed 解析随机种子（顶层 seed 优先，其次 metadata.seed），必须为整数。
//
// 任务表没有 seed 列：不在这里记住它，重试就会换一个随机种子，
// 同一提示词重试出完全不同的结果，用户无法复现。
func parseSeed(raw json.RawMessage, md map[string]any) (*int64, error) {
	if s := strings.TrimSpace(string(raw)); s != "" && s != "null" {
		text := strings.Trim(strings.TrimSpace(s), `"`)
		// 先按整数精确解析：走 float64 会把超过 2^53 的种子静默改写
		// （9007199254740993 → …992），而那正是「用户指定了同一个种子、
		// 却拿到不同结果」的来源——错得很小，但不可复现。
		if n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64); err == nil {
			return &n, nil
		}
		v, err := strconv.ParseFloat(text, 64)
		if err != nil || v != float64(int64(v)) {
			return nil, ErrInvalidParam
		}
		n := int64(v)
		return &n, nil
	}
	v, ok := md["seed"]
	if !ok {
		return nil, nil
	}
	switch t := v.(type) {
	case float64:
		if t != float64(int64(t)) {
			return nil, ErrInvalidParam
		}
		n := int64(t)
		return &n, nil
	case json.Number:
		i, err := t.Int64()
		if err != nil {
			return nil, ErrInvalidParam
		}
		return &i, nil
	default:
		return nil, ErrInvalidParam
	}
}

// jsonNumber 读取一个数值型字段（UseNumber 之后的 json.Number / 字符串写法 / 老式 float64）。
//
// 为什么三种都认：请求体来自任意客户端，`"duration":"5"` 与 `"duration":5` 都见过；
// 只认其中一种会让另一种静默失效（时长丢失 → 按 0 秒冻结 → 白送一次生成）。
func jsonNumber(v any) (float64, bool) {
	switch t := v.(type) {
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case float64:
		return t, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f, err == nil
	}
	return 0, false
}

// normalizeSubmitBody 做 new-api 兼容别名归一（D2）：
//   - duration → seconds（seconds 未传时）
//   - width × height → resolution "WxH"（resolution/size 均未传时）
//   - image（URL/base64 字符串）→ input_reference 首元素（首帧参考）
//
// 其余字段（含 metadata、厂商扩展）原样保留；非 JSON 交由上层解析报错。
//
// 厂商原生体（非空 `content[]`）**整体原样返回**，一个别名都不注入：
// 原生通道的语义是"除 model 外逐字节转发"，注入 seconds/resolution 就是往 Ark
// 请求体里塞它不认识的顶层字段；注入 image 更糟——凭空多出一份素材，
// 而平台侧并不会为它计费（原生体禁重试、素材从 content 抽取）。
func normalizeSubmitBody(body []byte) ([]byte, error) {
	// UseNumber：默认解码成 float64 会把大整数改写（seed 1234567890123 →
	// 1.234567890123e+12），归一后的请求体再发给上游就是另一个种子/另一份参数。
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if arr, ok := m["content"].([]any); ok && len(arr) > 0 {
		return body, nil // 与适配器的 arkIsNative 同一判据，见 nativeContentItems
	}
	if _, hasSeconds := m["seconds"]; !hasSeconds {
		if f, ok := jsonNumber(m["duration"]); ok {
			m["seconds"] = json.Number(strconv.FormatFloat(f, 'f', -1, 64))
		}
	}
	if _, hasRes := m["resolution"]; !hasRes {
		if _, hasSize := m["size"]; !hasSize {
			w, wok := jsonNumber(m["width"])
			h, hok := jsonNumber(m["height"])
			if wok && hok && w > 0 && h > 0 {
				m["resolution"] = fmt.Sprintf("%dx%d", int(w), int(h))
			}
		}
	}
	if s, ok := m["image"].(string); ok && strings.TrimSpace(s) != "" {
		ref := map[string]any{"type": "image", "image_url": strings.TrimSpace(s)}
		switch refs := m["input_reference"].(type) {
		case []any:
			m["input_reference"] = append([]any{ref}, refs...)
		default:
			m["input_reference"] = []any{ref}
		}
	}
	// 数组形态的 `image`（多张参考图）同样折进 input_reference，**顶层键保留**给适配器读。
	//
	// 为什么数组也要折：collectRefs 只认 input_reference，数组形态此前只留在顶层，
	// 于是异步链路数不到参考图（RefImages=0，与同步链路口径不一致），
	// 而且这些 URL **绕过了 SSRF 校验**（内联/相对路径能一路进到适配器）。
	// 顶层键不能删：同步适配器读的是 image / image_urls 原文（见 duomiSyncImageURLs）。
	if arr, ok := m["image"].([]any); ok && len(arr) > 0 {
		refs, _ := m["input_reference"].([]any)
		have := make(map[string]bool, len(refs))
		for _, r := range refs {
			if obj, ok := r.(map[string]any); ok {
				if u, ok := obj["image_url"].(string); ok {
					have[u] = true
				}
			}
		}
		added := make([]any, 0, len(arr))
		for _, it := range arr {
			u, ok := it.(string)
			if !ok || strings.TrimSpace(u) == "" || have[strings.TrimSpace(u)] {
				continue
			}
			have[strings.TrimSpace(u)] = true
			added = append(added, map[string]any{"type": "image", "image_url": strings.TrimSpace(u)})
		}
		if len(added) > 0 {
			m["input_reference"] = append(added, refs...)
		}
	}
	// image_urls 是 nano 系的**官方字段名**，平台规范写法是 image（一张写字符串、多张写数组）。
	//
	// 必须在这里折成 image 并删键，理由是三条链路读的是同一份归一结果：
	//   - 不折，同步网关只认 `image`（relayHead.Image），用户按官方文档传 image_urls
	//     会被静默当成"没有参考图" → 图生图退化成文生图，账单一切正常；
	//   - 不折，异步链路的计费侧数不到参考图（RefImages=0），与同步口径不一致；
	//   - gpt-image 的出站白名单还把 image_urls 列为"平台内部键"直接丢掉。
	// 两套写法同时出现是**冲突**而不是取其一：静默择一会让用户以为另一份也生效了。
	// image_urls 是 nano 系的**官方字段名**，平台规范写法是 image（一张写字符串、多张写数组）。
	//
	// 折叠实现只此一处（relay.FoldImageURLsMap）：同步网关对同一份报文也要做同样的折叠，
	// 写在两个地方就会分叉 —— 异步认、同步不认，用户按文档传参考图会拿到纯文生图。
	if err := relay.FoldImageURLsMap(m); err != nil {
		return nil, fmt.Errorf("%w：%s", ErrInvalidParam, err)
	}
	// first_frame / last_frame 是首尾帧的便捷写法，等价于 input_reference 里同 type 的元素。
	//
	// 必须折叠进 input_reference **并删掉顶层键**：
	//   - 只有走 input_reference 才做 SSRF 校验、才计入素材费；留在顶层等于开了一条绕过素材管控的通道；
	//   - 不删原键则上游会同时收到两套写法，各适配器行为不可控。
	for _, kv := range [][2]string{{"first_frame", "first_frame"}, {"last_frame", "last_frame"}} {
		v, ok := m[kv[0]].(string)
		if !ok || strings.TrimSpace(v) == "" {
			continue
		}
		refs, _ := m["input_reference"].([]any)
		if !hasInputRefType(refs, kv[1]) {
			refs = append(refs, map[string]any{"type": kv[1], "image_url": strings.TrimSpace(v)})
			m["input_reference"] = refs
		}
		delete(m, kv[0])
	}
	return json.Marshal(m)
}

// hasInputRefType 判断 input_reference 里是否已有指定 type 的元素（避免折叠出重复首帧/尾帧）。
func hasInputRefType(refs []any, typ string) bool {
	for _, r := range refs {
		obj, ok := r.(map[string]any)
		if !ok {
			continue
		}
		if t, ok := obj["type"].(string); ok && strings.EqualFold(strings.TrimSpace(t), typ) {
			return true
		}
	}
	return false
}

// endpointLabelOf 生成「跳过渠道」文案里的端点名。
//
// 端点为空（重试路径）时退回模态：只写 "不承接端点 ，跳过" 会让人以为少打了一个字。
func endpointLabelOf(endpointKey, modality string) string {
	if k := strings.TrimSpace(endpointKey); k != "" {
		return k
	}
	return modality + "/*"
}
