package contractderive

import (
	"strings"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelfield"
)

// suggestReasoning 按厂商提示选一个预设，作为管理台“思考适配”的初始值。
//
// 它只是建议：管理员可以在表单里换预设、改档位、改注入字段。
func suggestReasoning(m model.Model, adapterID string) *modelcap.Reasoning {
	presets := modelfield.ReasoningPresets()
	if len(presets) == 0 {
		return nil
	}
	preset := pickPreset(presets, m, adapterID)
	if preset == nil || preset.ID == "none" || len(preset.Levels) == 0 {
		return nil
	}
	fields := make(map[string]map[string]any, len(preset.Fields)+1)
	for level, patch := range preset.Fields {
		fields[level] = patch
	}
	if preset.Off != nil {
		fields["off"] = preset.Off
	}
	return &modelcap.Reasoning{
		Preset:         preset.ID,
		Levels:         append([]string(nil), preset.Levels...),
		Default:        preset.DefaultLevel,
		DefaultEnabled: preset.DefaultEnabled,
		AllowOff:       preset.Off != nil,
		Fields:         fields,
		Target:         preset.Target,
	}
}

func pickPreset(presets []modelfield.ReasoningPreset, m model.Model, adapterID string) *modelfield.ReasoningPreset {
	targets := []struct {
		text   string
		weight int
	}{
		{strings.ToLower(m.ID), 10},
		{strings.ToLower(m.Vendor), 6},
		{strings.ToLower(adapterID), 3},
	}
	var best *modelfield.ReasoningPreset
	bestScore := 0
	for i := range presets {
		score := 0
		for _, hint := range presets[i].VendorHints {
			h := strings.ToLower(strings.TrimSpace(hint))
			if h == "" {
				continue
			}
			for _, target := range targets {
				if target.text != "" && strings.Contains(target.text, h) && target.weight*len(h) > score {
					score = target.weight * len(h)
				}
			}
		}
		if score > bestScore {
			bestScore = score
			best = &presets[i]
		}
	}
	return best
}

var levelRank = map[string]int{
	"none": 0, "minimal": 1, "low": 2, "medium": 3, "high": 4, "xhigh": 5, "max": 6,
}

// nearestLevel 与本地 resolveLlmReasoningPlan 一致：档位不在声明集合时取最近的较弱档；
// 没有较弱档则取最接近的较强档。
func nearestLevel(levels []string, want string) string {
	if len(levels) == 0 {
		return want
	}
	for _, level := range levels {
		if level == want {
			return want
		}
	}
	wantRank, ok := levelRank[want]
	if !ok {
		return levels[0]
	}
	best := ""
	bestRank := -1
	for _, level := range levels {
		rank := levelRank[level]
		if rank <= wantRank && rank > bestRank {
			best, bestRank = level, rank
		}
	}
	if best != "" {
		return best
	}
	bestRank = 1 << 30
	for _, level := range levels {
		if rank := levelRank[level]; rank < bestRank {
			best, bestRank = level, rank
		}
	}
	return best
}
