package relay

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/gateway"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/relay/claudeconv"
)

// Messages 处理 POST /v1/messages（Anthropic Messages 协议入站）。
//
// 它是 chat 能力的另一种线格式：模型白名单、计费公式、渠道选择、冻结与结算
// 全部复用对话补全那一套，唯一新增的是请求解码与响应编码（claudeconv）。
func Messages(c *gin.Context) {
	relayRequestIn(c, kindMessages, claudeconv.Codec{})
}

// MessagesCountTokens 明确不支持词块计数。
//
// 为什么不给个估算值：计数结果会被客户端用来管理上下文长度（决定何时压缩历史）。
// 我们的估算是按字符折的，对代码/JSON 误差可达 2 倍 —— 用户按它安排上下文，
// 到了真实上限会直接收到 400，比"没有这个接口"更难查。
// 501 是诚实的回答，客户端（含 Claude Code）会回退到本地估算。
func MessagesCountTokens(c *gin.Context) {
	gateway.FailDefMsg(c, errs.NotImplemented,
		"该接口暂不提供词块计数，请按本地估算管理上下文长度")
}
