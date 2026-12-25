package contractderive

import (
	"encoding/json"
	"strings"

	"lingdong-api/internal/db"
	"lingdong-api/internal/modelcap"
)

// InjectReasoning 把“调用方思考参数”翻译成上游字段（平台 OpenAI 兼容对话默认模式）。
func InjectReasoning(modelID string, raw []byte) ([]byte, error) {
	return InjectReasoningWithMode(modelID, raw, false)
}

// InjectReasoningWithMode 是注入唯一实现：
//   - preserveClient=true 用于原生协议入站（/v1/messages、Gemini）：模型未配置思考规则时
//     保留 codec 转换后的客户端 reasoning_effort，不强行剥离；
//   - 规则读取失败时仍返回已剥离平台参数的报文，避免平台字段泄漏上游。
//
// 规则来自 model_capabilities.rules.llm.reasoning（管理员配置）：
//   - 永远剥离 reasoning_enabled / reasoning_effort；
//   - 关闭（enabled=false 或 effort=none）→ fields["off"]；
//   - 开启 → 最近档位的 fields；
//   - target=extraBody 时合并进 extra_body；
//   - messagePrefix 写到最后一条 user 消息最前面。
func InjectReasoningWithMode(modelID string, raw []byte, preserveClient bool) ([]byte, error) {
	rules, _, err := LoadRules(db.DB, modelID)
	if err != nil {
		return stripPlatformReasoning(raw), err
	}
	return injectReasoningBody(raw, rules.LLM, preserveClient), nil
}

// injectReasoningBody 是注入纯函数（便于单测）：无模型规则且 preserveClient 时保留客户端 reasoning_effort。
func injectReasoningBody(raw []byte, llm *modelcap.LlmRules, preserveClient bool) []byte {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return raw
	}
	if preserveClient && (llm == nil || llm.Reasoning == nil) {
		return raw
	}
	applyReasoning(body, llm)
	out, err := json.Marshal(body)
	if err != nil {
		return raw
	}
	return out
}

// stripPlatformReasoning 只删除平台内部思考参数，保留其余请求体；非法 JSON 原样返回。
func stripPlatformReasoning(raw []byte) []byte {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return raw
	}
	delete(body, "reasoning_enabled")
	delete(body, "reasoning_effort")
	out, err := json.Marshal(body)
	if err != nil {
		return raw
	}
	return out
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
	if strings.EqualFold(strings.TrimSpace(effort), "none") {
		if reasoning.AllowOff && hasOff {
			enabled = false
		} else {
			enabled = true
			effort = reasoning.Default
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
