// Package agentgraph 提供智能体委派图的纯函数校验（保存/安装/上架共用同一实现）。
package agentgraph

import "strings"

// FindCycle 返回委派图中的第一个环（如 "a → b → a"）；无环返回空串。
// 目标不在图中时忽略（与其他校验分开处理缺失委派）。
func FindCycle(delegates map[string][]string) string {
	const (
		white = 0
		gray  = 1
		black = 2
	)
	state := make(map[string]int, len(delegates))
	var stack []string
	var visit func(id string) string
	visit = func(id string) string {
		state[id] = gray
		stack = append(stack, id)
		for _, target := range delegates[id] {
			target = strings.TrimSpace(target)
			if target == "" {
				continue
			}
			if state[target] == gray {
				start := 0
				for index, item := range stack {
					if item == target {
						start = index
						break
					}
				}
				return strings.Join(append(append([]string{}, stack[start:]...), target), " → ")
			}
			if state[target] == white {
				if _, exists := delegates[target]; !exists {
					continue
				}
				if cycle := visit(target); cycle != "" {
					return cycle
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[id] = black
		return ""
	}
	for id := range delegates {
		if state[id] == white {
			if cycle := visit(id); cycle != "" {
				return cycle
			}
		}
	}
	return ""
}
