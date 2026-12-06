package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// clipResult 把工具结果压到上限内（保留结构，只截断最长的文本字段）。
func clipResult(v any) any {
	buf, err := json.Marshal(v)
	if err != nil || len(buf) <= toolResultMaxBytes {
		return v
	}
	m, ok := v.(map[string]any)
	if !ok {
		return map[string]any{
			"ok": true, "truncated": true,
			"preview": clipText(string(buf), toolResultMaxBytes),
		}
	}
	m["truncated"] = true
	// 先砍最占地方的 items/text，再整体兜底截断。
	if items, ok := m["items"].([]map[string]any); ok {
		for len(items) > 0 {
			items = items[:len(items)/2]
			m["items"] = items
			out, err := json.Marshal(m)
			if err == nil && len(out) <= toolResultMaxBytes {
				return m
			}
			if len(items) == 0 {
				break
			}
		}
	}
	if s, ok := m["text"].(string); ok {
		m["text"] = clipText(s, toolResultMaxBytes/2)
		// 正文被二次截断时 next_offset 已不可信（它对应截断**前**的字节数）。
		// 让它回退到本次 offset 并标记：模型会用更小的 limit 重读同一块。
		// 宁可重复读一次，也不能静默跳过一段 —— 那正是过去丢掉 12KB 的成因。
		if _, has := m["next_offset"]; has {
			if off, ok := m["offset"].(int); ok {
				m["next_offset"] = off
			}
			m["eof"] = false
			m["retry_smaller"] = true
		}
	}
	out, err := json.Marshal(m)
	if err == nil && len(out) <= toolResultMaxBytes {
		return m
	}
	return map[string]any{"ok": true, "truncated": true, "preview": clipText(string(out), toolResultMaxBytes)}
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return safeCut(s, n) + "…"
}

func clampLimit(n int) int {
	if n <= 0 {
		return toolDefaultLimit
	}
	if n > toolMaxLimit {
		return toolMaxLimit
	}
	return n
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}
