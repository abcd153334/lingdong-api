package relay

import (
	"go.uber.org/zap"

	"lingdong-api/internal/pkg/logger"
)

// reasoningInjector 由 main 注入（contractderive 实现），避免 relay ↔ contractderive 循环导入。
//
// 入参/出参都是 JSON 报文；preserveClient=true 用于原生协议入站（未配置规则时保留客户端 reasoning_effort）。
// 返回错误时不打断对话：若注入器返回了已剥离平台参数的报文则优先使用它。
var reasoningInjector func(modelID string, body []byte, preserveClient bool) ([]byte, error)

// SetReasoningInjector 注入推理参数翻译器（传 nil 关闭）。
func SetReasoningInjector(fn func(modelID string, body []byte, preserveClient bool) ([]byte, error)) {
	reasoningInjector = fn
}

func applyReasoningInjection(modelID string, body []byte, preserveClient bool) []byte {
	if reasoningInjector == nil {
		return body
	}
	out, err := reasoningInjector(modelID, body, preserveClient)
	if err != nil {
		logger.L().Warn("推理参数注入失败，按已剥离平台参数的报文转发",
			zap.String("model", modelID), zap.Error(err))
		if len(out) > 0 {
			return out
		}
		return body
	}
	if len(out) == 0 {
		return body
	}
	return out
}
