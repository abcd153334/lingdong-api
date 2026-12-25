package adapters

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"lingdong-api/internal/relay"
)

// 本文件是 Grsai 的**视频子协议层**：素材分类与互斥校验、清晰度归一+映射、
// 画幅归一（比例 / 朝向）、三套 `videos[]` 形状。
//
// 三条纪律（改动前先读）：
//  1. **素材只认 input_reference**。平台入口已经把那 5 个自解释字段折进数组并删掉顶层键
//     （`service/task/video_ref.go`），适配器不读顶层 `image` / `audio` / `video`
//     —— 那些键到不了这里。直写上游数组（`images` / `audios` / `videos`）必须拒绝：
//     它们绕过计费与素材校验，转发过去只会「用户以为传了、账单按零计」。
//  2. **不替上游判能力，只做写法翻译**。清晰度的「平台档 → 上游字面量」由
//     `resolution_map` 承担（与 metaso / autodl 同一机制），画幅按协议的枚举表达；
//     上游不认就由上游明确报错，本地不猜。
//  3. **参数错用 CallerParamError**：任务服务据此短路候选循环、直接给调用方 400，
//     而不是「上游提交失败 502」并污染渠道健康度。

// ---------------------------------------------------------------- 入站视图

// grsaiRefItem 是 input_reference 的一项（形状由平台归一，见 video_ref.go）。
type grsaiRefItem struct {
	Type     string `json:"type"`
	ImageURL string `json:"image_url"`
	AudioURL string `json:"audio_url"`
	VideoURL string `json:"video_url"`
}

// grsaiBody 是两个子协议**共用**的请求体视图（图像与视频各读其中一部分）。
//
// 为什么用 struct 而不是 map：漏写一个字段的表现是「静默不生效」，
// 而 struct 让它至少在 review 时可见；未声明的顶层键由 ForwardUnmapped 原样透传，
// 不需要也不应该在这里逐个列举厂商原生键（`seed` / `promptSkill` / `outputFormat`）。
type grsaiBody struct {
	Model  string `json:"model"`
	Prompt string `json:"prompt"`

	// 尺寸相关（图像）：平台在入口把 size / image_size / resolution / aspect_ratio
	// 归一成 billing.ImageSize，本适配器只从 ImageSize 读，不从这些原文里二次解析。
	Size        json.RawMessage `json:"size"`
	ImageSize   json.RawMessage `json:"image_size"`
	Resolution  string          `json:"resolution"`
	AspectRatio string          `json:"aspect_ratio"`
	Ratio       string          `json:"ratio"`

	// 时长（视频）：别名在入口已折成 seconds，这里两个都留着只为兼容老报文。
	Seconds  json.RawMessage `json:"seconds"`
	Duration json.RawMessage `json:"duration"`

	Image  json.RawMessage `json:"image"`
	Images json.RawMessage `json:"images"`
	Audios json.RawMessage `json:"audios"`
	Videos json.RawMessage `json:"videos"`
	// maskURL / maskField 由网关按模型能力配置抽取并注入（唯一真相源）。
	maskURL        string
	maskField      string
	Quality        string          `json:"quality"`
	Background     string          `json:"background"`
	ResponseFormat string          `json:"response_format"`
	N              json.RawMessage `json:"n"`
	Content        json.RawMessage `json:"content"`

	InputReference []grsaiRefItem `json:"input_reference"`

	// raw 是客户端原文：未映射的顶层键从这里原样补进出站报文。
	raw json.RawMessage
}

// grsaiRefs 是素材按语义分类后的视图（顺序保持请求顺序）。
type grsaiRefs struct {
	firstFrame string
	lastFrame  string
	images     []string
	audios     []string
	videos     []string
}

// grsaiClassifyRefs 解析素材并做本地拒绝（data: 内联 / 缺链接 / 类型不认识 / 首尾帧重复）。
//
// type 的封闭集与平台 `videoRefTypes` 完全一致，包括厂商原生的 reference_* 与 base_video：
// 认不出 type 时**必须报错**而不是兜底成图片 —— 兜底会让一张音频按图片计费。
func grsaiClassifyRefs(items []grsaiRefItem) (*grsaiRefs, error) {
	out := &grsaiRefs{}
	for i, it := range items {
		typ := strings.ToLower(strings.TrimSpace(it.Type))
		link := ""
		switch typ {
		case "first_frame", "first-frame":
			typ, link = "first_frame", it.ImageURL
		case "last_frame", "last-frame":
			typ, link = "last_frame", it.ImageURL
		case "image", "reference_image", "":
			typ, link = "image", it.ImageURL
		case "audio", "reference_audio":
			typ, link = "audio", it.AudioURL
		case "video", "reference_video", "base_video":
			typ, link = "video", it.VideoURL
		default:
			return nil, &relay.CallerParamError{Msg: fmt.Sprintf(
				"第 %d 个素材的 type %q 不支持（可用：image / first_frame / last_frame / audio / video）",
				i+1, it.Type)}
		}
		link = strings.TrimSpace(link)
		if link == "" {
			return nil, &relay.CallerParamError{Msg: fmt.Sprintf("第 %d 个素材（%s）缺少链接", i+1, typ)}
		}
		if strings.HasPrefix(strings.ToLower(link), "data:") {
			return nil, &relay.CallerParamError{Msg: "Grsai 不支持 data: 内联素材，请先用 /v1/files 上传后改用公网直链"}
		}
		switch typ {
		case "first_frame":
			if out.firstFrame != "" {
				return nil, &relay.CallerParamError{Msg: "首帧只能有一个"}
			}
			out.firstFrame = link
		case "last_frame":
			if out.lastFrame != "" {
				return nil, &relay.CallerParamError{Msg: "尾帧只能有一个"}
			}
			out.lastFrame = link
		case "image":
			out.images = append(out.images, link)
		case "audio":
			out.audios = append(out.audios, link)
		case "video":
			out.videos = append(out.videos, link)
		}
	}
	// 上限取所有模型里最宽的那个（happywan 50 图 / 10 音 / 10 视频）：比它更多必然被上游拒绝，
	// 本地拦住省一次出站与一条渠道健康样本。
	if len(out.images) > grsaiMaxRefImages {
		return nil, &relay.CallerParamError{Msg: fmt.Sprintf(
			"参考图最多 %d 张（当前 %d 张）", grsaiMaxRefImages, len(out.images))}
	}
	if len(out.audios) > grsaiMaxRefAudios {
		return nil, &relay.CallerParamError{Msg: fmt.Sprintf(
			"参考音频最多 %d 段（当前 %d 段）", grsaiMaxRefAudios, len(out.audios))}
	}
	if len(out.videos) > grsaiMaxRefVideos {
		return nil, &relay.CallerParamError{Msg: fmt.Sprintf(
			"参考视频最多 %d 段（当前 %d 段）", grsaiMaxRefVideos, len(out.videos))}
	}
	return out, nil
}

// ---------------------------------------------------------------- 清晰度

// grsaiTierOrder / grsaiTierList 是 resolution_map 允许的平台档位（与计费侧档位键同一套写法）。
var grsaiTierOrder = []string{"480p", "720p", "1080p", "2k", "4k"}

// grsaiTierSet 是 grsaiTierOrder 的查表形式。
var grsaiTierSet = stringSet(grsaiTierOrder)

// grsaiTierOrderList 是给运维看的档位枚举。
var grsaiTierOrderList = strings.Join(grsaiTierOrder, " / ")

// grsaiNormalizeTier 把用户写的 `resolution` 归一成**平台档位键**。
//
// 三种写法都要接（`video_common.go` 的字段说明承诺了 `宽x高`）：
//  1. 档位词：480p / 720p / 1080p / 2k / 4k；
//  2. `768p` → 吸附到 `720p`：这是**上游写法**（minimax 只认 768p），
//     用户从别家文档抄过来会写它；不吸附的话映射表永远命不中（单向门）。
//  3. `宽x高` / `宽×高` → 按**短边**折到最近的档位（与 metaso 同规则）。
func grsaiNormalizeTier(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return "", &relay.CallerParamError{Msg: "缺少 resolution（该模型要求显式清晰度）"}
	}
	// 上游写法反吸附：只在「映射表里没有这个键」时才需要，但它是最常见的粘贴错误。
	if v == "768p" {
		return "720p", nil
	}
	if grsaiTierSet[v] {
		return v, nil
	}
	idx := strings.IndexAny(v, "x×*")
	if idx <= 0 {
		return "", &relay.CallerParamError{Msg: fmt.Sprintf(
			"无法识别的分辨率「%s」（支持 %s 或 宽x高，如 1280x720）", strings.TrimSpace(raw), grsaiTierOrderList)}
	}
	// 分隔符按 rune 宽度前移：× 是 3 字节，用 idx+1 会切在字符中间。
	_, w := utf8.DecodeRuneInString(v[idx:])
	if w <= 0 || idx+w >= len(v) {
		return "", &relay.CallerParamError{Msg: fmt.Sprintf("无法识别的分辨率「%s」", strings.TrimSpace(raw))}
	}
	width, werr := strconv.Atoi(strings.TrimSpace(v[:idx]))
	height, herr := strconv.Atoi(strings.TrimSpace(v[idx+w:]))
	if werr != nil || herr != nil || width <= 0 || height <= 0 {
		return "", &relay.CallerParamError{Msg: fmt.Sprintf("无法识别的分辨率「%s」", strings.TrimSpace(raw))}
	}
	short := width
	if height < short {
		short = height
	}
	switch {
	case short <= 480:
		return "480p", nil
	case short <= 720:
		return "720p", nil
	case short <= 1080:
		return "1080p", nil
	case short <= 1440:
		return "2k", nil
	default:
		return "4k", nil
	}
}

// grsaiMapResolution 把平台档位翻成上游字面量（`resolution_map` 是唯一依据）。
//
// 映射不到（该档没配 / 配成空串）时本地 400 并列出可用档位：
// 把平台档原样发给上游等于推一个必然 400 的请求，而真正的原因（本模型没有这一档）
// 只有平台知道。
func grsaiMapResolution(opts *grsaiOptions, proto, raw string) (string, error) {
	tier, err := grsaiNormalizeTier(raw)
	if err != nil {
		return "", err
	}
	table := opts.resolution[proto]
	up, ok := table[tier]
	if ok && strings.TrimSpace(up) != "" {
		return up, nil
	}
	avail := make([]string, 0, len(table))
	for _, t := range grsaiTierOrder {
		if v, has := table[t]; has && strings.TrimSpace(v) != "" {
			avail = append(avail, t)
		}
	}
	if len(avail) == 0 {
		avail = append(avail, grsaiTierOrder...)
	}
	return "", &relay.CallerParamError{Msg: fmt.Sprintf(
		"该模型的清晰度不支持 %s 档（可用：%s）", tier, strings.Join(avail, " / "))}
}

// ---------------------------------------------------------------- 画幅

// grsaiRatios 是 wan / agnes 支持的画幅（官方枚举，顺序即报错文案的顺序）。
var grsaiRatios = []string{"21:9", "16:9", "4:3", "1:1", "3:4", "9:16"}

// grsaiRatioSet 是 grsaiRatios 的查表形式。
var grsaiRatioSet = func() map[string]bool {
	m := make(map[string]bool, len(grsaiRatios))
	for _, r := range grsaiRatios {
		m[r] = true
	}
	return m
}()

// grsaiAspectOf 归一 wan / agnes 的画幅。
//
// `video.wan` 协议（wan-3.0 / happywan）文档支持 `adaptive`，按协议层放行直传；
// 具体模型是否支持由模型能力/文档约束，适配器不再按模型名拦截。
// `video.agnes` 文档未声明 adaptive，仍本地 400 并列出 6 个可用比例。
func grsaiAspectOf(proto, aspect, ratio string) (string, error) {
	v := strings.TrimSpace(aspect)
	if v == "" {
		v = strings.TrimSpace(ratio)
	}
	if v == "" {
		// 上游把 aspectRatio 列为必填；缺省取 16:9（横屏成片的默认观感）。
		return "16:9", nil
	}
	if grsaiRatioSet[v] {
		return v, nil
	}
	if strings.EqualFold(v, "adaptive") {
		if proto == grsaiProtoVideoWan {
			return "adaptive", nil
		}
		return "", &relay.CallerParamError{Msg: "该模型的画幅不支持 adaptive：请写具体比例（" +
			strings.Join(grsaiRatios, " / ") + "）"}
	}
	avail := grsaiRatios
	if proto == grsaiProtoVideoWan {
		avail = append([]string{"adaptive"}, grsaiRatios...)
	}
	return "", &relay.CallerParamError{Msg: fmt.Sprintf(
		"画幅 %q 不支持（可用：%s）", v, strings.Join(avail, " / "))}
}

// grsaiOrientationOf 把画幅折成 minimax 唯一认识的朝向词。
//
// 为什么由平台推导而不是直接 400：家族文档的画幅枚举里就有 `21:9` / `3:4`，
// 读者按文档写会得到「不支持」；而「横 / 竖」是**模型的画质维度**、不是用户的可选项，
// 推导与 AutoDL 的 orientationOf 同构（那里也是按 w>h / w<h 折）。
func grsaiOrientationOf(aspect, ratio string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(aspect))
	if v == "" {
		v = strings.ToLower(strings.TrimSpace(ratio))
	}
	switch v {
	case "":
		// 纯文字生成缺省横屏（与「16:9」的默认观感一致）。
		return "landscape", nil
	case "portrait", "landscape":
		return v, nil
	}
	idx := strings.Index(v, ":")
	if idx <= 0 {
		return "", &relay.CallerParamError{Msg: fmt.Sprintf(
			"画幅 %q 不支持（该模型只有横屏 portrait / landscape 两种，请写具体比例如 16:9 或 9:16）", v)}
	}
	w, werr := strconv.Atoi(strings.TrimSpace(v[:idx]))
	h, herr := strconv.Atoi(strings.TrimSpace(v[idx+1:]))
	if werr != nil || herr != nil || w <= 0 || h <= 0 {
		return "", &relay.CallerParamError{Msg: fmt.Sprintf("画幅 %q 不是合法比例（形如 16:9）", v)}
	}
	switch {
	case w > h:
		return "landscape", nil
	case w < h:
		return "portrait", nil
	default:
		// 上游没有方形档：静默改成横屏等于「按方图下单、出横屏成片」。
		return "", &relay.CallerParamError{Msg: "该模型没有方形画幅（1:1）：请改用横屏（如 16:9）或竖屏（如 9:16）"}
	}
}

// ---------------------------------------------------------------- 时长

// grsaiSecondValue 解析单个时长值（JSON 数字或数字字符串）；缺失/非法返回 -1。
func grsaiSecondValue(raw json.RawMessage) int64 {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return -1
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		if v, err := strconv.ParseInt(strings.TrimSpace(str), 10, 64); err == nil {
			return v
		}
	}
	return -1
}

// grsaiVideoSeconds 取本次出站要用的秒数。
//
// 优先用平台归一值 `req.Seconds`（它是计费基准），其次回落请求体 ——
// 客户端可能只写 `duration`，只看一个键必然丢时长；丢了时长上游按自己的默认值出片，
// 而平台仍按请求秒数计费（少收或多收），账单表面完全正常。
//
// `OmitDuration` / `AutoDuration` 在本上游都必须拒绝：官方把 `duration` 列为必填，
// 不下发时长等于把一次必然 400 的请求推给上游（还会白占一条渠道健康样本）。
func grsaiVideoSeconds(body *grsaiBody, req *relay.TaskSubmitRequest) (int64, error) {
	if req != nil {
		if req.OmitDuration || req.AutoDuration {
			return 0, &relay.CallerParamError{Msg: "该模型要求显式时长：请在请求里写 seconds" +
				"（整数秒，具体范围以模型能力为准）"}
		}
		if req.Seconds > 0 {
			return req.Seconds, nil
		}
	}
	for _, raw := range []json.RawMessage{body.Seconds, body.Duration} {
		if n := grsaiSecondValue(raw); n > 0 {
			return n, nil
		}
	}
	return 0, &relay.CallerParamError{Msg: "缺少 seconds（该模型要求显式时长）"}
}

// ---------------------------------------------------------------- 出站组装

// grsaiVideoLocalOnly 是视频出站时必须丢弃的键：平台已消费 / 已翻译 / 只允许走素材字段。
//
// 漏掉任何一个的后果都是「请求体里同时出现平台写法与上游写法」：
// 上游要么按其中一个静默生效（另一个被忽略，账单与成片对不上），要么直接 400。
var grsaiVideoLocalOnly = []string{
	"model", "prompt", "seconds", "duration", "resolution", "size", "width", "height",
	"aspect_ratio", "ratio", "input_reference",
	"image", "audio", "video", "first_frame", "last_frame",
	"images", "audios", "videos",
	"content", "metadata", "watermark", "callback_url",
	// generate_audio 是平台规范键，映射为上游 wan 系列的布尔 audio；不能再原样透传。
	"generate_audio",
}

// grsaiRequireAudioOf 读取 agnes 的 `requireAudio`（厂商原生键，值是**字符串**）。
//
// 官方把它列为 videos[] 元素的必填项且是 string：照着布尔下发会被判参数错，
// 而那条错会被归因成渠道故障。这里统一折成 "true" / "false" 两个字符串。
func grsaiRequireAudioOf(raw json.RawMessage) (string, bool, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return "", false, nil
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		v := strings.ToLower(strings.TrimSpace(str))
		if v == "true" || v == "false" {
			return v, true, nil
		}
		return "", false, &relay.CallerParamError{Msg: fmt.Sprintf(
			"requireAudio 只能是 \"true\" 或 \"false\"（当前 %q）", str)}
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		if b {
			return "true", true, nil
		}
		return "false", true, nil
	}
	return "", false, &relay.CallerParamError{Msg: `requireAudio 只能是 "true" 或 "false"`}
}

// grsaiGenerateAudioOf 读取 happywan 的音频开关（平台规范键 generate_audio）。
//
// 平台顶层 `audio` 已被定义为“参考音频”并折进 input_reference，不能同时承载布尔开关；
// 因此这里读 `generate_audio`，出站再翻译成上游的 `audio`。未传 = 沿用上游默认 true。
func grsaiGenerateAudioOf(raw json.RawMessage) (bool, bool, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return false, false, nil
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b, true, nil
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		v := strings.ToLower(strings.TrimSpace(str))
		switch v {
		case "true":
			return true, true, nil
		case "false":
			return false, true, nil
		}
	}
	return false, false, &relay.CallerParamError{Msg: "generate_audio 只能是布尔值 true / false"}
}

// grsaiBuildVideoPayload 把平台请求体重建成上游视频报文（白名单 + 原生键透传）。
func grsaiBuildVideoPayload(body *grsaiBody, opts *grsaiOptions, proto, upstream string,
	req *relay.TaskSubmitRequest) (map[string]any, error) {
	prompt := strings.TrimSpace(body.Prompt)
	if prompt == "" {
		return nil, &relay.CallerParamError{Msg: "缺少 prompt（画面描述必填）"}
	}
	if utf8.RuneCountInString(prompt) > grsaiMaxPromptRunes {
		return nil, &relay.CallerParamError{Msg: fmt.Sprintf(
			"prompt 超过 %d 字符上限（当前 %d）", grsaiMaxPromptRunes, utf8.RuneCountInString(prompt))}
	}
	// 直写上游素材数组：它们绕过平台的素材校验与计费归集（只有 input_reference 会落库计数），
	// 转发过去的表现是「用户以为传了参考图、账单按零计」，而上游可能真的用了那张图。
	for _, kv := range []struct {
		key  string
		raw  json.RawMessage
		hint string
	}{
		{"images", body.Images, "image"},
		{"audios", body.Audios, "audio"},
		{"videos", body.Videos, "video"},
	} {
		if !isJSONAbsent(kv.raw) {
			return nil, &relay.CallerParamError{Msg: fmt.Sprintf(
				`"%s" 不是平台字段：请改用 %s（一张写字符串、多张写数组），平台按它做素材校验与计费`,
				kv.key, kv.hint)}
		}
	}

	refs, err := grsaiClassifyRefs(body.InputReference)
	if err != nil {
		return nil, err
	}

	// 首尾帧与参考图 / 参考音频互斥（官方原文：firstFrame / lastFrame 与 images、audios 互斥）。
	// 静默择一等于「用户传了两套、上游只用一套」，而成片是怎么来的无从解释。
	if refs.firstFrame != "" || refs.lastFrame != "" {
		if len(refs.images) > 0 || len(refs.audios) > 0 {
			return nil, &relay.CallerParamError{Msg: "首帧 / 尾帧与参考图、参考音频互斥：" +
				"要锁定首尾画面请只给 first_frame / last_frame，要用参考图 / 参考音频请去掉首尾帧"}
		}
	}

	// requireAudio 是 agnes 的厂商原生键：别的协议写了就明确报错，
	// 原样透传会让它变成一条「上游不认识的键」——用户看到的报错与字段毫无关系。
	if proto != grsaiProtoVideoAgnes {
		if _, has, verr := grsaiRequireAudioOf(grsaiRawOf(body.raw, "requireAudio")); verr != nil {
			return nil, verr
		} else if has {
			return nil, &relay.CallerParamError{Msg: "requireAudio 只对 agnes-video-2.5 有效：" +
				"当前模型请删掉该字段（要参考视频请用 video）"}
		}
	}

	requireAudio := "false"
	if proto == grsaiProtoVideoMinimax {
		// 首尾帧必须成对：只给一张时上游会拒绝，而错误文案里没有「首尾帧」三个字。
		if (refs.firstFrame == "") != (refs.lastFrame == "") {
			return nil, &relay.CallerParamError{Msg: "首尾帧必须成对填写：给了 first_frame 就要给 last_frame，反之亦然"}
		}
		// 本上游的 H3 没有参考视频字段：透传会被当未知键丢掉，成片里没有那段参考。
		if len(refs.videos) > 0 {
			return nil, &relay.CallerParamError{Msg: "该模型不支持参考视频（video）：" +
				"请改用 image 提供画面参考，或用 first_frame / last_frame 锁定首尾画面"}
		}
	}

	generateAudio, hasGenerateAudio, gerr := grsaiGenerateAudioOf(grsaiRawOf(body.raw, "generate_audio"))
	if gerr != nil {
		return nil, gerr
	}
	if hasGenerateAudio && proto != grsaiProtoVideoWan {
		return nil, &relay.CallerParamError{Msg: "generate_audio 只对 wan-video 系列有效：" +
			"当前模型请删掉该字段"}
	}

	resolution, err := grsaiMapResolution(opts, proto, body.Resolution)
	if err != nil {
		return nil, err
	}
	seconds, err := grsaiVideoSeconds(body, req)
	if err != nil {
		return nil, err
	}

	payload := map[string]any{
		"model":      upstream,
		"prompt":     prompt,
		"duration":   seconds,
		"resolution": resolution,
		// replyType 恒为 async：json 是阻塞到出结果（gpt-image 单张实测 540s，
		// 入口 nginx 的 proxy_read_timeout 是 960s），stream 本平台不消费。
		"replyType": "async",
	}

	if proto == grsaiProtoVideoMinimax {
		orientation, aerr := grsaiOrientationOf(body.AspectRatio, body.Ratio)
		if aerr != nil {
			return nil, aerr
		}
		payload["aspectRatio"] = orientation
	} else {
		aspect, aerr := grsaiAspectOf(proto, body.AspectRatio, body.Ratio)
		if aerr != nil {
			return nil, aerr
		}
		payload["aspectRatio"] = aspect
	}
	if hasGenerateAudio {
		payload["audio"] = generateAudio
	}

	if len(refs.images) > 0 {
		payload["images"] = refs.images
	}
	if len(refs.audios) > 0 {
		payload["audios"] = refs.audios
	}
	if refs.firstFrame != "" {
		payload["firstFrame"] = refs.firstFrame
	}
	if refs.lastFrame != "" {
		payload["lastFrame"] = refs.lastFrame
	}
	if len(refs.videos) > 0 {
		if proto == grsaiProtoVideoAgnes {
			// 用户可显式要求「参考视频必须带音轨」；没有参考视频时它无意义，
			// 静默忽略会让用户以为这个约束生效了。
			if v, has, verr := grsaiRequireAudioOf(grsaiRawOf(body.raw, "requireAudio")); verr != nil {
				return nil, verr
			} else if has {
				requireAudio = v
			}
		}
		switch proto {
		case grsaiProtoVideoWan:
			// wan 的元素只有 {url}：多给键会被当未知字段拒绝。
			items := make([]map[string]any, 0, len(refs.videos))
			for _, u := range refs.videos {
				items = append(items, map[string]any{"url": u})
			}
			payload["videos"] = items
		case grsaiProtoVideoAgnes:
			// requireAudio 是**必填字符串**；startSeconds 省略即上游默认 0。
			items := make([]map[string]any, 0, len(refs.videos))
			for _, u := range refs.videos {
				items = append(items, map[string]any{"url": u, "requireAudio": requireAudio})
			}
			payload["videos"] = items
		}
	} else if proto == grsaiProtoVideoAgnes {
		// 没有参考视频却写了 requireAudio：这是运营/客户端的误配，明确报错而不是丢掉。
		if _, has, verr := grsaiRequireAudioOf(grsaiRawOf(body.raw, "requireAudio")); verr != nil {
			return nil, verr
		} else if has {
			return nil, &relay.CallerParamError{Msg: "requireAudio 只对参考视频生效：请同时给 video 字段，或去掉 requireAudio"}
		}
	}

	relay.ForwardUnmapped(payload, body.raw, grsaiVideoLocalOnly...)
	return payload, nil
}

// grsaiRawOf 从原始报文里取一个顶层键（不存在返回 nil）。
//
// 只用于读厂商原生键（`requireAudio` 这类不在平台词表里的键）：
// 把它们声明进 grsaiBody 会让「平台字段」与「厂商字段」的边界消失。
func grsaiRawOf(raw json.RawMessage, key string) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m[key]
}
