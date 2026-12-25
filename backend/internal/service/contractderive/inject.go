package contractderive

import (
	"encoding/json"
	"strings"

	"lingdong-api/internal/db"
	"lingdong-api/internal/modelcap"
)

// InjectReasoning 把“调用方思考参数”翻译成上游字段。
//
// 规则来自 model_capabilities.rules.llm.reasoning（管理员配置）：
//   - 永远剥离 reasoning_enabled / reasoning_effort；
//   - 关闭 → fields["off"]；
//   - 开启 → 最近档位的 fields；
//   - target=extraBody 时合并进 extra_body；
//   - messagePrefix 写到最后一条 user 消息最前面。
func InjectReasoning(modelID string, raw []byte) ([]byte, error) {
	rules, _, err := LoadRules(db.DB, modelID)
	if err != nil {
		return raw, err
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return raw, nil
	}
	applyReasoning(body, rules.LLM)
	return json.Marshal(body)
}

func applyReasoning(body map[string]json.RawMessage, llm *modelcap.LlmRules) {
	if llm == nil || llm.Reasoning == nil || len(llm.Reasoning.Levels) == 0 {
		delete(body, "reasoning_enabled")
		delete(body, "reasoning_effort")
		return
	}
	reasoning := llm.Reasoning
	hasOff := len(reasoning.Fields["off"]) > 0 ||
		(reasoning.MessagePrefix != nil && strings.TrimSpace(reasoning.MessagePrefix.Off) != "")
	enabled := reasoning.DefaultEnabled
	if !reasoning.AllowOff || !hasOff {
		// 不可关闭或缺少关闭注入字段：强制开启，忽略调用方传入的 false。
		enabled = true
	} else if v, ok := body["reasoning_enabled"]; ok {
		var b bool
		if json.Unmarshal(v, &b) == nil {
			enabled = b
		}
	}
	effort := reasoning.Default
	if v, ok := body["reasoning_effort"]; ok {
		var s string
		if json.Unmarshal(v, &s) == nil && s != "" {
			effort = s
		}
	}
	delete(body, "reasoning_enabled")
	delete(body, "reasoning_effort")

	var fields map[string]any
	prefix := ""
	if enabled {
		level := nearestLevel(reasoning.Levels, effort)
		fields = reasoning.Fields[level]
		if reasoning.MessagePrefix != nil {
			prefix = reasoning.MessagePrefix.On
		}
	} else {
		fields = reasoning.Fields["off"]
		if reasoning.MessagePrefix != nil {
			prefix = reasoning.MessagePrefix.Off
		}
	}
	if len(fields) > 0 {
		target := reasoning.Target
		if target == "" {
			target = "top"
		}
		injectFields(body, fields, target)
	}
	if strings.TrimSpace(prefix) != "" {
		applyMessagePrefix(body, prefix)
	}
}

func injectFields(body map[string]json.RawMessage, fields map[string]any, target string) {
	if target == "extraBody" {
		merged := map[string]json.RawMessage{}
		if raw, ok := body["extra_body"]; ok {
			_ = json.Unmarshal(raw, &merged)
		}
		for key, value := range fields {
			if encoded, err := json.Marshal(value); err == nil {
				merged[key] = encoded
			}
		}
		if encoded, err := json.Marshal(merged); err == nil {
			body["extra_body"] = encoded
		}
		return
	}
	for key, value := range fields {
		if encoded, err := json.Marshal(value); err == nil {
			body[key] = encoded
		}
	}
}

func applyMessagePrefix(body map[string]json.RawMessage, prefix string) {
	raw, ok := body["messages"]
	if !ok {
		return
	}
	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &messages); err != nil {
		return
	}
	for i := len(messages) - 1; i >= 0; i-- {
		var role string
		_ = json.Unmarshal(messages[i]["role"], &role)
		if role != "user" {
			continue
		}
		var content string
		if err := json.Unmarshal(messages[i]["content"], &content); err == nil {
			next, _ := json.Marshal(prefix + content)
			messages[i]["content"] = next
			if encoded, err := json.Marshal(messages); err == nil {
				body["messages"] = encoded
			}
		}
		return
	}
}
