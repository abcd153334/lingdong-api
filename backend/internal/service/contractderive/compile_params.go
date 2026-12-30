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

/* ------------------------------------------------------------------ *
 * params
 * ------------------------------------------------------------------ */

func rulesParams(capability modelcontract.ModelCapability, rules modelcap.Rules, template modelfield.ModelTemplate, m model.Model) []modelcontract.ParamElement {
	params := baseParams(template)
	switch capability {
	case modelcontract.ModelCapabilityImage:
		params = imageParams(params, rules)
	case modelcontract.ModelCapabilityVideo:
		params = videoParams(params, rules)
	case modelcontract.ModelCapabilityLlm:
		params = llmParams(params, rules, m)
	case modelcontract.ModelCapabilityTTS:
		params = ttsParams(params, rules)
	case modelcontract.ModelCapabilityASR:
		params = asrParams(params, rules)
	case modelcontract.ModelCapabilityAudioCaption:
		params = audioCaptionParams(params, rules)
	case modelcontract.ModelCapabilityMusic:
		params = musicParams(params, rules)
	}
	return filterParamsByOperations(params, rulesOperations(capability, rules))
}

// filterParamsByOperations 把参数声明的 appliesTo 收敛到模型实际声明的操作：
// 未声明的操作被剔除；若参数只属于未声明的操作则整体移除。
func filterParamsByOperations(params []modelcontract.ParamElement, ops []modelcontract.OperationElement) []modelcontract.ParamElement {
	allowed := make(map[modelcontract.ShapeID]bool, len(ops))
	for _, op := range ops {
		allowed[op.Shape] = true
	}
	out := make([]modelcontract.ParamElement, 0, len(params))
	for _, param := range params {
		if len(param.AppliesTo) == 0 {
			out = append(out, param)
			continue
		}
		kept := make([]modelcontract.ShapeID, 0, len(param.AppliesTo))
		for _, shape := range param.AppliesTo {
			if allowed[shape] {
				kept = append(kept, shape)
			}
		}
		if len(kept) == 0 {
			continue
		}
		param.AppliesTo = kept
		out = append(out, param)
	}
	return out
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

func effectiveLlmMaxOutput(rules modelcap.Rules, m model.Model) int64 {
	if rules.LLM != nil && rules.LLM.MaxOutput != nil {
		return *rules.LLM.MaxOutput
	}
	if m.MaxOutputTokens > 0 {
		return int64(m.MaxOutputTokens)
	}
	return 0
}

// validateReasoningBudget 校验注入字段里的 budget_tokens（如 Anthropic 手动预算）：
// 必须是正整数；模型最大输出已知时必须严格小于 max_tokens，避免上游 400。
func validateReasoningBudget(rules modelcap.Rules, m model.Model) []contract.Issue {
	if rules.LLM == nil || rules.LLM.Reasoning == nil {
		return nil
	}
	maxOutput := effectiveLlmMaxOutput(rules, m)
	var issues []contract.Issue
	for level, patch := range rules.LLM.Reasoning.Fields {
		for _, budget := range budgetTokensOf(patch) {
			path := fmt.Sprintf("rules.llm.reasoning.fields.%s.budget_tokens", level)
			if budget <= 0 {
				issues = append(issues, contract.Issue{
					Path: path, Code: "invalid", Message: "thinking.budget_tokens 必须是正整数",
				})
				continue
			}
			if maxOutput > 0 && budget >= maxOutput {
				issues = append(issues, contract.Issue{
					Path: path, Code: "invalid", Message: "thinking.budget_tokens 必须小于模型最大输出 max_tokens",
				})
			}
		}
	}
	return issues
}

func budgetTokensOf(value any) []int64 {
	var out []int64
	var walk func(any)
	walk = func(v any) {
		switch node := v.(type) {
		case map[string]any:
			for key, item := range node {
				if key == "budget_tokens" {
					if n, ok := numberToInt64(item); ok {
						out = append(out, n)
					} else {
						out = append(out, 0)
					}
				}
				walk(item)
			}
		case []any:
			for _, item := range node {
				walk(item)
			}
		}
	}
	walk(value)
	return out
}

func numberToInt64(value any) (int64, bool) {
	switch v := value.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		n := int64(v)
		return n, float64(n) == v
	default:
		return 0, false
	}
}

func llmParams(params []modelcontract.ParamElement, rules modelcap.Rules, m model.Model) []modelcontract.ParamElement {
	maxOutput := effectiveLlmMaxOutput(rules, m)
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
	params = setOptions(params, "reasoning_effort", levelOptions(reasoning.Levels))
	params = setDefault(params, "reasoning_effort", reasoning.Default)
	return params
}

func ttsParams(params []modelcontract.ParamElement, rules modelcap.Rules) []modelcontract.ParamElement {
	if rules.TTS == nil {
		return params
	}
	design := rules.TTS.VoiceDesign
	clone := rules.TTS.VoiceClone
	hasVoiceOps := (design != nil && design.Enabled) || (clone != nil && clone.Enabled)

	voices := voiceOptionElements(rules.TTS.Voices)
	if len(voices) == 0 && hasVoiceOps {
		// 仅自定义音色的模型仍需保留 voice 参数（下游可传平台音色 ID）。
	} else {
		params = setOptions(params, "voice", voices)
	}

	formatOptions := optionElements(rules.TTS.Formats)
	if design != nil && design.Enabled {
		formatOptions = mergeOptionElements(formatOptions, optionElements(design.PreviewFormats))
	}
	params = setOptions(params, "format", formatOptions)

	sampleRates := rules.TTS.SampleRates
	if design != nil && design.Enabled {
		sampleRates = mergeOptions(sampleRates, design.SampleRates)
	}
	params = setOptionList(params, "sample_rate", optionElements(sampleRates))

	languages := rules.TTS.Languages
	if design != nil && design.Enabled {
		languages = mergeOptions(languages, design.Languages)
	}
	if clone != nil && clone.Enabled {
		languages = mergeOptions(languages, clone.Languages)
	}
	params = setOptionList(params, "language", optionElements(languages))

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
	if rules.TTS.PitchRange != nil {
		params = setRange(params, "pitch", rules.TTS.PitchRange.Min, rules.TTS.PitchRange.Max)
	} else {
		params = dropParams(params, "pitch")
	}
	if rules.TTS.VolumeRange != nil {
		params = setRange(params, "volume", rules.TTS.VolumeRange.Min, rules.TTS.VolumeRange.Max)
	} else {
		params = dropParams(params, "volume")
	}
	params = dropParamsUnless(params, "instruction", rules.TTS.Instruction)
	if rules.TTS.Instruction && rules.TTS.InstructionMaxChars > 0 {
		if idx := findParam(params, "instruction"); idx >= 0 {
			v := int64(rules.TTS.InstructionMaxChars)
			params[idx].MaxLength = &v
		}
	}
	params = dropParamsUnless(params, "ssml", rules.TTS.Ssml)
	return params
}

func asrParams(params []modelcontract.ParamElement, rules modelcap.Rules) []modelcontract.ParamElement {
	if rules.ASR == nil {
		return params
	}
	params = setOptionList(params, "response_format", optionElements(rules.ASR.ResponseFormats))
	params = setOptionList(params, "language", optionElements(rules.ASR.Languages))
	params = setOptionList(params, "language_hints", optionElements(rules.ASR.Languages))
	if idx := findParam(params, "language_hints"); idx >= 0 && rules.ASR.MaxLanguageHints > 0 {
		v := int64(rules.ASR.MaxLanguageHints)
		params[idx].MaxItems = &v
	}
	params = setOptionList(params, "timestamp_granularities", optionElements(rules.ASR.TimestampGranularities))
	params = dropParamsUnless(params, "audio", rules.ASR.AudioURL)
	params = dropParamsUnless(params, "hotwords", rules.ASR.Vocabulary)
	params = dropParamsUnless(params, "vocabulary_id", rules.ASR.Vocabulary)
	params = dropParamsUnless(params, "keep_dialect", rules.ASR.KeepDialect)
	params = dropParamsUnless(params, "speaker_diarization", rules.ASR.SpeakerDiarization)
	return params
}

// audioCaptionParams 生成结构化音频标注端点参数（平台侧调用方可见字段）。
func audioCaptionParams(params []modelcontract.ParamElement, rules modelcap.Rules) []modelcontract.ParamElement {
	if rules.AudioCaption == nil {
		return params
	}
	orderOne := float64(10)
	channelDefault := []any{float64(0)}
	params = append(params, modelcontract.ParamElement{
		Key: "channel_id", Label: "声道列表", Type: modelcontract.Array, Control: modelcontract.ControlJSON,
		Default: channelDefault,
		Target:  modelcontract.Target{In: modelcontract.Body, Name: "channel_id"},
		Order:   &orderOne,
		Items:   &modelcontract.Items{Type: itemsTypePtr(modelcontract.ItemsTypeInteger)},
	})
	orderTwo := float64(20)
	defaultTrue := true
	params = append(params, modelcontract.ParamElement{
		Key: "captioner_enabled", Label: "启用音频标注", Type: modelcontract.ParamTypeBoolean,
		Control: modelcontract.Switch, Default: defaultTrue,
		Target: modelcontract.Target{In: modelcontract.Body, Name: "captioner_enabled"},
		Order:  &orderTwo,
	})
	if rules.AudioCaption.AudioSeparation {
		orderThree := float64(30)
		defaultFalse := false
		params = append(params, modelcontract.ParamElement{
			Key: "audio_separation_enabled", Label: "启用音轨分离", Type: modelcontract.ParamTypeBoolean,
			Control: modelcontract.Switch, Default: defaultFalse,
			Target: modelcontract.Target{In: modelcontract.Body, Name: "audio_separation_enabled"},
			Order:  &orderThree,
		})
		if rules.AudioCaption.MaxSpeakers > 0 {
			orderFour := float64(40)
			maxSpeakers := float64(rules.AudioCaption.MaxSpeakers)
			minOne := float64(1)
			params = append(params, modelcontract.ParamElement{
				Key: "audio_separation_max_spk", Label: "最大说话人数", Type: modelcontract.ParamTypeInteger,
				Control: modelcontract.ControlNumber, Min: &minOne, Max: &maxSpeakers,
				Target: modelcontract.Target{In: modelcontract.Body, Name: "audio_separation_max_spk"},
				Order:  &orderFour,
			})
		}
	}
	return params
}

func itemsTypePtr(v modelcontract.ItemsType) *modelcontract.ItemsType { return &v }

// mergeOptions 合并选项并按 value 去重（保持先出现的顺序）。
func mergeOptions(base, extra []modelcap.Option) []modelcap.Option {
	out := make([]modelcap.Option, 0, len(base)+len(extra))
	seen := make(map[string]bool, len(base)+len(extra))
	for _, option := range append(append([]modelcap.Option{}, base...), extra...) {
		if !option.On() || option.Value == "" || seen[option.Value] {
			continue
		}
		seen[option.Value] = true
		out = append(out, option)
	}
	return out
}

func mergeOptionElements(base, extra []modelcontract.OptionElement) []modelcontract.OptionElement {
	out := make([]modelcontract.OptionElement, 0, len(base)+len(extra))
	seen := make(map[string]bool, len(base)+len(extra))
	for _, option := range append(append([]modelcontract.OptionElement{}, base...), extra...) {
		key := fmt.Sprintf("%v", optionValue(option.Value))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, option)
	}
	return out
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
		if err := modelcap.ValidateImageMaskField(rules.Image.MaskField); err != nil {
			add("rules.image.maskField", "invalid", err.Error())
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
		if r := rules.ReferenceAudios; r != nil {
			if r.MinSeconds != nil && *r.MinSeconds < 0 {
				add("rules.referenceAudios.minSeconds", "invalid", "参考音频最短时长不能为负数")
			}
			if r.MaxSeconds != nil && *r.MaxSeconds < 0 {
				add("rules.referenceAudios.maxSeconds", "invalid", "参考音频最长时长不能为负数")
			}
			if r.MaxTotalSeconds != nil && *r.MaxTotalSeconds < 0 {
				add("rules.referenceAudios.maxTotalSeconds", "invalid", "参考音频总时长上限不能为负数")
			}
			if r.MinSeconds != nil && r.MaxSeconds != nil && *r.MinSeconds > *r.MaxSeconds {
				add("rules.referenceAudios.minSeconds", "invalid", "参考音频最短时长不能大于最长时长")
			}
			if r.MaxTotalSeconds != nil && r.MaxSeconds != nil && *r.MaxTotalSeconds < *r.MaxSeconds {
				add("rules.referenceAudios.maxTotalSeconds", "invalid", "参考音频总时长上限不能小于单段最长时长")
			}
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
			hasOnPrefix := r.MessagePrefix != nil && strings.TrimSpace(r.MessagePrefix.On) != ""
			for _, level := range r.Levels {
				if len(r.Fields[level]) == 0 && !hasOnPrefix {
					add("rules.llm.reasoning.fields."+level, "missing", "档位 "+level+" 缺少注入字段或消息前缀")
				}
			}
			hasOffPrefix := r.MessagePrefix != nil && strings.TrimSpace(r.MessagePrefix.Off) != ""
			if r.AllowOff && len(r.Fields["off"]) == 0 && !hasOffPrefix {
				add("rules.llm.reasoning.fields.off", "missing", "允许关闭但缺少关闭注入字段或消息前缀")
			}
		}
	case modelcontract.ModelCapabilityMusic:
		if rules.Music != nil && !musicGenerateEnabled(rules.Music) && !rules.Music.Lyrics {
			add("rules.music.generate", "required", "音乐模型至少支持作曲或写词之一")
		}
	case modelcontract.ModelCapabilityTTS:
		if rules.TTS != nil {
			ranges := []struct {
				path string
				rng  *modelcap.SpeedRange
			}{
				{"rules.tts.speedRange", rules.TTS.SpeedRange},
				{"rules.tts.pitchRange", rules.TTS.PitchRange},
				{"rules.tts.volumeRange", rules.TTS.VolumeRange},
			}
			for _, item := range ranges {
				if item.rng != nil && item.rng.Min >= item.rng.Max {
					add(item.path, "invalid", "区间下限必须小于上限")
				}
			}
			if d := rules.TTS.VoiceDesign; d != nil && d.Enabled {
				if d.MaxPromptChars <= 0 {
					add("rules.tts.voiceDesign.maxPromptChars", "required", "音色设计必须声明提示词长度上限")
				}
				if d.MinPreviewChars > d.MaxPreviewChars {
					add("rules.tts.voiceDesign.minPreviewChars", "invalid", "试听文本下限不能大于上限")
				}
			}
			if c := rules.TTS.VoiceClone; c != nil && c.Enabled && c.MinAudioSeconds > c.MaxAudioSeconds {
				add("rules.tts.voiceClone.minAudioSeconds", "invalid", "参考音频时长下限不能大于上限")
			}
			for _, problem := range modelcap.ValidateVoiceOptions(rules.TTS.Voices) {
				add("rules.tts.voices", "invalid", problem)
			}
		}
	case modelcontract.ModelCapabilityASR:
		if rules.ASR == nil {
			add("rules.asr", "required", "语音识别模型必须配置能力规则")
			return issues
		}
		formats := modelcap.Values(rules.ASR.ResponseFormats)
		if len(formats) == 0 {
			add("rules.asr.responseFormats", "required", "至少声明一种响应格式")
		} else if !contains(formats, "json") {
			add("rules.asr.responseFormats", "required", "响应格式必须包含 json")
		}
		if rules.ASR.MaxAudioSeconds < 0 {
			add("rules.asr.maxAudioSeconds", "invalid", "最大音频时长不能为负数")
		}
	case modelcontract.ModelCapabilityAudioCaption:
		if rules.AudioCaption == nil {
			add("rules.audioCaption", "required", "音频标注模型必须配置能力规则")
			return issues
		}
		if rules.AudioCaption.MaxAudioSeconds < 0 {
			add("rules.audioCaption.maxAudioSeconds", "invalid", "最大音频时长不能为负数")
		}
		if rules.AudioCaption.MaxFileBytes < 0 {
			add("rules.audioCaption.maxFileBytes", "invalid", "最大文件大小不能为负数")
		}
		if rules.AudioCaption.MaxSpeakers < 0 {
			add("rules.audioCaption.maxSpeakers", "invalid", "最大说话人数不能为负数")
		}
		if rules.AudioCaption.MaxLanguageHints < 0 {
			add("rules.audioCaption.maxLanguageHints", "invalid", "语种提示上限不能为负数")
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

// setOptionList 只设置选项，不改默认值；选项为空时移除该参数。
func setOptionList(params []modelcontract.ParamElement, key string, options []modelcontract.OptionElement) []modelcontract.ParamElement {
	idx := findParam(params, key)
	if idx < 0 {
		return params
	}
	if len(options) == 0 {
		return dropParams(params, key)
	}
	params[idx].Options = options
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

// voiceOptionElements 把 TTS 音色投影成 voice 参数的最小选项镜像（只带 value/label，元数据只在 capabilities 下发）。
func voiceOptionElements(options []modelcap.VoiceOption) []modelcontract.OptionElement {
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

func levelOptions(levels []string) []modelcontract.OptionElement {
	labels := modelfield.ReasoningLevelLabels()
	single := len(levels) == 1
	out := make([]modelcontract.OptionElement, 0, len(levels))
	for _, level := range levels {
		v := level
		label := labels[level]
		if single {
			label = "开启"
		}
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
			if capability == modelcontract.ModelCapabilityTTS {
				param.AppliesTo = []modelcontract.ShapeID{modelcontract.AudioSpeech}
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
