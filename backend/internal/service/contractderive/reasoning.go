package contractderive

import (
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelfield"
)

// suggestReasoning 按共享目录的模型级内置声明给出预设，作为管理台“思考适配”的初始值。
//
// 它只是建议：管理员可以在表单里换预设、改档位、改注入字段。
func suggestReasoning(m model.Model, adapterID string) *modelcap.Reasoning {
	loadBuiltinReasoning()
	entry := builtinReasoningEntry(m.ID, m.Vendor, adapterID)
	var preset *modelfield.ReasoningPreset
	if entry != nil {
		preset = builtinReasoningPresets[entry.Preset]
	} else {
		preset = fallbackReasoningPreset(m, adapterID)
	}
	return expandBuiltinReasoning(preset, entry)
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
