// Package modelcap 定义“能力规则”的作者数据结构。
//
// 它只描述调用方可见的规则；上游注入字段只出现在 LLM 的 Reasoning.Fields 里，
// 由服务端使用，不进入公开契约。
package modelcap

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// DefaultImageMaskField 是图片蒙版请求字段的统一默认值。
//
// 唯一真相源：模型能力配置 rules.image.maskField（显式非空优先）；
// 留空统一使用 mask，不按适配器分流。
const DefaultImageMaskField = "mask"

var imageMaskFieldRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,63}$`)

// imageMaskReserved 是平台请求体已占用的键，禁止作为蒙版字段名。
var imageMaskReserved = map[string]bool{
	"model": true, "prompt": true, "image": true, "images": true,
	"size": true, "quality": true, "background": true, "n": true,
	"response_format": true, "aspect_ratio": true, "async": true,
}

// Option 是一个可选值（档位/画幅/音色/格式/质量）。
type Option struct {
	Value   string `json:"value"`
	Label   string `json:"label,omitempty"`
	Enabled *bool  `json:"enabled,omitempty"`
}

func (o Option) On() bool { return o.Enabled == nil || *o.Enabled }

// VoiceOption 是 TTS 音色选项：Value 为上游 voice 字段取值，其余字段为展示与检索元数据。
// 元数据全部可选，旧规则里只有 value 的音色仍然合法。
type VoiceOption struct {
	Value       string         `json:"value"`
	Label       string         `json:"label,omitempty"`
	Enabled     *bool          `json:"enabled,omitempty"`
	Description string         `json:"description,omitempty"`
	Gender      string         `json:"gender,omitempty"`
	Age         int            `json:"age,omitempty"`
	Traits      []string       `json:"traits,omitempty"`
	Scenes      []string       `json:"scenes,omitempty"`
	Languages   []Option       `json:"languages,omitempty"`
	Source      string         `json:"source,omitempty"`
	Category    string         `json:"category,omitempty"`
	Features    *VoiceFeatures `json:"features,omitempty"`
	Previews    []VoicePreview `json:"previews,omitempty"`
}

func (v VoiceOption) On() bool { return v.Enabled == nil || *v.Enabled }

// VoiceFeatures 是音色对 SSML / 风格指令 / 时间戳的能力声明（官网明确声明才填）。
type VoiceFeatures struct {
	Ssml        bool `json:"ssml"`
	Instruction bool `json:"instruction"`
	Timestamp   bool `json:"timestamp"`
}

// VoicePreview 是音色试听片段；URL 只放官方公开地址，不落存储。
type VoicePreview struct {
	Label string `json:"label,omitempty"`
	URL   string `json:"url"`
}

var voiceGenderValues = map[string]bool{
	"female": true, "male": true, "child": true, "unknown": true,
}

var voiceSourceValues = map[string]bool{"system": true, "base": true}

// ValidateVoiceOptions 校验 TTS 音色规则；返回人类可读的问题列表（空 = 合法）。
func ValidateVoiceOptions(options []VoiceOption) []string {
	var problems []string
	seen := make(map[string]bool, len(options))
	for i, option := range options {
		prefix := fmt.Sprintf("第 %d 个音色", i+1)
		value := strings.TrimSpace(option.Value)
		if value == "" {
			problems = append(problems, prefix+"缺少 value")
			continue
		}
		if value != option.Value {
			problems = append(problems, fmt.Sprintf("%s（%q）value 不能包含首尾空白", prefix, option.Value))
		}
		if seen[option.Value] {
			problems = append(problems, fmt.Sprintf("音色 value 重复：%q", option.Value))
		}
		seen[option.Value] = true
		if option.Label != "" {
			if strings.TrimSpace(option.Label) == "" {
				problems = append(problems, fmt.Sprintf("音色 %q 的 label 不能为空白", option.Value))
			} else if utf8.RuneCountInString(option.Label) > 64 {
				problems = append(problems, fmt.Sprintf("音色 %q 的 label 超过 64 字", option.Value))
			}
		}
		if option.Gender != "" && !voiceGenderValues[option.Gender] {
			problems = append(problems, fmt.Sprintf("音色 %q 的 gender 非法：%q", option.Value, option.Gender))
		}
		if option.Age < 0 {
			problems = append(problems, fmt.Sprintf("音色 %q 的 age 不能为负数", option.Value))
		}
		if option.Source != "" && !voiceSourceValues[option.Source] {
			problems = append(problems, fmt.Sprintf("音色 %q 的 source 非法：%q", option.Value, option.Source))
		}
		if utf8.RuneCountInString(option.Category) > 32 {
			problems = append(problems, fmt.Sprintf("音色 %q 的 category 超过 32 字", option.Value))
		}
		for j, lang := range option.Languages {
			if strings.TrimSpace(lang.Value) == "" {
				problems = append(problems, fmt.Sprintf("音色 %q 的第 %d 个语种缺少 value", option.Value, j+1))
			}
		}
		for j, preview := range option.Previews {
			raw := strings.TrimSpace(preview.URL)
			if raw == "" {
				problems = append(problems, fmt.Sprintf("音色 %q 的第 %d 条试听缺少 url", option.Value, j+1))
				continue
			}
			parsed, err := url.Parse(raw)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				problems = append(problems, fmt.Sprintf("音色 %q 的第 %d 条试听地址非法：%q", option.Value, j+1, preview.URL))
			}
		}
	}
	return problems
}

type RefImages struct {
	Max      int64  `json:"max"`
	Min      *int64 `json:"min,omitempty"`
	Required *bool  `json:"required,omitempty"`
}

type RefCount struct {
	Max             int64    `json:"max"`
	MinSeconds      *float64 `json:"minSeconds,omitempty"`
	MaxSeconds      *float64 `json:"maxSeconds,omitempty"`
	MaxTotalSeconds *float64 `json:"maxTotalSeconds,omitempty"`
}

type ImageRules struct {
	Edit bool `json:"edit"`
	// EditRegion 坐标区域编辑（<bbox> + prompt，如 Seedream 5.0 pro/flash）；nil = 未声明，仅 edit=true 时有效；
	// 关闭时按透明蒙版协议。
	EditRegion *bool `json:"editRegion,omitempty"`
	// MaskField 是上游请求体的透明蒙版字段名。
	// 留空 = 统一使用默认值 mask；非空 = 管理员显式指定（如多米内置模型 mask_url）。
	MaskField string `json:"maskField,omitempty"`
	// EditShape 表示模型是否真的提供独立的 image.edit 操作（/v1/images/edits）。
	//
	// nil = 沿用旧推断（Edit 为 true 就带 image.edit），保证存量非 Ark 模型行为不变；
	// false = 支持图生图，但只走 image.generate（Ark 的 /images/generations 收 image 字段）。
	// 两者必须分开：Ark 的「能改图」不等于「有 multipart 的 /images/edits 端点」。
	EditShape *bool `json:"editShape,omitempty"`
	Async     bool  `json:"async,omitempty"`
	Group     bool  `json:"group,omitempty"`
	Layer     bool  `json:"layer,omitempty"`
	Stream    bool  `json:"stream,omitempty"`
	Search    bool  `json:"search,omitempty"`
	Native    bool  `json:"native,omitempty"`

	Tiers     []Option                     `json:"tiers"`
	Aspects   []Option                     `json:"aspects"`
	Pixels    map[string]map[string]string `json:"pixels"`
	Counts    []int64                      `json:"counts"`
	Qualities []Option                     `json:"qualities,omitempty"`
}

type DurationGroup struct {
	Durations   []int64  `json:"durations"`
	Resolutions []string `json:"resolutions"`
	Modes       []string `json:"modes,omitempty"`
	Aspects     []string `json:"aspects,omitempty"`
}

// VideoRefExclusion 描述首尾帧模式与参考素材的互斥关系。
type VideoRefExclusion struct {
	ExcludesReferenceImages bool `json:"excludesReferenceImages,omitempty"`
	ExcludesReferenceAudios bool `json:"excludesReferenceAudios,omitempty"`
	ExcludesReferenceVideos bool `json:"excludesReferenceVideos,omitempty"`
}

// VideoRefRequirement 描述某类参考素材对其他素材的前置依赖。
type VideoRefRequirement struct {
	RequiresImages bool `json:"requiresImages,omitempty"`
}

// VideoReferencePolicy 是参考素材之间的依赖/互斥约束（可选，缺省不约束）。
type VideoReferencePolicy struct {
	FirstLastFrame  *VideoRefExclusion   `json:"firstLastFrame,omitempty"`
	ReferenceAudios *VideoRefRequirement `json:"referenceAudios,omitempty"`
	ReferenceVideos *VideoRefRequirement `json:"referenceVideos,omitempty"`
}

type VideoRules struct {
	Aspects        []Option        `json:"aspects"`
	Resolutions    []Option        `json:"resolutions"`
	DurationGroups []DurationGroup `json:"durationGroups"`
	Audio          bool            `json:"audio"`
	FirstLastFrame bool            `json:"firstLastFrame,omitempty"`
	// TextToVideo 是否支持纯文字生成视频。nil = true（兼容旧数据）。
	// 图生视频专用模型（如 Muse）显式置 false，契约才不会多承诺一个必然失败的入口。
	TextToVideo *bool `json:"textToVideo,omitempty"`
	// Native 表示接受厂商原生视频报文（content[] / 私有参数）。
	Native bool `json:"native,omitempty"`
	// ReferencePolicy 是参考素材的依赖/互斥约束。
	ReferencePolicy *VideoReferencePolicy `json:"referencePolicy,omitempty"`
}

type Inputs struct {
	Image bool `json:"image,omitempty"`
	Audio bool `json:"audio,omitempty"`
	Video bool `json:"video,omitempty"`
}

// Reasoning 同时承载公开档位与服务端注入方案。
//
// Levels/Default/AllowOff 会进入公开契约；Fields/Target/MessagePrefix 只服务注入。
type Reasoning struct {
	Preset         string                    `json:"preset,omitempty"`
	Levels         []string                  `json:"levels"`
	Default        string                    `json:"default"`
	DefaultEnabled bool                      `json:"defaultEnabled,omitempty"`
	AllowOff       bool                      `json:"allowOff,omitempty"`
	Fields         map[string]map[string]any `json:"fields,omitempty"`
	Target         string                    `json:"target,omitempty"`
	MessagePrefix  *MessagePrefix            `json:"messagePrefix,omitempty"`
}

type MessagePrefix struct {
	On  string `json:"on,omitempty"`
	Off string `json:"off,omitempty"`
}

type LlmRules struct {
	MaxOutput *int64     `json:"maxOutput,omitempty"`
	Inputs    *Inputs    `json:"inputs,omitempty"`
	Reasoning *Reasoning `json:"reasoning,omitempty"`
}

type SpeedRange struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

// VoiceDesignRules 是音色设计能力（TTS 模型规则的一部分）。
type VoiceDesignRules struct {
	Enabled         bool     `json:"enabled"`
	MaxPromptChars  int      `json:"maxPromptChars,omitempty"`
	MinPreviewChars int      `json:"minPreviewChars,omitempty"`
	MaxPreviewChars int      `json:"maxPreviewChars,omitempty"`
	Languages       []Option `json:"languages,omitempty"`
	PreviewFormats  []Option `json:"previewFormats,omitempty"`
	SampleRates     []Option `json:"sampleRates,omitempty"`
}

// VoiceCloneRules 是音色复刻能力（TTS 模型规则的一部分）。
type VoiceCloneRules struct {
	Enabled                   bool     `json:"enabled"`
	MinAudioSeconds           float64  `json:"minAudioSeconds,omitempty"`
	MaxAudioSeconds           float64  `json:"maxAudioSeconds,omitempty"`
	MaxAudioBytes             int64    `json:"maxAudioBytes,omitempty"`
	AudioFormats              []Option `json:"audioFormats,omitempty"`
	Languages                 []Option `json:"languages,omitempty"`
	EnablePreprocess          bool     `json:"enablePreprocess,omitempty"`
	EnableVolumeNormalization bool     `json:"enableVolumeNormalization,omitempty"`
	Update                    bool     `json:"update,omitempty"`
}

type TtsRules struct {
	Voices              []VoiceOption     `json:"voices"`
	Formats             []Option          `json:"formats"`
	SampleRates         []Option          `json:"sampleRates,omitempty"`
	SpeedRange          *SpeedRange       `json:"speedRange,omitempty"`
	PitchRange          *SpeedRange       `json:"pitchRange,omitempty"`
	VolumeRange         *SpeedRange       `json:"volumeRange,omitempty"`
	EmotionModes        []Option          `json:"emotionModes,omitempty"`
	Instruction         bool              `json:"instruction,omitempty"`
	InstructionMaxChars int               `json:"instructionMaxChars,omitempty"`
	Languages           []Option          `json:"languages,omitempty"`
	Ssml                bool              `json:"ssml,omitempty"`
	VoiceDesign         *VoiceDesignRules `json:"voiceDesign,omitempty"`
	VoiceClone          *VoiceCloneRules  `json:"voiceClone,omitempty"`
}

// AsrRules 是语音识别模型能力规则。
type AsrRules struct {
	Languages              []Option `json:"languages,omitempty"`
	Formats                []Option `json:"formats,omitempty"`
	MaxAudioSeconds        int64    `json:"maxAudioSeconds,omitempty"`
	MaxFileBytes           int64    `json:"maxFileBytes,omitempty"`
	ResponseFormats        []Option `json:"responseFormats"`
	TimestampGranularities []Option `json:"timestampGranularities,omitempty"`
	SpeakerDiarization     bool     `json:"speakerDiarization,omitempty"`
	Vocabulary             bool     `json:"vocabulary,omitempty"`
	KeepDialect            bool     `json:"keepDialect,omitempty"`
	Translate              bool     `json:"translate,omitempty"`
	MaxLanguageHints       int      `json:"maxLanguageHints,omitempty"`
	AudioURL               bool     `json:"audioUrl,omitempty"`
}

// AudioCaptionRules 是云端结构化音频标注模型（如 Qwen-Audio-3.1-Captioner）的能力规则。
type AudioCaptionRules struct {
	MaxAudioSeconds  int64    `json:"maxAudioSeconds,omitempty"`
	MaxFileBytes     int64    `json:"maxFileBytes,omitempty"`
	Formats          []Option `json:"formats,omitempty"`
	Languages        []Option `json:"languages,omitempty"`
	Async            bool     `json:"async,omitempty"`
	AudioSeparation  bool     `json:"audioSeparation,omitempty"`
	MaxSpeakers      int      `json:"maxSpeakers,omitempty"`
	MaxLanguageHints int      `json:"maxLanguageHints,omitempty"`
	AudioURL         bool     `json:"audioUrl,omitempty"`
}

type MusicRules struct {
	// Generate 是否支持作曲（music.generate）。nil = 旧行，按 true 解释。
	Generate *bool `json:"generate,omitempty"`
	// Lyrics 是否支持独立写词（lyrics.generate），与作曲时能否自带歌词无关。
	Lyrics       bool `json:"lyrics,omitempty"`
	CustomMode   bool `json:"customMode,omitempty"`
	Instrumental bool `json:"instrumental,omitempty"`
	// ModelVersion 是上游版本字段（如 SUNO 的 mv），只存服务端、不下发。
	ModelVersion string `json:"modelVersion,omitempty"`
}

// NormalizeImageMaskField 归一蒙版字段：空值回落唯一默认值。
func NormalizeImageMaskField(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return DefaultImageMaskField
	}
	return trimmed
}

// ValidateImageMaskField 校验蒙版字段名；空值视为合法（使用默认值 mask）。
func ValidateImageMaskField(value string) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	if !imageMaskFieldRe.MatchString(trimmed) {
		return fmt.Errorf("蒙版字段 %q 非法：仅允许字母/下划线开头，后续允许字母、数字、_ . -，长度不超过 64", trimmed)
	}
	if imageMaskReserved[trimmed] {
		return fmt.Errorf("蒙版字段 %q 与平台保留键冲突", trimmed)
	}
	return nil
}

// Rules 是一个模型的完整能力规则。
type Rules struct {
	Kind            string             `json:"kind"`
	Mode            string             `json:"mode,omitempty"`
	ReferenceImages *RefImages         `json:"referenceImages,omitempty"`
	ReferenceAudios *RefCount          `json:"referenceAudios,omitempty"`
	ReferenceVideos *RefCount          `json:"referenceVideos,omitempty"`
	Image           *ImageRules        `json:"image,omitempty"`
	Video           *VideoRules        `json:"video,omitempty"`
	LLM             *LlmRules          `json:"llm,omitempty"`
	TTS             *TtsRules          `json:"tts,omitempty"`
	ASR             *AsrRules          `json:"asr,omitempty"`
	AudioCaption    *AudioCaptionRules `json:"audioCaption,omitempty"`
	Music           *MusicRules        `json:"music,omitempty"`
}

// Values 返回启用项的值（保持声明顺序）。
func Values(options []Option) []string {
	out := make([]string, 0, len(options))
	for _, option := range options {
		if option.On() && option.Value != "" {
			out = append(out, option.Value)
		}
	}
	return out
}
