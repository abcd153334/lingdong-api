package contractderive

import (
	"strings"
	"sync"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelfield"
)

type reasoningModelKey struct {
	scope string
	name  string
}

var (
	builtinReasoningOnce    sync.Once
	builtinReasoningPresets map[string]*modelfield.ReasoningPreset
	builtinReasoningScoped  map[reasoningModelKey]*modelfield.ReasoningModel
	builtinReasoningGlobal  map[string]*modelfield.ReasoningModel
)

// normalizeReasoningID 与桌面生成器/共享目录保持同一归一规则：
// 小写、去空格、下划线转连字符、去掉末尾 -YYMMDD / -YYYYMMDD 日期后缀。
func normalizeReasoningID(value string) string {
	s := strings.ToLower(strings.TrimSpace(value))
	s = strings.ReplaceAll(s, "_", "-")
	if idx := strings.LastIndex(s, "-"); idx > 0 {
		tail := s[idx+1:]
		if (len(tail) == 6 || len(tail) == 8) && allDigits(tail) {
			s = s[:idx]
		}
	}
	return s
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func loadBuiltinReasoning() {
	builtinReasoningOnce.Do(func() {
		presets := modelfield.ReasoningPresets()
		builtinReasoningPresets = make(map[string]*modelfield.ReasoningPreset, len(presets))
		for i := range presets {
			p := &presets[i]
			builtinReasoningPresets[p.ID] = p
		}
		builtinReasoningScoped = map[reasoningModelKey]*modelfield.ReasoningModel{}
		builtinReasoningGlobal = map[string]*modelfield.ReasoningModel{}
		models := modelfield.ReasoningModels()
		for i := range models {
			entry := &models[i]
			names := append([]string{entry.ID}, entry.Aliases...)
			for _, raw := range names {
				name := normalizeReasoningID(raw)
				if name == "" {
					continue
				}
				if len(entry.Vendors) == 0 {
					if _, exists := builtinReasoningGlobal[name]; !exists {
						builtinReasoningGlobal[name] = entry
					}
					continue
				}
				for _, vendor := range entry.Vendors {
					key := reasoningModelKey{scope: normalizeReasoningID(vendor), name: name}
					if _, exists := builtinReasoningScoped[key]; !exists {
						builtinReasoningScoped[key] = entry
					}
				}
			}
		}
	})
}

func builtinReasoningEntry(modelID, vendor, adapterID string) *modelfield.ReasoningModel {
	loadBuiltinReasoning()
	name := normalizeReasoningID(modelID)
	if name == "" {
		return nil
	}
	for _, scope := range []string{normalizeReasoningID(vendor), normalizeReasoningID(adapterID)} {
		if scope == "" {
			continue
		}
		if entry := builtinReasoningScoped[reasoningModelKey{scope: scope, name: name}]; entry != nil {
			return entry
		}
	}
	return builtinReasoningGlobal[name]
}

type vendorReasoningRule struct {
	keywords []string
	presetID string
}

// vendorReasoningFallback 仅用于未命中模型级表的模型：按模型 ID → 厂商 → 适配器依次匹配。
var vendorReasoningFallback = []vendorReasoningRule{
	{keywords: []string{"openrouter"}, presetID: "openrouter-reasoning"},
	{keywords: []string{"claude", "anthropic"}, presetID: "anthropic-adaptive"},
	{keywords: []string{"gemini", "google"}, presetID: "gemini-effort-3"},
	{keywords: []string{"kimi", "moonshot"}, presetID: "effort-3-low-high-max"},
	{keywords: []string{"glm", "zhipu", "bigmodel"}, presetID: "switch-thinking"},
	{keywords: []string{"minimax"}, presetID: "effort-5"},
	{keywords: []string{"grok", "xai"}, presetID: "effort-4-grok"},
	{keywords: []string{"mistral"}, presetID: "effort-3-low-medium-high"},
	{keywords: []string{"ernie", "baidu"}, presetID: "effort-2-high-max"},
	{keywords: []string{"hunyuan", "tencent"}, presetID: "switch-hunyuan"},
	{keywords: []string{"spark", "iflytek"}, presetID: "spark-reasoning"},
	{keywords: []string{"stepfun", "step-"}, presetID: "effort-5"},
	{keywords: []string{"deepseek"}, presetID: "thinking-effort-2"},
	{keywords: []string{"doubao", "seed", "volcengine", "bytedance", "ark"}, presetID: "thinking-effort-3-lmh"},
	{keywords: []string{"qwen", "alibaba", "dashscope", "bailian"}, presetID: "switch-qwen"},
	{keywords: []string{"gpt", "openai"}, presetID: "effort-5"},
}

func fallbackReasoningPreset(m model.Model, adapterID string) *modelfield.ReasoningPreset {
	loadBuiltinReasoning()
	targets := []string{
		normalizeReasoningID(m.ID),
		normalizeReasoningID(m.Vendor),
		normalizeReasoningID(adapterID),
	}
	for _, target := range targets {
		if target == "" {
			continue
		}
		for _, rule := range vendorReasoningFallback {
			for _, keyword := range rule.keywords {
				if strings.Contains(target, keyword) {
					return builtinReasoningPresets[rule.presetID]
				}
			}
		}
	}
	return nil
}

func expandBuiltinReasoning(preset *modelfield.ReasoningPreset, entry *modelfield.ReasoningModel) *modelcap.Reasoning {
	if preset == nil || preset.ID == "none" || len(preset.Levels) == 0 {
		return nil
	}
	defaultLevel := preset.DefaultLevel
	defaultEnabled := preset.DefaultEnabled
	if entry != nil {
		if entry.Default != "" {
			defaultLevel = entry.Default
		}
		if entry.DefaultEnabled != nil {
			defaultEnabled = *entry.DefaultEnabled
		}
	}
	if preset.Off == nil {
		defaultEnabled = true
	}
	fields := make(map[string]map[string]any, len(preset.Fields)+1)
	for level, patch := range preset.Fields {
		fields[level] = patch
	}
	if preset.Off != nil {
		fields["off"] = preset.Off
	}
	target := preset.Target
	if target == "" {
		target = "top"
	}
	return &modelcap.Reasoning{
		Preset:         preset.ID,
		Levels:         append([]string(nil), preset.Levels...),
		Default:        defaultLevel,
		DefaultEnabled: defaultEnabled,
		AllowOff:       preset.Off != nil,
		Fields:         fields,
		Target:         target,
	}
}
