package contractderive

import (
	"testing"

	"lingdong-api/internal/model"
)

func TestSuggestReasoningBuiltinModels(t *testing.T) {
	cases := []struct {
		name         string
		modelID      string
		vendor       string
		adapterID    string
		wantPreset   string
		wantDefault  string
		wantAllowOff bool
		wantEnabled  bool
		wantLevels   []string
		wantFieldKey string
	}{
		{
			name: "deepseek 官方 V4 Pro", modelID: "deepseek-v4-pro", vendor: "deepseek", adapterID: "openai-native",
			wantPreset: "thinking-effort-2", wantDefault: "high", wantAllowOff: true, wantEnabled: true,
			wantLevels: []string{"high", "max"}, wantFieldKey: "thinking",
		},
		{
			name: "百炼渠道 DeepSeek V4 Pro", modelID: "deepseek-v4-pro", vendor: "alibaba", adapterID: "openai-native",
			wantPreset: "qwen-deepseek-effort", wantDefault: "high", wantAllowOff: true, wantEnabled: true,
			wantLevels: []string{"high", "max"}, wantFieldKey: "enable_thinking",
		},
		{
			name: "GLM-5.4 带日期后缀与误标 vendor", modelID: "glm-5-4-261123", vendor: "openai", adapterID: "relay",
			wantPreset: "thinking-effort-3-forced", wantDefault: "max", wantAllowOff: false, wantEnabled: true,
			wantLevels: []string{"low", "high", "max"}, wantFieldKey: "thinking",
		},
		{
			name: "Qwen Omni 大小写混合", modelID: "Qwen3.8-Omni-Flash", vendor: "alibaba", adapterID: "openai-native",
			wantPreset: "qwen-omni-effort", wantDefault: "xhigh", wantAllowOff: true, wantEnabled: true,
			wantLevels: []string{"minimal", "low", "medium", "high", "xhigh", "max"}, wantFieldKey: "reasoning_effort",
		},
		{
			name: "Kimi K3.2 Flash", modelID: "kimi-k3.2-flash", vendor: "moonshot", adapterID: "openai-native",
			wantPreset: "effort-5", wantDefault: "max", wantAllowOff: false, wantEnabled: true,
			wantLevels: []string{"low", "medium", "high", "xhigh", "max"}, wantFieldKey: "reasoning_effort",
		},
		{
			name: "GLM-5.2 默认档由模型表覆盖为 max", modelID: "glm-5.2", vendor: "zhipu", adapterID: "openai-native",
			wantPreset: "thinking-effort-2", wantDefault: "max", wantAllowOff: true, wantEnabled: true,
			wantLevels: []string{"high", "max"}, wantFieldKey: "thinking",
		},
		{
			name: "StepFun 网关版 DeepSeek V4.1 Flash", modelID: "deepseek-v4.1-flash", vendor: "stepfun", adapterID: "openai-native",
			wantPreset: "effort-3-low-high-max-off", wantDefault: "high", wantAllowOff: true, wantEnabled: true,
			wantLevels: []string{"low", "high", "max"}, wantFieldKey: "reasoning_effort",
		},
		{
			name: "Qwen 混合模型默认关闭", modelID: "qwen-plus", vendor: "alibaba", adapterID: "openai-native",
			wantPreset: "switch-qwen", wantDefault: "medium", wantAllowOff: true, wantEnabled: false,
			wantLevels: []string{"medium"}, wantFieldKey: "enable_thinking",
		},
		{
			name: "Claude Opus 4.8 默认关闭", modelID: "claude-opus-4-8", vendor: "anthropic", adapterID: "relay",
			wantPreset: "anthropic-adaptive", wantDefault: "high", wantAllowOff: true, wantEnabled: false,
			wantLevels: []string{"low", "medium", "high", "xhigh", "max"}, wantFieldKey: "thinking",
		},
		{
			name: "Claude 4.6 不支持 xhigh", modelID: "claude-opus-4-6", vendor: "anthropic", adapterID: "relay",
			wantPreset: "anthropic-adaptive-4", wantDefault: "high", wantAllowOff: true, wantEnabled: true,
			wantLevels: []string{"low", "medium", "high", "max"}, wantFieldKey: "thinking",
		},
		{
			name: "未命中模型表按厂商回退", modelID: "gpt-future", vendor: "openai", adapterID: "openai-native",
			wantPreset: "effort-5", wantDefault: "medium", wantAllowOff: false, wantEnabled: true,
			wantLevels: []string{"low", "medium", "high", "xhigh", "max"}, wantFieldKey: "reasoning_effort",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := suggestReasoning(model.Model{ID: tc.modelID, Vendor: tc.vendor}, tc.adapterID)
			if got == nil {
				t.Fatalf("suggestReasoning returned nil")
			}
			if got.Preset != tc.wantPreset {
				t.Fatalf("preset = %q, want %q", got.Preset, tc.wantPreset)
			}
			if got.Default != tc.wantDefault {
				t.Fatalf("default = %q, want %q", got.Default, tc.wantDefault)
			}
			if got.AllowOff != tc.wantAllowOff {
				t.Fatalf("allowOff = %v, want %v", got.AllowOff, tc.wantAllowOff)
			}
			if got.DefaultEnabled != tc.wantEnabled {
				t.Fatalf("defaultEnabled = %v, want %v", got.DefaultEnabled, tc.wantEnabled)
			}
			if len(got.Levels) != len(tc.wantLevels) {
				t.Fatalf("levels = %v, want %v", got.Levels, tc.wantLevels)
			}
			for i, level := range tc.wantLevels {
				if got.Levels[i] != level {
					t.Fatalf("levels = %v, want %v", got.Levels, tc.wantLevels)
				}
			}
			if got.Fields[tc.wantDefault] == nil {
				t.Fatalf("missing fields for default level %s: %v", tc.wantDefault, got.Fields)
			}
			if _, ok := got.Fields[tc.wantDefault][tc.wantFieldKey]; !ok {
				t.Fatalf("fields[%s] missing %s: %v", tc.wantDefault, tc.wantFieldKey, got.Fields[tc.wantDefault])
			}
			_, hasOff := got.Fields["off"]
			if hasOff != tc.wantAllowOff {
				t.Fatalf("off field present = %v, want %v", hasOff, tc.wantAllowOff)
			}
		})
	}
}

func TestSuggestReasoningUnknownModelReturnsNil(t *testing.T) {
	if got := suggestReasoning(model.Model{ID: "mystery-model"}, ""); got != nil {
		t.Fatalf("unknown model should not suggest reasoning: %+v", got)
	}
}
