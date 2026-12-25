// Package canvasmedia 把画布媒体入参映射成「生成草稿」，再交给契约构体。
//
// 本文件是桌面 `canvas-media-adapter.ts:buildDraft` 的逐字移植：任何字段改动
// 都必须与桌面同步，否则同一份节点参数在两端会生成不同的请求。
package canvasmedia

import (
	"errors"
	"fmt"
	"strings"

	"lingdong-api/internal/modelcontract"
)

// Ref 是工作区相对路径的引用素材。
type Ref struct {
	Path     string `json:"path"`
	MimeType string `json:"mimeType"`
}

// GenerateInput 是 `NodeMediaGenerateInput` 的服务端投影（只取构体需要的字段）。
type GenerateInput struct {
	MediaType       string `json:"mediaType"`
	Prompt          string `json:"prompt"`
	NodeID          string `json:"nodeId"`
	OutputDirectory string `json:"outputDirectory"`
	Ratio           string `json:"ratio"`
	Duration        *int   `json:"duration"`
	Resolution      string `json:"resolution"`
	GenerateAudio   *bool  `json:"generateAudio"`
	Mode            any    `json:"mode"`
	Images          []Ref  `json:"images"`
	// Mask 是原生透明蒙版编辑输入（独立于参考图，不计参考图张数）。
	Mask           *Ref           `json:"mask"`
	Videos         []Ref          `json:"videos"`
	Audios         []Ref          `json:"audios"`
	FirstFrame     *Ref           `json:"firstFrame"`
	LastFrame      *Ref           `json:"lastFrame"`
	ReferenceAudio *Ref           `json:"referenceAudio"`
	ParamOverrides map[string]any `json:"paramOverrides"`
	Other          map[string]any `json:"other"`
}

// Source 是待 finalize 上传/编码的参考素材。
type Source struct {
	URL      string `json:"url"`
	MimeType string `json:"mimeType,omitempty"`
	Order    int    `json:"order"`
}

// Draft 对应 `MediaGenerationDraft`（字段名与桌面一致，便于对照）。
type Draft struct {
	Prompt                string
	AspectRatio           string
	DurationSec           *int
	VideoResolution       string
	VideoMode             string
	GenerateAudioOverride *bool
	RawRefs               []string
	MaskURL               string
	LastFrameRawRef       *string
	PrimaryReferenceIndex *int
	ReferenceVideoSources []Source
	ReferenceAudioSources []Source
	// ReferenceAudioURL 是 TTS 音色参考音频（已发布的公网 URL）。
	ReferenceAudioURL string
	ParamOverrides    map[string]any
	MusicTitle        string
	MusicStyleTags    string
	MusicLyrics       string
	MakeInstrumental  *int
	CustomMode        *int
}

// 视频生成模式（与 shared `CANVAS_VIDEO_GEN_MODES` 一致）。
var videoGenModes = map[string]struct{}{
	"text_only": {}, "image_to_video": {}, "first_last_frame": {}, "multi_ref": {}, "library_multi_ref": {},
}

// OutputDirectory 与桌面 `canvasOutputDirectoryOf` 逐字一致：
// 任务级 > 请求级 > `assets/<nodeId>`，并归一斜杠与前导 `/`。
func OutputDirectory(input GenerateInput) string {
	dir := strings.TrimSpace(input.OutputDirectory)
	if dir == "" {
		node := strings.TrimSpace(input.NodeID)
		if node == "" {
			node = "generated"
		}
		dir = "assets/" + node
	}
	dir = strings.ReplaceAll(dir, "\\", "/")
	return strings.TrimLeft(dir, "/")
}

// ResolveVideoMode 校验视频模式：只接受 canonical `VideoGenMode`。
func ResolveVideoMode(input GenerateInput) (string, error) {
	mode, ok := input.Mode.(string)
	if !ok {
		return "", errors.New("视频模式无效")
	}
	if _, canonical := videoGenModes[mode]; !canonical {
		return "", errors.New("视频模式无效")
	}
	return mode, nil
}

// BuildVideoRefs 按模式决定实际提交的参考图，杜绝 firstFrame 与 images 重复。
func BuildVideoRefs(input GenerateInput, mode string) (rawRefs []string, lastFrame *string, err error) {
	switch mode {
	case "first_last_frame":
		if input.FirstFrame == nil || input.LastFrame == nil {
			return nil, nil, errors.New("首尾帧视频需要首帧与尾帧参考图")
		}
		last := input.LastFrame.Path
		return []string{input.FirstFrame.Path}, &last, nil
	case "multi_ref", "library_multi_ref":
		out := make([]string, 0, len(input.Images))
		for _, item := range input.Images {
			out = append(out, item.Path)
		}
		return out, nil, nil
	case "image_to_video":
		if len(input.Images) > 0 {
			out := make([]string, 0, len(input.Images))
			for _, item := range input.Images {
				out = append(out, item.Path)
			}
			return out, nil, nil
		}
		if input.FirstFrame != nil {
			return []string{input.FirstFrame.Path}, nil, nil
		}
		if input.LastFrame != nil {
			return []string{input.LastFrame.Path}, nil, nil
		}
		return nil, nil, nil
	default:
		return nil, nil, nil
	}
}

// BuildDraft 逐字段对应桌面 `buildDraft`。
func BuildDraft(input GenerateInput) (Draft, error) {
	draft := Draft{Prompt: input.Prompt}

	if input.MediaType == "video" {
		mode, err := ResolveVideoMode(input)
		if err != nil {
			return Draft{}, err
		}
		draft.VideoMode = mode
		refs, last, err := BuildVideoRefs(input, mode)
		if err != nil {
			return Draft{}, err
		}
		draft.RawRefs = refs
		draft.LastFrameRawRef = last
		if mode != "multi_ref" && len(refs) > 0 {
			primary := 0
			draft.PrimaryReferenceIndex = &primary
		}
		if input.GenerateAudio != nil {
			draft.GenerateAudioOverride = input.GenerateAudio
		}
		if input.Resolution != "" {
			draft.VideoResolution = input.Resolution
		}
		if input.Duration != nil {
			draft.DurationSec = input.Duration
		}
	}
	if input.MediaType == "image" && input.Mask != nil {
		draft.MaskURL = strings.TrimSpace(input.Mask.Path)
	}
	if input.Ratio != "" {
		draft.AspectRatio = input.Ratio
	}
	for index, item := range input.Videos {
		draft.ReferenceVideoSources = append(draft.ReferenceVideoSources, Source{URL: item.Path, MimeType: item.MimeType, Order: index})
	}
	for index, item := range input.Audios {
		draft.ReferenceAudioSources = append(draft.ReferenceAudioSources, Source{URL: item.Path, MimeType: item.MimeType, Order: index})
	}

	other := input.ParamOverrides
	if other == nil {
		other = input.Other
	}
	if len(other) > 0 {
		draft.ParamOverrides = other
	}
	if input.ReferenceAudio != nil {
		draft.ReferenceAudioURL = strings.TrimSpace(input.ReferenceAudio.Path)
	}
	if input.MediaType == "audio" {
		if v, ok := other["title"].(string); ok {
			draft.MusicTitle = v
		}
		draft.MakeInstrumental = firstFlag(other, "instrumental", "make_instrumental")
		draft.CustomMode = flagOf(other["custom_mode"])
		// 画布的音乐开关始终有明确状态：缺省必须是 false（带人声、非自定义），
		// 不能把「未提供」留给渠道默认值 —— 渠道把 make_instrumental 默认成 true 时，
		// 用户没勾纯音乐也会得到纯音乐。公开 API 的「未提供=渠道默认」语义不受影响。
		if draft.MakeInstrumental == nil {
			draft.MakeInstrumental = new(int)
		}
		if draft.CustomMode == nil {
			draft.CustomMode = new(int)
		}
		// 画布只有提示词一个文本源：自定义模式下提示词即歌词；其余模式不带歌词。
		// 不读取 other 的 lyrics/tags/style —— 那是历史多真相源，会让节点提示词被替换。
		if *draft.CustomMode == 1 {
			draft.MusicLyrics = strings.TrimSpace(draft.Prompt)
		}
		// 纯音乐与歌词/自定义模式互斥：在这里收敛，避免把 `instrumental_lyrics_conflict` 留给服务端。
		if *draft.MakeInstrumental == 1 {
			draft.MusicLyrics = ""
			draft.CustomMode = new(int)
		}
		// 已经落到 Draft 显式字段的键不再作为扩展参数二次下发：否则旧项目里的
		// 字符串开关/历史 lyrics 会覆盖归一后的值。
		draft.ParamOverrides = stripMusicSemanticOverrides(other)
	}
	return draft, nil
}

// HasParam 判断契约是否声明了某个参数键（TTS 参考音频等可选能力由它决定是否下发）。
func HasParam(model modelcontract.ModelElement, key string) bool {
	for _, param := range model.Params {
		if param.Key == key {
			return true
		}
	}
	return false
}

// musicSemanticOverrideKeys 是已经落到 Draft 显式字段的键：不得再作为扩展参数下发。
//
// 画布的音乐语义只有「提示词 + 开关 + 歌名」四项，lyrics/tags/style 由剪辑页/API 使用；
// prompt/model 是节点标准字段，也不允许从 paramOverrides 覆盖。
var musicSemanticOverrideKeys = map[string]struct{}{
	"model": {}, "prompt": {}, "lyrics": {}, "tags": {}, "style": {},
	"title": {}, "instrumental": {}, "make_instrumental": {}, "custom_mode": {},
}

// stripMusicSemanticOverrides 返回只含非语义扩展键的副本（空则 nil）。
func stripMusicSemanticOverrides(other map[string]any) map[string]any {
	if len(other) == 0 {
		return nil
	}
	out := make(map[string]any, len(other))
	for key, value := range other {
		if _, skip := musicSemanticOverrideKeys[key]; skip {
			continue
		}
		out[key] = value
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// flagOf 把开关值归一成 1/0；兼容 bool、0/1 与 "true"/"false"。
func flagOf(value any) *int {
	on, ok := boolOf(value)
	if !ok {
		return nil
	}
	n := 0
	if on {
		n = 1
	}
	return &n
}

func firstFlag(other map[string]any, keys ...string) *int {
	for _, key := range keys {
		if flag := flagOf(other[key]); flag != nil {
			return flag
		}
	}
	return nil
}

func boolOf(value any) (bool, bool) {
	switch v := value.(type) {
	case bool:
		return v, true
	case int:
		return v != 0, true
	case float64:
		return v != 0, true
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true":
			return true, true
		case "0", "false":
			return false, true
		}
	}
	return false, false
}

// DebugString 仅用于日志/测试断言（避免把整个结构打进来）。
func (d Draft) DebugString() string {
	return fmt.Sprintf("mode=%s refs=%d videos=%d audios=%d", d.VideoMode, len(d.RawRefs), len(d.ReferenceVideoSources), len(d.ReferenceAudioSources))
}
