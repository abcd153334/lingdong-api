// Package modelcap 定义“能力规则”的作者数据结构。
//
// 它只描述调用方可见的规则；上游注入字段只出现在 LLM 的 Reasoning.Fields 里，
// 由服务端使用，不进入公开契约。
package modelcap

import (
	"fmt"
	"regexp"
	"strings"
)

// DefaultImageMaskField 是图片蒙版请求字段的通用默认值（非 Grsai 候选）。
//
// 唯一真相源：模型能力配置 rules.image.maskField（管理员显式非空优先）；
// 空值时按候选适配器默认经 ResolveImageMaskField 解析，不在适配器内硬编码。
const DefaultImageMaskField = "mask_url"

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

type RefImages struct {
	Max      int64  `json:"max"`
	Min      *int64 `json:"min,omitempty"`
	Required *bool  `json:"required,omitempty"`
}

type RefCount struct {
	Max int64 `json:"max"`
}

type ImageRules struct {
	Edit bool `json:"edit"`
	// EditMask 原生透明蒙版编辑（透明=可修改）；nil = 未声明（跟随预设补齐），仅 edit=true 时有效。
	EditMask *bool `json:"editMask,omitempty"`
	// EditRegion 坐标区域编辑（<bbox> + prompt，如 Seedream 5.0 pro/flash）；nil = 未声明，仅 edit=true 时有效。
	EditRegion *bool `json:"editRegion,omitempty"`
	// MaskField 是上游请求体的透明蒙版字段名。
	// 留空 = 按出站候选适配器默认解析（Grsai 为 mask，其余为 mask_url）；非空 = 管理员显式指定。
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

type TtsRules struct {
	Voices       []Option    `json:"voices"`
	Formats      []Option    `json:"formats"`
	SpeedRange   *SpeedRange `json:"speedRange,omitempty"`
	EmotionModes []Option    `json:"emotionModes,omitempty"`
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

// ValidateImageMaskField 校验蒙版字段名；空值视为合法（按出站候选适配器默认解析）。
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

// ResolveImageMaskField 解析出站蒙版字段名：管理员显式非空值优先；
// 留空按候选适配器协议默认（Grsai 为 mask，其余为 mask_url）。
func ResolveImageMaskField(explicit, adapterID string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed
	}
	if adapterID == "grsai" {
		return "mask"
	}
	return DefaultImageMaskField
}

// Rules 是一个模型的完整能力规则。
type Rules struct {
	Kind            string      `json:"kind"`
	Mode            string      `json:"mode,omitempty"`
	ReferenceImages *RefImages  `json:"referenceImages,omitempty"`
	ReferenceAudios *RefCount   `json:"referenceAudios,omitempty"`
	ReferenceVideos *RefCount   `json:"referenceVideos,omitempty"`
	Image           *ImageRules `json:"image,omitempty"`
	Video           *VideoRules `json:"video,omitempty"`
	LLM             *LlmRules   `json:"llm,omitempty"`
	TTS             *TtsRules   `json:"tts,omitempty"`
	Music           *MusicRules `json:"music,omitempty"`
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
