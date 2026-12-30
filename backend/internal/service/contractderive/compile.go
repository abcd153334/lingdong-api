package contractderive

import (
	"fmt"
	"strings"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/modelfield"
	"lingdong-api/internal/relay"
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
	issues = append(issues, validateReasoningBudget(rules, m)...)
	issues = append(issues, validateVoiceAdapter(capability, rules, facts)...)

	features := rulesFeatures(capability, rules)
	operations := rulesOperations(capability, rules)
	caps := contractCapabilities(capability, rules, features)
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

// validateVoiceAdapter 校验音色能力与绑定适配器的匹配：
// 已启用音色设计/复刻且存在启用绑定时，至少一条绑定的适配器须实现 VoiceAdapter。
// facts 为空（尚未绑定渠道）时不拦截，允许先配置能力再绑定。
func validateVoiceAdapter(capability modelcontract.ModelCapability, rules modelcap.Rules, facts []BindingFacts) []contract.Issue {
	if capability != modelcontract.ModelCapabilityTTS || rules.TTS == nil || len(facts) == 0 {
		return nil
	}
	needVoice := (rules.TTS.VoiceDesign != nil && rules.TTS.VoiceDesign.Enabled) ||
		(rules.TTS.VoiceClone != nil && rules.TTS.VoiceClone.Enabled)
	if !needVoice {
		return nil
	}
	for _, fact := range facts {
		if _, ok := relay.GetVoiceAdapter(fact.AdapterID); ok {
			return nil
		}
	}
	return []contract.Issue{{
		Path: "rules.tts.voiceDesign", Code: "voice_adapter_missing",
		Message: "已启用音色设计/复刻，但当前启用绑定的适配器不支持音色资源接口",
	}}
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
	case modelcontract.ModelCapabilityAudioCaption:
		// 音频标注没有独立 feature：能力由 capabilities.audioCaption 与 operations 表达。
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
		if rules.TTS != nil {
			if rules.TTS.VoiceDesign != nil && rules.TTS.VoiceDesign.Enabled {
				shapes = append(shapes, modelcontract.AudioVoiceDesign)
			}
			if rules.TTS.VoiceClone != nil && rules.TTS.VoiceClone.Enabled {
				shapes = append(shapes, modelcontract.AudioVoiceClone)
			}
		}
	case modelcontract.ModelCapabilityASR:
		shapes = []modelcontract.ShapeID{modelcontract.AudioTranscriptions}
		if rules.ASR != nil && rules.ASR.Translate {
			shapes = append(shapes, modelcontract.AudioTranslations)
		}
	case modelcontract.ModelCapabilityAudioCaption:
		shapes = []modelcontract.ShapeID{modelcontract.AudioCaptions}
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

func contractCapabilities(capability modelcontract.ModelCapability, rules modelcap.Rules, features []modelcontract.Feature) modelcontract.Capabilities {
	caps := modelcontract.Capabilities{Features: features}
	if rules.ReferenceImages != nil {
		ref := &modelcontract.ReferenceImages{Max: rules.ReferenceImages.Max}
		ref.Min = rules.ReferenceImages.Min
		ref.Required = rules.ReferenceImages.Required
		caps.ReferenceImages = ref
	}
	if rules.ReferenceAudios != nil {
		v := rules.ReferenceAudios.Max
		caps.ReferenceAudios = &modelcontract.CapabilitiesReferenceAudios{
			Max:             &v,
			MinSeconds:      rules.ReferenceAudios.MinSeconds,
			MaxSeconds:      rules.ReferenceAudios.MaxSeconds,
			MaxTotalSeconds: rules.ReferenceAudios.MaxTotalSeconds,
		}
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
			var editRegion *bool
			if rules.Image.EditRegion != nil {
				v := rules.Image.Edit && *rules.Image.EditRegion
				editRegion = &v
			}
			caps.Image = &modelcontract.CapabilitiesImage{
				Edit:       rules.Image.Edit,
				EditRegion: editRegion,
				MaskField:  modelcap.NormalizeImageMaskField(rules.Image.MaskField),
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
				Voices:       voiceOptionsOf(rules.TTS.Voices),
				Formats:      optionsOf(rules.TTS.Formats),
				SampleRates:  optionsOf(rules.TTS.SampleRates),
				EmotionModes: optionsOf(rules.TTS.EmotionModes),
				Languages:    optionsOf(rules.TTS.Languages),
			}
			if rules.TTS.SpeedRange != nil {
				tts.SpeedRange = &modelcontract.PitchRange{Min: rules.TTS.SpeedRange.Min, Max: rules.TTS.SpeedRange.Max}
			}
			if rules.TTS.PitchRange != nil {
				tts.PitchRange = &modelcontract.PitchRange{Min: rules.TTS.PitchRange.Min, Max: rules.TTS.PitchRange.Max}
			}
			if rules.TTS.VolumeRange != nil {
				tts.VolumeRange = &modelcontract.PitchRange{Min: rules.TTS.VolumeRange.Min, Max: rules.TTS.VolumeRange.Max}
			}
			if rules.TTS.Instruction {
				tts.Instruction = boolPtr(true)
			}
			if rules.TTS.InstructionMaxChars > 0 {
				v := int64(rules.TTS.InstructionMaxChars)
				tts.InstructionMaxChars = &v
			}
			if rules.TTS.Ssml {
				tts.Ssml = boolPtr(true)
			}
			if d := rules.TTS.VoiceDesign; d != nil && d.Enabled {
				vd := &modelcontract.VoiceDesign{
					Enabled:        true,
					Languages:      optionsOf(d.Languages),
					PreviewFormats: optionsOf(d.PreviewFormats),
					SampleRates:    optionsOf(d.SampleRates),
				}
				if d.MaxPromptChars > 0 {
					v := int64(d.MaxPromptChars)
					vd.MaxPromptChars = &v
				}
				if d.MinPreviewChars > 0 {
					v := int64(d.MinPreviewChars)
					vd.MinPreviewChars = &v
				}
				if d.MaxPreviewChars > 0 {
					v := int64(d.MaxPreviewChars)
					vd.MaxPreviewChars = &v
				}
				tts.VoiceDesign = vd
			}
			if c := rules.TTS.VoiceClone; c != nil && c.Enabled {
				vc := &modelcontract.VoiceClone{
					Enabled:      true,
					AudioFormats: optionsOf(c.AudioFormats),
					Languages:    optionsOf(c.Languages),
				}
				if c.MinAudioSeconds > 0 {
					v := c.MinAudioSeconds
					vc.MinAudioSeconds = &v
				}
				if c.MaxAudioSeconds > 0 {
					v := c.MaxAudioSeconds
					vc.MaxAudioSeconds = &v
				}
				if c.MaxAudioBytes > 0 {
					v := c.MaxAudioBytes
					vc.MaxAudioBytes = &v
				}
				if c.EnablePreprocess {
					vc.EnablePreprocess = boolPtr(true)
				}
				if c.EnableVolumeNormalization {
					vc.EnableVolumeNormalization = boolPtr(true)
				}
				if c.Update {
					vc.Update = boolPtr(true)
				}
				tts.VoiceClone = vc
			}
			caps.TTS = tts
		}
	case modelcontract.ModelCapabilityASR:
		if rules.ASR != nil {
			asr := &modelcontract.ASR{
				Languages:              optionsOf(rules.ASR.Languages),
				Formats:                optionsOf(rules.ASR.Formats),
				ResponseFormats:        optionsOf(rules.ASR.ResponseFormats),
				TimestampGranularities: optionsOf(rules.ASR.TimestampGranularities),
			}
			if rules.ASR.MaxAudioSeconds > 0 {
				v := rules.ASR.MaxAudioSeconds
				asr.MaxAudioSeconds = &v
			}
			if rules.ASR.MaxFileBytes > 0 {
				v := rules.ASR.MaxFileBytes
				asr.MaxFileBytes = &v
			}
			// 显式写出布尔值：契约需自包含区分“明确不支持”与“未声明能力”。
			asr.SpeakerDiarization = boolPtr(rules.ASR.SpeakerDiarization)
			if rules.ASR.Vocabulary {
				asr.Vocabulary = boolPtr(true)
			}
			if rules.ASR.KeepDialect {
				asr.KeepDialect = boolPtr(true)
			}
			if rules.ASR.Translate {
				asr.Translate = boolPtr(true)
			}
			if rules.ASR.MaxLanguageHints > 0 {
				v := int64(rules.ASR.MaxLanguageHints)
				asr.MaxLanguageHints = &v
			}
			if rules.ASR.AudioURL {
				asr.AudioURL = boolPtr(true)
			}
			caps.ASR = asr
		}
	case modelcontract.ModelCapabilityAudioCaption:
		if rules.AudioCaption != nil {
			ac := &modelcontract.AudioCaption{
				Formats:   optionsOf(rules.AudioCaption.Formats),
				Languages: optionsOf(rules.AudioCaption.Languages),
			}
			if rules.AudioCaption.MaxAudioSeconds > 0 {
				v := rules.AudioCaption.MaxAudioSeconds
				ac.MaxAudioSeconds = &v
			}
			if rules.AudioCaption.MaxFileBytes > 0 {
				v := rules.AudioCaption.MaxFileBytes
				ac.MaxFileBytes = &v
			}
			ac.Async = boolPtr(rules.AudioCaption.Async)
			ac.AudioSeparation = boolPtr(rules.AudioCaption.AudioSeparation)
			if rules.AudioCaption.MaxSpeakers > 0 {
				v := int64(rules.AudioCaption.MaxSpeakers)
				ac.MaxSpeakers = &v
			}
			if rules.AudioCaption.MaxLanguageHints > 0 {
				v := int64(rules.AudioCaption.MaxLanguageHints)
				ac.MaxLanguageHints = &v
			}
			ac.AudioURL = boolPtr(rules.AudioCaption.AudioURL)
			caps.AudioCaption = ac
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

// voiceOptionsOf 投影 TTS 音色（过滤停用项）；契约不输出 enabled，停用项直接不下发。
func voiceOptionsOf(options []modelcap.VoiceOption) []modelcontract.VoiceElement {
	out := make([]modelcontract.VoiceElement, 0, len(options))
	for _, option := range options {
		if !option.On() || option.Value == "" {
			continue
		}
		item := modelcontract.VoiceElement{Value: option.Value}
		if option.Label != "" {
			label := option.Label
			item.Label = &label
		}
		if option.Description != "" {
			description := option.Description
			item.Description = &description
		}
		if option.Gender != "" {
			gender := modelcontract.Gender(option.Gender)
			item.Gender = &gender
		}
		if option.Age > 0 {
			age := int64(option.Age)
			item.Age = &age
		}
		if len(option.Traits) > 0 {
			item.Traits = append([]string(nil), option.Traits...)
		}
		if len(option.Scenes) > 0 {
			item.Scenes = append([]string(nil), option.Scenes...)
		}
		if len(option.Languages) > 0 {
			item.Languages = optionsOf(option.Languages)
		}
		if option.Source != "" {
			source := modelcontract.Source(option.Source)
			item.Source = &source
		}
		if option.Category != "" {
			category := option.Category
			item.Category = &category
		}
		if option.Features != nil {
			item.Features = &modelcontract.Features{
				Ssml:        boolPtr(option.Features.Ssml),
				Instruction: boolPtr(option.Features.Instruction),
				Timestamp:   boolPtr(option.Features.Timestamp),
			}
		}
		if len(option.Previews) > 0 {
			previews := make([]modelcontract.Preview, 0, len(option.Previews))
			for _, preview := range option.Previews {
				entry := modelcontract.Preview{URL: preview.URL}
				if preview.Label != "" {
					label := preview.Label
					entry.Label = &label
				}
				previews = append(previews, entry)
			}
			item.Previews = previews
		}
		out = append(out, item)
	}
	return out
}

func optionsOf(options []modelcap.Option) []modelcontract.FormatElement {
	out := make([]modelcontract.FormatElement, 0, len(options))
	for _, option := range options {
		if !option.On() || option.Value == "" {
			continue
		}
		item := modelcontract.FormatElement{Value: option.Value}
		if option.Label != "" {
			label := option.Label
			item.Label = &label
		}
		out = append(out, item)
	}
	return out
}

// lowerOptionsOf 输出小写归一后的选项（分辨率档位统一写法，避免 480P/480p 混用）。
func lowerOptionsOf(options []modelcap.Option) []modelcontract.FormatElement {
	out := make([]modelcontract.FormatElement, 0, len(options))
	for _, option := range options {
		if !option.On() || option.Value == "" {
			continue
		}
		value := strings.ToLower(strings.TrimSpace(option.Value))
		item := modelcontract.FormatElement{Value: value}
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
