package conv

// ReasoningEffortOfBudget 把协议原生的思考预算（Gemini thinkingBudget / Claude budget_tokens）
// 离散成平台内部 reasoning_effort。
//
// 预算 <= 0 表示关闭思考，映射为 "none"（与平台关闭语义一致）。
// 阈值与既有 Gemini 转换保持一致（0 / 4K / 16K）；精度有损，属协议转换的固有限制。
func ReasoningEffortOfBudget(budget int64) string {
	switch {
	case budget <= 0:
		return "none"
	case budget <= 4096:
		return "low"
	case budget <= 16384:
		return "medium"
	default:
		return "high"
	}
}
