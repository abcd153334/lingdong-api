package contractderive

import (
	"fmt"
	"strings"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/modelfield"
	"lingdong-api/internal/service/contract"
)

// Compile 把管理员规则机械编译成公开契约。
//
// 它只做投影：不猜值、不按渠道裁剪、不覆盖规则。
func Compile(m model.Model, rules modelcap.Rules, extraRaw []byte, facts []BindingFacts) (contract.Payload, []contract.Issue) {
	capability, ok := contract.CapabilityOf(m.Modality)
	if !ok {
		return contract.Payload{}, []contract.Issue{{
			Path: "capability", Code: "unsupported",
			Message: fmt.Sprintf("模态 %q 没有对应的契约 capability", m.Modality),
		}}
	}
	template, _ := modelfield.Template(string(capability))
	issues := validateRules(capability, rules)

	features := rulesFeatures(capability, rules)
	operations := rulesOperations(capability, rules)
	caps := contractCapabilities(capability, rules, features, facts)
	params := rulesParams(capability, rules, template, m)
	params = append(params, extraParams(extraRaw)...)
	params = append(params, specParams(capability, facts, params)...)
	// 能力与参数一致：声明了原生音画同步却没有任何可下发开关（generate_audio），
	// 说明配置/能力失配；宁可把能力降为不可控，也不对提示词与用户谎称支持。
	if capability == modelcontract.ModelCapabilityVideo && caps.Video != nil && caps.Video.Audio &&
		findParam(params, "generate_audio") < 0 {
		caps.Video.Audio = false
		caps.Features = dropFeature(caps.Features, modelcontract.VideoAudio)
	}
	limits := rulesLimits(m, rules)

	return contract.Payload{
		Capability:   capability,
		Capabilities: caps,
		Params:       params,
		Operations:   operations,
		Limits:       limits,
	}, issues
}

/* ------------------------------------------------------------------ *
 * features / operations
 * ------------------------------------------------------------------ */

// musicGenerateEnabled 区分「旧规则没有 generate 键」与「管理台显式关闭」。
func musicGenerateEnabled(m *modelcap.MusicRules) bool {
	if m == nil {
		return false
	}
	if m.Generate != nil {
		return *m.Generate
	}
	return true
}

func rulesFeatures(capability modelcontract.ModelCapability, rules modelcap.Rules) []modelcontract.Feature {
	var out []modelcontract.Feature
	switch capability {
	case modelcontract.ModelCapabilityImage:
		out = append(out, modelcontract.T2I)
		if rules.Image != nil {
			if rules.Image.Edit {
				out = append(out, modelcontract.I2I)
			}
			// 兼容旧数据：显式 Group 或旧的 counts>1 推断都算组图。
			if rules.Image.Group || len(rules.Image.Counts) > 1 {
				out = append(out, modelcontract.ImageGroup)
			}
			if rules.Image.Layer {
				out = append(out, modelcontract.ImageLayer)
			}
			if rules.Image.Stream {
				out = append(out, modelcontract.ImageStream)
			}
			if rules.Image.Search {
				out = append(out, modelcontract.ImageWebSearch)
			}
			if rules.Image.Native {
				out = append(out, modelcontract.ImageNative)
			}
		}
	case modelcontract.ModelCapabilityVideo:
		if rules.Video == nil || rules.Video.TextToVideo == nil || *rules.Video.TextToVideo {
			out = append(out, modelcontract.T2V)
		}
		if refMax(rules.ReferenceImages) > 0 {
			out = append(out, modelcontract.I2V)
		}
		if rules.Video != nil && rules.Video.FirstLastFrame {
			out = append(out, modelcontract.FirstLast)
		}
		if refCountMax(rules.ReferenceAudios) > 0 {
			out = append(out, modelcontract.RefAudio)
		}
		if refCountMax(rules.ReferenceVideos) > 0 {
			out = append(out, modelcontract.RefVideo)
		}
		if rules.Video != nil && rules.Video.Audio {
			out = append(out, modelcontract.VideoAudio)
		}
		if rules.Video != nil && rules.Video.Native {
			out = append(out, modelcontract.VideoNative)
		}
	case modelcontract.ModelCapabilityMusic:
		// nil = 旧规则：历史上 music.generate 恒在，按可作曲解释。
		if rules.Music == nil || musicGenerateEnabled(rules.Music) {
			out = append(out, modelcontract.FeatureMusic)
		}
		if rules.Music != nil && rules.Music.Lyrics {
			out = append(out, modelcontract.Lyrics)
		}
	}
	if out == nil {
		out = []modelcontract.Feature{}
	}
	return out
}

func rulesOperations(capability modelcontract.ModelCapability, rules modelcap.Rules) []modelcontract.OperationElement {
	var shapes []modelcontract.ShapeID
	switch capability {
	case modelcontract.ModelCapabilityLlm:
		shapes = []modelcontract.ShapeID{modelcontract.ChatCompletions}
	case modelcontract.ModelCapabilityImage:
		shapes = []modelcontract.ShapeID{modelcontract.ImageGenerate}
		if rules.Image != nil && rules.Image.Edit {
			// nil = 旧数据，沿用「Edit 即 image.edit」的推断；
			// false = 只支持生成端点内的图生图（Ark），不能承诺 /images/edits。
			if rules.Image.EditShape == nil || *rules.Image.EditShape {
				shapes = append(shapes, modelcontract.ImageEdit)
			}
		}
	case modelcontract.ModelCapabilityVideo:
		shapes = []modelcontract.ShapeID{modelcontract.VideoSubmit}
	case modelcontract.ModelCapabilityTTS:
		shapes = []modelcontract.ShapeID{modelcontract.AudioSpeech}
	case modelcontract.ModelCapabilityMusic:
		// nil = 旧规则：历史上 music.generate 恒在，按可作曲解释。
		if rules.Music == nil || musicGenerateEnabled(rules.Music) {
			shapes = append(shapes, modelcontract.MusicGenerate)
		}
		if rules.Music != nil && rules.Music.Lyrics {
			shapes = append(shapes, modelcontract.LyricsGenerate)
		}
	}
	out := make([]modelcontract.OperationElement, 0, len(shapes))
	for _, shape := range shapes {
		out = append(out, modelcontract.OperationElement{Shape: shape})
	}
	return out
}

/* ------------------------------------------------------------------ *
 * capabilities
 * ------------------------------------------------------------------ */

// contractMaskField 计算模型契约展示的蒙版字段（恒非空，满足 schema）：
// 显式规则优先；否则当启用绑定的适配器唯一时取该适配器默认，混合或空 facts 取通用默认。
// 上游真实出站仍按候选 cand.AdapterID 逐个解析（见 relay_dispatch），此处仅作契约默认值。
func contractMaskField(explicit string, facts []BindingFacts) string {
	if strings.TrimSpace(explicit) != "" {
		return strings.TrimSpace(explicit)
	}
	common := ""
	for _, f := range facts {
		aid := strings.TrimSpace(f.AdapterID)
		if aid == "" {
			continue
		}
		if common == "" {
			common = aid
		} else if common != aid {
			return modelcap.DefaultImageMaskField
		}
	}
	return modelcap.ResolveImageMaskField("", common)
}

func contractCapabilities(capability modelcontract.ModelCapability, rules modelcap.Rules, features []modelcontract.Feature, facts []BindingFacts) modelcontract.Capabilities {
	caps := modelcontract.Capabilities{Features: features}
	if rules.ReferenceImages != nil {
		ref := &modelcontract.ReferenceImages{Max: rules.ReferenceImages.Max}
		ref.Min = rules.ReferenceImages.Min
		ref.Required = rules.ReferenceImages.Required
		caps.ReferenceImages = ref
	}
	if rules.ReferenceAudios != nil {
		v := rules.ReferenceAudios.Max
		caps.ReferenceAudios = &modelcontract.CapabilitiesReferenceAudios{Max: &v}
	}
	if rules.ReferenceVideos != nil {
		v := rules.ReferenceVideos.Max
		caps.ReferenceVideos = &modelcontract.CapabilitiesReferenceAudios{Max: &v}
	}
	switch capability {
	case modelcontract.ModelCapabilityImage:
		if rules.Image != nil {
			v := rules.Image.Async
			caps.Async = &v
			var editMask, editRegion *bool
			if rules.Image.EditMask != nil {
				v := rules.Image.Edit && *rules.Image.EditMask
				editMask = &v
			}
			if rules.Image.EditRegion != nil {
				v := rules.Image.Edit && *rules.Image.EditRegion
				editRegion = &v
			}
			caps.Image = &modelcontract.CapabilitiesImage{
				Edit:       rules.Image.Edit,
				EditMask:   editMask,
				EditRegion: editRegion,
				MaskField:  contractMaskField(rules.Image.MaskField, facts),
				Tiers:      optionsOf(rules.Image.Tiers),
				Aspects:    optionsOf(rules.Image.Aspects),
				Pixels:     rules.Image.Pixels,
				Counts:     append([]int64(nil), rules.Image.Counts...),
				Qualities:  optionsOf(rules.Image.Qualities),
			}
		}
	case modelcontract.ModelCapabilityVideo:
		if rules.Video != nil {
			groups := make([]modelcontract.DurationGroupElement, 0, len(rules.Video.DurationGroups))
			for _, group := range rules.Video.DurationGroups {
				groups = append(groups, modelcontract.DurationGroupElement{
					Durations:   append([]int64(nil), group.Durations...),
					Resolutions: lowerStrings(group.Resolutions),
					Modes:       append([]string(nil), group.Modes...),
					Aspects:     append([]string(nil), group.Aspects...),
				})
			}
			firstLast := rules.Video.FirstLastFrame
			caps.Video = &modelcontract.CapabilitiesVideo{
				Aspects:         optionsOf(rules.Video.Aspects),
				Resolutions:     lowerOptionsOf(rules.Video.Resolutions),
				DurationGroups:  groups,
				Audio:           rules.Video.Audio,
				FirstLastFrame:  &firstLast,
				ReferencePolicy: referencePolicyOf(rules.Video.ReferencePolicy),
			}
		}
	case modelcontract.ModelCapabilityLlm:
		if rules.LLM != nil {
			llm := &modelcontract.CapabilitiesLlm{MaxOutput: rules.LLM.MaxOutput}
			if rules.LLM.Inputs != nil {
				llm.Inputs = &modelcontract.Inputs{
					Image: boolPtr(rules.LLM.Inputs.Image),
					Audio: boolPtr(rules.LLM.Inputs.Audio),
					Video: boolPtr(rules.LLM.Inputs.Video),
				}
			}
			if r := rules.LLM.Reasoning; r != nil && len(r.Levels) > 0 {
				levels := make([]modelcontract.ReasoningLevel, 0, len(r.Levels))
				for _, level := range r.Levels {
					levels = append(levels, modelcontract.ReasoningLevel(level))
				}
				allow := r.AllowOff
				llm.Reasoning = &modelcontract.Reasoning{
					Levels:   levels,
					Default:  modelcontract.ReasoningLevel(r.Default),
					AllowOff: &allow,
				}
			}
			caps.Llm = llm
		}
	case modelcontract.ModelCapabilityTTS:
		if rules.TTS != nil {
			tts := &modelcontract.TTS{
				Voices:       optionsOf(rules.TTS.Voices),
				Formats:      optionsOf(rules.TTS.Formats),
				EmotionModes: optionsOf(rules.TTS.EmotionModes),
			}
			if rules.TTS.SpeedRange != nil {
				tts.SpeedRange = &modelcontract.SpeedRange{Min: rules.TTS.SpeedRange.Min, Max: rules.TTS.SpeedRange.Max}
			}
			caps.TTS = tts
		}
	case modelcontract.ModelCapabilityMusic:
		if rules.Music != nil {
			generate := musicGenerateEnabled(rules.Music)
			caps.Music = &modelcontract.CapabilitiesMusic{
				Lyrics:       boolPtr(rules.Music.Lyrics),
				CustomMode:   boolPtr(generate && rules.Music.CustomMode),
				Instrumental: boolPtr(generate && rules.Music.Instrumental),
			}
		}
	}
	return caps
}

func optionsOf(options []modelcap.Option) []modelcontract.AspectElement {
	out := make([]modelcontract.AspectElement, 0, len(options))
	for _, option := range options {
		if !option.On() || option.Value == "" {
			continue
		}
		item := modelcontract.AspectElement{Value: option.Value}
		if option.Label != "" {
			label := option.Label
			item.Label = &label
		}
		out = append(out, item)
	}
	return out
}

// lowerOptionsOf 输出小写归一后的选项（分辨率档位统一写法，避免 480P/480p 混用）。
func lowerOptionsOf(options []modelcap.Option) []modelcontract.AspectElement {
	out := make([]modelcontract.AspectElement, 0, len(options))
	for _, option := range options {
		if !option.On() || option.Value == "" {
			continue
		}
		value := strings.ToLower(strings.TrimSpace(option.Value))
		item := modelcontract.AspectElement{Value: value}
		if option.Label != "" {
			label := option.Label
			item.Label = &label
		}
		out = append(out, item)
	}
	return out
}

func lowerStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if trimmed := strings.ToLower(strings.TrimSpace(v)); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func referencePolicyOf(p *modelcap.VideoReferencePolicy) *modelcontract.ReferencePolicy {
	if p == nil {
		return nil
	}
	out := &modelcontract.ReferencePolicy{}
	if p.FirstLastFrame != nil {
		out.FirstLastFrame = &modelcontract.FirstLastFrame{
			ExcludesReferenceImages: optBool(p.FirstLastFrame.ExcludesReferenceImages),
			ExcludesReferenceAudios: optBool(p.FirstLastFrame.ExcludesReferenceAudios),
			ExcludesReferenceVideos: optBool(p.FirstLastFrame.ExcludesReferenceVideos),
		}
	}
	if p.ReferenceAudios != nil {
		out.ReferenceAudios = &modelcontract.ReferencePolicyReferenceAudios{
			RequiresImages: optBool(p.ReferenceAudios.RequiresImages),
		}
	}
	if p.ReferenceVideos != nil {
		out.ReferenceVideos = &modelcontract.ReferencePolicyReferenceAudios{
			RequiresImages: optBool(p.ReferenceVideos.RequiresImages),
		}
	}
	return out
}

func optBool(v bool) *bool {
	if !v {
		return nil
	}
	return &v
}

func dropFeature(features []modelcontract.Feature, target modelcontract.Feature) []modelcontract.Feature {
	out := features[:0]
	for _, f := range features {
		if f != target {
			out = append(out, f)
		}
	}
	return out
}
