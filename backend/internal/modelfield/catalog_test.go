package modelfield

import "testing"

func containsLevel(levels []string, want string) bool {
	for _, level := range levels {
		if level == want {
			return true
		}
	}
	return false
}

func TestCatalogLoadsReasoningPresets(t *testing.T) {
	if len(Hash()) != len("sha256:")+64 {
		t.Fatalf("catalog hash looks wrong: %q", Hash())
	}
	presets := ReasoningPresets()
	if len(presets) < 30 {
		t.Fatalf("presets = %d, want >=30", len(presets))
	}
	seen := map[string]bool{}
	for _, preset := range presets {
		if preset.ID == "" || preset.Label == "" || preset.Group == "" {
			t.Fatalf("preset missing id/label/group: %+v", preset)
		}
		if seen[preset.ID] {
			t.Fatalf("duplicate preset %s", preset.ID)
		}
		seen[preset.ID] = true
		if preset.ID == "none" {
			if len(preset.Levels) != 0 {
				t.Fatalf("none preset must not declare levels: %+v", preset)
			}
			continue
		}
		if len(preset.Levels) == 0 {
			t.Fatalf("preset %s has no levels", preset.ID)
		}
		for _, level := range preset.Levels {
			if level == "none" {
				t.Fatalf("preset %s must not include none in levels", preset.ID)
			}
			if len(preset.Fields[level]) == 0 {
				t.Fatalf("preset %s missing fields for level %s", preset.ID, level)
			}
		}
		if !containsLevel(preset.Levels, preset.DefaultLevel) {
			t.Fatalf("preset %s default %q not in levels", preset.ID, preset.DefaultLevel)
		}
	}
	for _, id := range []string{
		"effort-5", "effort-5-off", "thinking-effort-2", "thinking-effort-3-forced",
		"qwen-omni-effort", "anthropic-adaptive", "gemini-effort-4", "openrouter-reasoning", "none",
	} {
		if !seen[id] {
			t.Fatalf("missing preset %s", id)
		}
	}
	for _, gone := range []string{"effort", "nested-reasoning", "thinking-effort", "thinking-switch", "thinking-adaptive", "qwen-switch"} {
		if seen[gone] {
			t.Fatalf("legacy preset %s must be removed", gone)
		}
	}
	if seen["anthropic-budget"] || seen["qwen-budget"] {
		t.Fatal("budget presets should be removed")
	}
}

func TestCatalogReasoningModels(t *testing.T) {
	presets := map[string]ReasoningPreset{}
	for _, preset := range ReasoningPresets() {
		presets[preset.ID] = preset
	}
	models := ReasoningModels()
	if len(models) < 70 {
		t.Fatalf("reasoningModels = %d, want >=70", len(models))
	}
	for _, model := range models {
		if model.ID == "" {
			t.Fatalf("reasoning model missing id: %+v", model)
		}
		preset, ok := presets[model.Preset]
		if !ok {
			t.Fatalf("model %s references unknown preset %s", model.ID, model.Preset)
		}
		if model.Preset == "none" {
			continue
		}
		if model.Default != "" && !containsLevel(preset.Levels, model.Default) {
			t.Fatalf("model %s default %q not in preset %s levels", model.ID, model.Default, preset.ID)
		}
		if model.DefaultEnabled != nil && !*model.DefaultEnabled && preset.Off == nil {
			t.Fatalf("model %s disables default on forced preset %s", model.ID, preset.ID)
		}
	}
}

func TestReasoningLevelLabels(t *testing.T) {
	labels := ReasoningLevelLabels()
	if len(labels) != 7 {
		t.Fatalf("level labels = %d, want 7: %v", len(labels), labels)
	}
	for _, level := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"} {
		if labels[level] == "" {
			t.Fatalf("missing label for %s", level)
		}
	}
	if labels["minimal"] != "极简" || labels["max"] != "极限" {
		t.Fatalf("level labels drift from catalog: %v", labels)
	}
}

func TestLanguageCatalog(t *testing.T) {
	options := LanguageOptions()
	if len(options) < 100 {
		t.Fatalf("languages = %d, want >=100", len(options))
	}
	seen := map[string]bool{}
	for _, option := range options {
		if option.Value == "" || option.Label == "" {
			t.Fatalf("invalid language option: %+v", option)
		}
		if seen[option.Value] {
			t.Fatalf("duplicate language code: %s", option.Value)
		}
		seen[option.Value] = true
	}
	for code, want := range map[string]string{
		"zh":     "中文（普通话）",
		"zh-yue": "广东话",
		"fil":    "菲律宾语",
		"kmr":    "北库尔德语",
		"tok":    "道本语",
		"yue":    "粤语",
	} {
		if got := LanguageLabel(code); got != want {
			t.Fatalf("LanguageLabel(%s) = %q, want %q", code, got, want)
		}
	}
	if got := LanguageLabel("unknown-code"); got != "" {
		t.Fatalf("unknown code label = %q, want empty", got)
	}
	if len(Catalog().Languages) != len(options) {
		t.Fatalf("Catalog().Languages = %d, want %d", len(Catalog().Languages), len(options))
	}
}
