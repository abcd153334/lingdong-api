package contractderive

import (
	"sort"
	"strings"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelfield"
	"lingdong-api/internal/service/contract"
)

// NormalizeRuleKind 让 rules.Kind 始终与模型 modality 推导出的 capability 一致。
//
// models.modality 是唯一真相源；rules.kind 只是供管理台选择能力面板与 ApplyCaps 使用的投影字段。
// 历史配置可能缺失或写错 kind，读写边界统一经此归一，避免面板因 kind 为空而误判「模态不支持」。
func NormalizeRuleKind(m model.Model, rules modelcap.Rules) modelcap.Rules {
	if capability, ok := contract.CapabilityOf(m.Modality); ok {
		rules.Kind = string(capability)
	}
	return rules
}

// SuggestRules 给出“首次配置”的建议值。管理员可任意修改；保存后不再使用。
func SuggestRules(m model.Model, facts []BindingFacts) modelcap.Rules {
	capability, _ := contract.CapabilityOf(m.Modality)
	rules := modelcap.Rules{Mode: "sync"}
	template, _ := modelfield.Template(string(capability))

	switch capability {
	case "image":
		rules.Image = suggestImage(m, facts, template)
		if rules.Image != nil && rules.Image.Edit {
			rules.ReferenceImages = &modelcap.RefImages{Max: 1}
		}
	case "video":
		rules.Mode = "submit_poll"
		rules.Video = suggestVideo(m, facts, template)
		if hasAnyField(facts, "image", "images", "reference_images", "first_frame") {
			rules.ReferenceImages = &modelcap.RefImages{Max: 1}
		}
		if hasAnyField(facts, "reference_audios", "reference_audio", "audio") {
			rules.ReferenceAudios = &modelcap.RefCount{Max: 1}
		}
		if hasAnyField(facts, "reference_videos", "reference_video", "video") {
			rules.ReferenceVideos = &modelcap.RefCount{Max: 1}
		}
	case "music":
		rules.Mode = "submit_poll"
		rules.Music = suggestMusic(facts)
	case "tts":
		rules.TTS = suggestTts(facts, template)
	case "asr":
		rules.ASR = suggestAsr(facts, template)
	case "audioCaption":
		rules.AudioCaption = suggestAudioCaption(template)
	case "llm":
		rules.LLM = suggestLlm(m, facts)
	}
	return NormalizeLanguageLabels(NormalizeRuleKind(m, rules))
}

// ApplyCaps 把种子期声明的 apidoc.Cap 覆盖到规则上。
//
// 只在出厂种子 / 一次性校正使用；运行时唯一真相源仍是 model_capabilities.rules。
// 必须**显式覆盖** Group/Layer，不能与 SuggestRules 的 counts>1 推断做 OR：
// 5.0 pro/flash 的 max_n=17 会让 counts>1，但它们只出单图，不是组图模型。
func ApplyCaps(rules modelcap.Rules, caps []apidoc.Cap) modelcap.Rules {
	switch rules.Kind {
	case "image":
		if rules.Image == nil {
			return rules
		}
		hasGroup := apidoc.HasCap(caps, apidoc.CapImageGroup)
		hasLayer := apidoc.HasCap(caps, apidoc.CapImageLayer)
		// Edit 也必须按 Caps 覆盖：出厂渠道是停用的，Collect 拿不到绑定事实，
		// SuggestRules 会得到 edit=false；而 Caps 明确声明了 I2I。
		rules.Image.Edit = apidoc.HasCap(caps, apidoc.CapI2I)
		// Ark 的图生图走 /images/generations 的 image 字段，没有独立的
		// multipart /images/edits；显式关掉 image.edit，避免契约承诺没人能用的端点。
		noEditShape := false
		rules.Image.EditShape = &noEditShape
		rules.Image.Group = hasGroup
		rules.Image.Layer = hasLayer
		rules.Image.Stream = apidoc.HasCap(caps, apidoc.CapImageStream)
		rules.Image.Search = apidoc.HasCap(caps, apidoc.CapImageSearch)
		rules.Image.Native = apidoc.HasCap(caps, apidoc.CapImageNative)
		if hasLayer && !hasGroup {
			// 图层拆分只出单图：counts 必须是 [1]，否则契约仍会带 image_group。
			rules.Image.Counts = []int64{1}
		}
	case "music":
		if rules.Music == nil || len(caps) == 0 {
			return rules
		}
		generate := apidoc.HasCap(caps, apidoc.CapMusic)
		rules.Music.Generate = &generate
		rules.Music.Lyrics = apidoc.HasCap(caps, apidoc.CapLyrics)
		if !generate {
			rules.Music.CustomMode = false
			rules.Music.Instrumental = false
		}
	case "video":
		if rules.Video == nil {
			return rules
		}
		// 出厂渠道停用时 facts 为空，FirstLast/Audio 会被 SuggestRules 判成 false；
		// 必须按 Caps 补回来，否则契约 features 与真实能力不符。
		rules.Video.FirstLastFrame = apidoc.HasCap(caps, apidoc.CapFirstLast)
		rules.Video.Audio = apidoc.HasCap(caps, apidoc.CapVideoAudio)
		rules.Video.Native = apidoc.HasCap(caps, apidoc.CapVideoNative)
	}
	return rules
}

func suggestImage(m model.Model, facts []BindingFacts, template modelfield.ModelTemplate) *modelcap.ImageRules {
	tiers := sortedKeys(m.SpecPrices.TierPrice)
	if len(tiers) == 0 && m.SpecPrices.ResolutionFixed != "" {
		tiers = []string{m.SpecPrices.ResolutionFixed}
	}
	if len(tiers) == 0 {
		// 按次计费的图片模型没有档位价目：给一个可编辑的起点，避免矩阵为空。
		tiers = []string{"1K"}
	}
	// 契约 size 的默认值取首个档位；官方默认档由 resolution_fixed 声明。
	// 字典序会把 1.5K 排在 1K 前，必须显式把默认档提到首位。
	if fixed := strings.TrimSpace(m.SpecPrices.ResolutionFixed); fixed != "" {
		if idx := indexFold(tiers, fixed); idx > 0 {
			/* 不能原地 append 旋转：tiers[:idx] 与 tiers[idx+1:] 共用底层数组，
			 * 先写坏第 idx 位再拼前缀会得到 "2K,1K,2K" 这类重复档位，
			 * 契约随即因「选项值重复」编译失败（模型没有契约 = 云端不可用）。 */
			reordered := make([]string, 0, len(tiers))
			reordered = append(reordered, tiers[idx])
			reordered = append(reordered, tiers[:idx]...)
			reordered = append(reordered, tiers[idx+1:]...)
			tiers = reordered
		}
	}
	aspectValues := append([]string(nil), template.OptionDefaults.Aspects...)
	counts := suggestCounts(m, template)
	edit := hasAnyCap(facts, "edit_image") || hasAnyField(facts, "image", "images", "reference_images")
	rules := &modelcap.ImageRules{
		Edit:  edit,
		Async: asyncAll(facts, "images/generations"),
		// 兼容旧推断：counts>1 视为组图；ApplyCaps 会在种子期用 Caps 显式覆盖。
		Group:   len(counts) > 1,
		Tiers:   suggestStringOptions(tiers),
		Aspects: suggestStringOptions(aspectValues),
		Pixels:  suggestPixels(tiers, aspectValues),
		Counts:  counts,
	}
	return rules
}

func indexFold(values []string, target string) int {
	for i, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), target) {
			return i
		}
	}
	return -1
}

func suggestCounts(m model.Model, template modelfield.ModelTemplate) []int64 {
	max := int64(0)
	if m.SpecPrices.MaxN != nil {
		max = *m.SpecPrices.MaxN
	}
	if max <= 0 {
		max = 1
	}
	out := make([]int64, 0, len(template.OptionDefaults.Counts))
	for _, n := range template.OptionDefaults.Counts {
		if n >= 1 && n <= max {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		out = append(out, 1)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func suggestPixels(tiers, aspects []string) map[string]map[string]string {
	out := make(map[string]map[string]string, len(tiers))
	for _, tier := range tiers {
		row := make(map[string]string, len(aspects))
		for _, aspect := range aspects {
			if px := apidoc.PixelForTierAspect(tier, aspect); px != "" {
				row[aspect] = px
			}
		}
		/* 整档都推不出来就不写入空行：缺格由契约校验报告，不能伪造矩阵 */
		if len(row) > 0 {
			out[tier] = row
		}
	}
	return out
}

func suggestVideo(m model.Model, facts []BindingFacts, template modelfield.ModelTemplate) *modelcap.VideoRules {
	resolutions := sortedKeys(m.SpecPrices.SecondPrice)
	aspects := append([]string(nil), template.OptionDefaults.Aspects...)
	maxSeconds := int64(0)
	if m.SpecPrices.MaxSeconds != nil {
		maxSeconds = *m.SpecPrices.MaxSeconds
	}
	durations := make([]int64, 0, len(template.OptionDefaults.Durations))
	for _, d := range template.OptionDefaults.Durations {
		seconds := int64(d)
		if seconds <= 0 || (maxSeconds > 0 && seconds > maxSeconds) {
			continue
		}
		durations = append(durations, seconds)
	}
	groups := []modelcap.DurationGroup{}
	if len(durations) > 0 {
		groups = append(groups, modelcap.DurationGroup{Durations: durations, Resolutions: resolutions})
	}
	rules := &modelcap.VideoRules{
		Aspects:        suggestStringOptions(aspects),
		Resolutions:    suggestStringOptions(resolutions),
		DurationGroups: groups,
		Audio:          hasAnyField(facts, "audio", "generate_audio", "with_audio"),
		FirstLastFrame: hasAnyField(facts, "first_frame") && hasAnyField(facts, "last_frame"),
	}
	return rules
}

func suggestTts(facts []BindingFacts, template modelfield.ModelTemplate) *modelcap.TtsRules {
	voices := fieldEnum(facts, "voice")
	formats := append([]string(nil), template.OptionDefaults.Formats...)
	if declared := fieldEnum(facts, "response_format", "format"); len(declared) > 0 {
		formats = intersectStrings(formats, declared)
	}
	rules := &modelcap.TtsRules{
		Voices:  suggestVoiceOptions(voices),
		Formats: suggestStringOptions(formats),
	}
	if template.OptionDefaults.SpeedRange != nil {
		rules.SpeedRange = &modelcap.SpeedRange{
			Min: template.OptionDefaults.SpeedRange.Min,
			Max: template.OptionDefaults.SpeedRange.Max,
		}
	}
	if modes := fieldEnum(facts, "emotion"); len(modes) > 0 {
		rules.EmotionModes = suggestStringOptions(modes)
	}
	return rules
}

func suggestAsr(facts []BindingFacts, template modelfield.ModelTemplate) *modelcap.AsrRules {
	formats := append([]string(nil), template.OptionDefaults.ResponseFormats...)
	if len(formats) == 0 {
		formats = []string{"json"}
	}
	if declared := fieldEnum(facts, "response_format"); len(declared) > 0 {
		formats = intersectStrings(formats, declared)
		if len(formats) == 0 {
			formats = []string{"json"}
		}
	}
	return &modelcap.AsrRules{
		Languages:       suggestStringOptions(fieldEnum(facts, "language")),
		Formats:         suggestStringOptions(template.OptionDefaults.Formats),
		ResponseFormats: suggestStringOptions(formats),
	}
}

func suggestAudioCaption(template modelfield.ModelTemplate) *modelcap.AudioCaptionRules {
	formats := append([]string(nil), template.OptionDefaults.Formats...)
	if len(formats) == 0 {
		formats = []string{"mp3", "wav", "m4a", "aac", "ogg", "flac", "webm", "mp4"}
	}
	return &modelcap.AudioCaptionRules{
		Formats:  suggestStringOptions(formats),
		Async:    true,
		AudioURL: true,
	}
}

func suggestLlm(m model.Model, facts []BindingFacts) *modelcap.LlmRules {
	adapterID := ""
	if len(facts) > 0 {
		adapterID = facts[0].AdapterID
	}
	rules := &modelcap.LlmRules{}
	if m.MaxOutputTokens > 0 {
		v := int64(m.MaxOutputTokens)
		rules.MaxOutput = &v
	}
	rules.Reasoning = suggestReasoning(m, adapterID)
	return rules
}

func suggestMusic(facts []BindingFacts) *modelcap.MusicRules {
	// 适配器事实只能说明“这个渠道承接了哪些异步端点”，不能说明某条模型
	// 具体是哪一种角色；这里给出可编辑起点，出厂预设再用 Caps 精确覆盖。
	generate := len(facts) == 0
	lyrics := false
	sawEndpoint := false
	for _, fact := range facts {
		for _, endpoint := range fact.AsyncEndpoints {
			switch endpoint {
			case "audio/music/generations":
				generate, sawEndpoint = true, true
			case "audio/lyrics":
				lyrics, sawEndpoint = true, true
			}
		}
		for _, cap := range fact.Caps {
			switch cap {
			case "music":
				generate = true
			case "lyrics":
				lyrics = true
			}
		}
	}
	if len(facts) > 0 && !sawEndpoint && !generate && !lyrics {
		// 适配器没有声明异步端点时仍按 music 模态给出作曲起点，避免空规则无法保存。
		generate = true
	}
	return &modelcap.MusicRules{
		Generate:     &generate,
		Lyrics:       lyrics,
		CustomMode:   generate,
		Instrumental: generate,
	}
}

/* ------------------------------ helpers ------------------------------ */

func suggestVoiceOptions(values []string) []modelcap.VoiceOption {
	out := make([]modelcap.VoiceOption, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, modelcap.VoiceOption{Value: value})
		}
	}
	return out
}

func suggestStringOptions(values []string) []modelcap.Option {
	out := make([]modelcap.Option, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, modelcap.Option{Value: value})
		}
	}
	return out
}

func hasAnyCap(facts []BindingFacts, names ...string) bool {
	for _, fact := range facts {
		for _, cap := range fact.Caps {
			for _, name := range names {
				if strings.EqualFold(cap, name) {
					return true
				}
			}
		}
	}
	return false
}

func hasAnyField(facts []BindingFacts, names ...string) bool {
	for _, fact := range facts {
		for _, field := range fact.RequestFields {
			for _, name := range names {
				if field.Name == name {
					return true
				}
			}
		}
	}
	return false
}

func fieldEnum(facts []BindingFacts, names ...string) []string {
	var out []string
	for i, fact := range facts {
		var values []string
		for _, field := range fact.RequestFields {
			for _, name := range names {
				if field.Name == name && len(field.Enum) > 0 {
					values = append(values, field.Enum...)
				}
			}
		}
		values = dedupeStrings(values)
		if len(values) == 0 {
			return nil
		}
		if i == 0 {
			out = values
			continue
		}
		out = intersectStrings(out, values)
	}
	return out
}

func asyncAll(facts []BindingFacts, endpoint string) bool {
	if len(facts) == 0 {
		return false
	}
	for _, fact := range facts {
		found := false
		for _, key := range fact.AsyncEndpoints {
			if normalizeKey(key) == endpoint {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func normalizeKey(key string) string {
	return strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(key), "/"), "v1/")
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func sortedKeys(m map[string]int64) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for key := range m {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}
