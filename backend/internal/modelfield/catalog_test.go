package modelfield

import "testing"

func TestCatalogLoadsReasoningPresets(t *testing.T) {
	if len(Hash()) != len("sha256:")+64 {
		t.Fatalf("catalog hash looks wrong: %q", Hash())
	}
	presets := ReasoningPresets()
	if len(presets) < 8 {
		t.Fatalf("presets = %d, want >=8", len(presets))
	}
	seen := map[string]bool{}
	for _, preset := range presets {
		if preset.ID == "" || preset.Label == "" {
			t.Fatalf("preset missing id/label: %+v", preset)
		}
		if seen[preset.ID] {
			t.Fatalf("duplicate preset %s", preset.ID)
		}
		seen[preset.ID] = true
		if preset.ID == "thinking-effort" {
			if len(preset.Levels) == 0 || preset.Fields["high"] == nil {
				t.Fatalf("thinking-effort not expanded: %+v", preset)
			}
			if preset.Off == nil {
				t.Fatal("thinking-effort should declare off")
			}
		}
	}
	if !seen["anthropic-adaptive"] || seen["anthropic-budget"] || seen["qwen-budget"] {
		t.Fatal("budget presets should be removed")
	}
}
