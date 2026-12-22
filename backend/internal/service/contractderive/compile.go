package contractderive

import (
	"encoding/json"
	"fmt"
	"sort"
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
			caps.Image = &modelcontract.CapabilitiesImage{
				Edit:      rules.Image.Edit,
				Tiers:     optionsOf(rules.Image.Tiers),
				Aspects:   optionsOf(rules.Image.Aspects),
				Pixels:    rules.Image.Pixels,
				Counts:    append([]int64(nil), rules.Image.Counts...),
				Qualities: optionsOf(rules.Image.Qualities),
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

/* ------------------------------------------------------------------ *
 * params
 * ------------------------------------------------------------------ */

func rulesParams(capability modelcontract.ModelCapability, rules modelcap.Rules, template modelfield.ModelTemplate, m model.Model) []modelcontract.ParamElement {
	params := baseParams(template)
	switch capability {
	case modelcontract.ModelCapabilityImage:
		return imageParams(params, rules)
	case modelcontract.ModelCapabilityVideo:
		return videoParams(params, rules)
	case modelcontract.ModelCapabilityLlm:
		return llmParams(params, rules, m)
	case modelcontract.ModelCapabilityTTS:
		return ttsParams(params, rules)
	case modelcontract.ModelCapabilityMusic:
		return musicParams(params, rules)
	}
	return params
}

func imageParams(params []modelcontract.ParamElement, rules modelcap.Rules) []modelcontract.ParamElement {
	params = dropParams(params, "aspect_ratio")
	if rules.Image == nil {
		return params
	}
	sizeOptions := imageSizeOptions(rules.Image)
	params = setOptions(params, "size", sizeOptions)
	params = setOptions(params, "n", intOptions(rules.Image.Counts))
	params = setOptions(params, "quality", optionElements(rules.Image.Qualities))
	params = dropParamsUnless(params, "image", rules.Image.Edit)
	return params
}

func imageSizeOptions(rules *modelcap.ImageRules) []modelcontract.OptionElement {
	out := make([]modelcontract.OptionElement, 0)
	for _, tier := range rules.Tiers {
		if !tier.On() {
			continue
		}
		for _, aspect := range rules.Aspects {
			if !aspect.On() {
				continue
			}
			value := strings.TrimSpace(rules.Pixels[tier.Value][aspect.Value])
			if value == "" {
				continue
			}
			v := value
			label := tier.Value + " · " + aspect.Value
			out = append(out, modelcontract.OptionElement{
				Value: &modelcontract.Value{String: &v},
				Label: &label,
			})
		}
	}
	return out
}

func videoParams(params []modelcontract.ParamElement, rules modelcap.Rules) []modelcontract.ParamElement {
	if rules.Video == nil {
		return params
	}
	durations := make([]int64, 0)
	seen := map[int64]bool{}
	for _, group := range rules.Video.DurationGroups {
		for _, value := range group.Durations {
			if value > 0 && !seen[value] {
				seen[value] = true
				durations = append(durations, value)
			}
		}
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	params = setOptions(params, "seconds", intOptions(durations))
	params = setOptions(params, "resolution", optionElementsLower(rules.Video.Resolutions))
	params = setOptions(params, "aspect_ratio", optionElements(rules.Video.Aspects))
	params = dropParamsUnless(params, "first_frame", refMax(rules.ReferenceImages) > 0 || rules.Video.FirstLastFrame)
	params = dropParamsUnless(params, "last_frame", rules.Video.FirstLastFrame)
	params = dropParamsUnless(params, "reference_images", refMax(rules.ReferenceImages) > 0)
	params = dropParamsUnless(params, "reference_audios", refCountMax(rules.ReferenceAudios) > 0)
	params = dropParamsUnless(params, "reference_videos", refCountMax(rules.ReferenceVideos) > 0)
	return params
}

func llmParams(params []modelcontract.ParamElement, rules modelcap.Rules, m model.Model) []modelcontract.ParamElement {
	maxOutput := int64(0)
	if rules.LLM != nil && rules.LLM.MaxOutput != nil {
		maxOutput = *rules.LLM.MaxOutput
	} else if m.MaxOutputTokens > 0 {
		maxOutput = int64(m.MaxOutputTokens)
	}
	if maxOutput > 0 {
		params = setDefault(params, "max_tokens", maxOutput)
	}
	if rules.LLM == nil || rules.LLM.Reasoning == nil || len(rules.LLM.Reasoning.Levels) == 0 {
		return dropParams(params, "reasoning_enabled", "reasoning_effort")
	}
	reasoning := rules.LLM.Reasoning
	if reasoning.AllowOff {
		params = setDefault(params, "reasoning_enabled", reasoning.DefaultEnabled)
	} else {
		// 不允许关闭时，调用方只选档位，不出现“思考开关”。
		params = dropParams(params, "reasoning_enabled")
	}
	params = setOptions(params, "reasoning_effort", levelOptions(reasoning.Levels, reasoning.Default))
	params = setDefault(params, "reasoning_effort", reasoning.Default)
	return params
}

func ttsParams(params []modelcontract.ParamElement, rules modelcap.Rules) []modelcontract.ParamElement {
	if rules.TTS == nil {
		return params
	}
	params = setOptions(params, "voice", optionElements(rules.TTS.Voices))
	params = setOptions(params, "format", optionElements(rules.TTS.Formats))
	if modes := optionElements(rules.TTS.EmotionModes); len(modes) > 0 {
		if findParam(params, "emotion") < 0 {
			order := float64(50)
			params = append(params, modelcontract.ParamElement{
				Key: "emotion", Label: "情绪方式", Type: modelcontract.ParamTypeString,
				Control: modelcontract.Chips, Target: modelcontract.Target{In: modelcontract.Body, Name: "emotion"},
				Order: &order,
			})
		}
		params = setOptions(params, "emotion", modes)
	}
	if rules.TTS.SpeedRange != nil {
		params = setRange(params, "speed", rules.TTS.SpeedRange.Min, rules.TTS.SpeedRange.Max)
	} else {
		params = dropParams(params, "speed")
	}
	return params
}

func musicParams(params []modelcontract.ParamElement, rules modelcap.Rules) []modelcontract.ParamElement {
	if rules.Music == nil {
		return dropParams(params, "lyrics", "instrumental", "custom_mode")
	}
	generate := musicGenerateEnabled(rules.Music)
	// 旧行兼容：generate 缺失时，历史上的 lyrics 同时承担“作曲可带歌词”语义。
	keepLyrics := generate && (rules.Music.CustomMode || (rules.Music.Generate == nil && rules.Music.Lyrics))
	params = dropParamsUnless(params, "lyrics", keepLyrics)
	params = dropParamsUnless(params, "instrumental", generate && rules.Music.Instrumental)
	params = dropParamsUnless(params, "custom_mode", generate && rules.Music.CustomMode)
	if !generate {
		// 不能作曲时，歌名/风格标签都没有落点。
		params = dropParams(params, "title", "tags")
	}
	return params
}

/* ------------------------------------------------------------------ *
 * limits
 * ------------------------------------------------------------------ */

func rulesLimits(m model.Model, rules modelcap.Rules) modelcontract.Limits {
	limits := modelcontract.Limits{}
	if m.MaxOutputTokens > 0 {
		v := int64(m.MaxOutputTokens)
		limits.MaxOutputTokens = &v
	}
	if rules.LLM != nil && rules.LLM.MaxOutput != nil {
		limits.MaxOutputTokens = rules.LLM.MaxOutput
	}
	if rules.Image != nil {
		maxN := int64(0)
		for _, n := range rules.Image.Counts {
			if n > maxN {
				maxN = n
			}
		}
		if maxN > 0 {
			limits.MaxImageCount = &maxN
		}
	}
	if rules.Video != nil {
		maxSeconds := int64(0)
		for _, group := range rules.Video.DurationGroups {
			for _, d := range group.Durations {
				if d > maxSeconds {
					maxSeconds = d
				}
			}
		}
		if maxSeconds > 0 {
			limits.MaxVideoSeconds = &maxSeconds
		}
	}
	if rules.ReferenceImages != nil {
		v := rules.ReferenceImages.Max
		limits.MaxRefImages = &v
	}
	if rules.ReferenceAudios != nil {
		v := rules.ReferenceAudios.Max
		limits.MaxRefAudios = &v
	}
	if rules.ReferenceVideos != nil {
		v := rules.ReferenceVideos.Max
		limits.MaxRefVideos = &v
	}
	return limits
}

/* ------------------------------------------------------------------ *
 * validation
 * ------------------------------------------------------------------ */

func validateRules(capability modelcontract.ModelCapability, rules modelcap.Rules) []contract.Issue {
	var issues []contract.Issue
	add := func(path, code, message string) {
		issues = append(issues, contract.Issue{Path: path, Code: code, Message: message})
	}
	switch capability {
	case modelcontract.ModelCapabilityImage:
		if rules.Image == nil {
			add("rules.image", "required", "图片模型必须配置能力规则")
			return issues
		}
		if len(modelcap.Values(rules.Image.Tiers)) == 0 {
			add("rules.image.tiers", "required", "至少配置一个档位")
		}
		if len(modelcap.Values(rules.Image.Aspects)) == 0 {
			add("rules.image.aspects", "required", "至少配置一个画幅")
		}
		if len(rules.Image.Counts) == 0 {
			add("rules.image.counts", "required", "至少配置一个张数")
		}
		for _, tier := range modelcap.Values(rules.Image.Tiers) {
			for _, aspect := range modelcap.Values(rules.Image.Aspects) {
				if strings.TrimSpace(rules.Image.Pixels[tier][aspect]) == "" {
					add("rules.image.pixels", "missing_cell", fmt.Sprintf("像素矩阵缺少 %s × %s", tier, aspect))
				}
			}
		}
		if rules.ReferenceImages != nil && rules.ReferenceImages.Min != nil &&
			*rules.ReferenceImages.Min > rules.ReferenceImages.Max {
			add("rules.referenceImages.min", "invalid", "参考图下限不能大于上限")
		}
	case modelcontract.ModelCapabilityVideo:
		if rules.Video == nil {
			add("rules.video", "required", "视频模型必须配置能力规则")
			return issues
		}
		declared := map[string]bool{}
		for _, option := range modelcap.Values(rules.Video.Resolutions) {
			declared[strings.ToLower(strings.TrimSpace(option))] = true
		}
		for i, group := range rules.Video.DurationGroups {
			if len(group.Durations) == 0 {
				add(fmt.Sprintf("rules.video.durationGroups[%d].durations", i), "required", "每组至少一个时长")
			}
			for _, resolution := range group.Resolutions {
				if !declared[strings.ToLower(strings.TrimSpace(resolution))] {
					add(fmt.Sprintf("rules.video.durationGroups[%d].resolutions", i), "unknown", "组里引用了未声明的分辨率 "+resolution)
				}
			}
		}
	case modelcontract.ModelCapabilityLlm:
		if rules.LLM != nil && rules.LLM.Reasoning != nil {
			r := rules.LLM.Reasoning
			if len(r.Levels) == 0 {
				add("rules.llm.reasoning.levels", "required", "思考开启时必须至少一个档位")
			}
			if r.Default != "" && !contains(r.Levels, r.Default) {
				add("rules.llm.reasoning.default", "invalid", "默认档位不在可选档位内")
			}
		}
	case modelcontract.ModelCapabilityMusic:
		if rules.Music != nil && !musicGenerateEnabled(rules.Music) && !rules.Music.Lyrics {
			add("rules.music.generate", "required", "音乐模型至少支持作曲或写词之一")
		}
	case modelcontract.ModelCapabilityTTS:
		if rules.TTS != nil && rules.TTS.SpeedRange != nil && rules.TTS.SpeedRange.Min >= rules.TTS.SpeedRange.Max {
			add("rules.tts.speedRange", "invalid", "语速下限必须小于上限")
		}
	}
	return issues
}

/* ------------------------------------------------------------------ *
 * param helpers
 * ------------------------------------------------------------------ */

func findParam(params []modelcontract.ParamElement, key string) int {
	for i := range params {
		if params[i].Key == key {
			return i
		}
	}
	return -1
}

func dropParams(params []modelcontract.ParamElement, keys ...string) []modelcontract.ParamElement {
	drop := make(map[string]bool, len(keys))
	for _, key := range keys {
		drop[key] = true
	}
	out := params[:0]
	for _, param := range params {
		if !drop[param.Key] {
			out = append(out, param)
		}
	}
	return out
}

func dropParamsUnless(params []modelcontract.ParamElement, key string, keep bool) []modelcontract.ParamElement {
	if keep {
		return params
	}
	return dropParams(params, key)
}

func setOptions(params []modelcontract.ParamElement, key string, options []modelcontract.OptionElement) []modelcontract.ParamElement {
	idx := findParam(params, key)
	if idx < 0 {
		return params
	}
	if len(options) == 0 {
		return append(params[:idx], params[idx+1:]...)
	}
	params[idx].Options = options
	params[idx].Default = optionValue(options[0].Value)
	return params
}

func setDefault(params []modelcontract.ParamElement, key string, value any) []modelcontract.ParamElement {
	idx := findParam(params, key)
	if idx >= 0 {
		params[idx].Default = value
	}
	return params
}

func setRange(params []modelcontract.ParamElement, key string, min, max float64) []modelcontract.ParamElement {
	idx := findParam(params, key)
	if idx >= 0 {
		params[idx].Min = &min
		params[idx].Max = &max
	}
	return params
}

func intOptions(values []int64) []modelcontract.OptionElement {
	out := make([]modelcontract.OptionElement, 0, len(values))
	for _, value := range values {
		v := float64(value)
		out = append(out, modelcontract.OptionElement{Value: &modelcontract.Value{Double: &v}})
	}
	return out
}

func optionElements(options []modelcap.Option) []modelcontract.OptionElement {
	out := make([]modelcontract.OptionElement, 0, len(options))
	for _, option := range options {
		if !option.On() || option.Value == "" {
			continue
		}
		v := option.Value
		item := modelcontract.OptionElement{Value: &modelcontract.Value{String: &v}}
		if option.Label != "" {
			label := option.Label
			item.Label = &label
		}
		out = append(out, item)
	}
	return out
}

func optionElementsLower(options []modelcap.Option) []modelcontract.OptionElement {
	out := make([]modelcontract.OptionElement, 0, len(options))
	for _, option := range options {
		if !option.On() || option.Value == "" {
			continue
		}
		v := strings.ToLower(strings.TrimSpace(option.Value))
		item := modelcontract.OptionElement{Value: &modelcontract.Value{String: &v}}
		if option.Label != "" {
			label := option.Label
			item.Label = &label
		}
		out = append(out, item)
	}
	return out
}

var levelLabels = map[string]string{
	"minimal": "极低", "low": "低", "medium": "中", "high": "高", "xhigh": "极高", "max": "最高",
}

func levelOptions(levels []string, defaultLevel string) []modelcontract.OptionElement {
	out := make([]modelcontract.OptionElement, 0, len(levels))
	for _, level := range levels {
		v := level
		label := levelLabels[level]
		if label == "" {
			label = level
		}
		out = append(out, modelcontract.OptionElement{Value: &modelcontract.Value{String: &v}, Label: &label})
	}
	return out
}

func optionValue(value *modelcontract.Value) any {
	if value == nil {
		return nil
	}
	if value.String != nil {
		return *value.String
	}
	if value.Double != nil {
		return *value.Double
	}
	if value.Bool != nil {
		return *value.Bool
	}
	return nil
}

func boolPtr(v bool) *bool { return &v }

func refMax(ref *modelcap.RefImages) int64 {
	if ref == nil {
		return 0
	}
	return ref.Max
}

func refCountMax(ref *modelcap.RefCount) int64 {
	if ref == nil {
		return 0
	}
	return ref.Max
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

/* ------------------------------------------------------------------ *
 * extra / spec params
 * ------------------------------------------------------------------ */

func extraParams(raw []byte) []modelcontract.ParamElement {
	if len(strings.TrimSpace(string(raw))) == 0 || string(strings.TrimSpace(string(raw))) == "null" {
		return nil
	}
	var out []modelcontract.ParamElement
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func specParams(capability modelcontract.ModelCapability, facts []BindingFacts, existing []modelcontract.ParamElement) []modelcontract.ParamElement {
	known := map[string]bool{}
	for _, param := range existing {
		known[param.Key] = true
	}
	var out []modelcontract.ParamElement
	for _, fact := range facts {
		for _, field := range fact.RequestFields {
			if known[field.Name] {
				continue
			}
			known[field.Name] = true
			paramType := "string"
			switch field.Type {
			case "number":
				paramType = "number"
			case "integer":
				paramType = "integer"
			case "boolean":
				paramType = "boolean"
			case "url":
				paramType = "string"
			}
			control := modelcontract.ControlText
			if paramType == "number" || paramType == "integer" {
				control = modelcontract.ControlNumber
			}
			if paramType == "boolean" {
				control = modelcontract.Switch
			}
			param := modelcontract.ParamElement{
				Key:     field.Name,
				Label:   field.Desc,
				Type:    modelcontract.ParamType(paramType),
				Control: control,
				Target:  modelcontract.Target{In: modelcontract.Body, Name: field.Name},
				Default: field.Default,
			}
			if param.Label == "" {
				param.Label = field.Name
			}
			if field.Type == "url" {
				// TTS 的参考音频是 audio_url；其余能力沿用既有的 image_url 约定。
				f := modelcontract.ImageURL
				if capability == modelcontract.ModelCapabilityTTS {
					f = modelcontract.AudioURL
				}
				param.Format = &f
			}
			if len(field.Enum) > 0 {
				param.Options = contractStringOptions(field.Enum)
			}
			if field.Required {
				required := true
				param.Required = &required
			}
			out = append(out, param)
		}
	}
	return out
}

func contractStringOptions(values []string) []modelcontract.OptionElement {
	out := make([]modelcontract.OptionElement, 0, len(values))
	for _, value := range values {
		v := value
		out = append(out, modelcontract.OptionElement{Value: &modelcontract.Value{String: &v}})
	}
	return out
}
