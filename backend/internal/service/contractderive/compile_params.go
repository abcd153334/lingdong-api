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
