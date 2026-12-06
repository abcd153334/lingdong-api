package relay

import (
	"go.uber.org/zap"

	"lingdong-api/internal/pkg/logger"
)

// reasoningInjector 由 main 注入（contractderive 实现），避免 relay ↔ contractderive 循环导入。
//
// 入参/出参都是 JSON 报文；返回错误时保持原报文，绝不因“思考注入失败”打断对话。
var reasoningInjector func(modelID string, body []byte) ([]byte, error)

// SetReasoningInjector 注入推理参数翻译器（传 nil 关闭）。
func SetReasoningInjector(fn func(modelID string, body []byte) ([]byte, error)) {
	reasoningInjector = fn
}

func applyReasoningInjection(modelID string, body []byte) []byte {
	if reasoningInjector == nil {
		return body
	}
	out, err := reasoningInjector(modelID, body)
	if err != nil {
		logger.L().Warn("推理参数注入失败，按原报文转发",
			zap.String("model", modelID), zap.Error(err))
		return body
	}
	if len(out) == 0 {
		return body
	}
	return out
}
