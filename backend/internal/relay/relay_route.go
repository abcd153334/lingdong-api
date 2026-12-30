package relay

import (
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/pkg/logger"
)

type endpointKind int

const (
	kindChat endpointKind = iota
	kindCompletions
	kindEmbeddings
	kindImagesGenerations   // S6
	kindImagesEdits         // S6
	kindImagesVariations    // S6
	kindAudioSpeech         // S6
	kindAudioTranscriptions // S6
	kindAudioTranslations   // S6
	kindModerations         // S6
	kindRerank              // S6
	kindResponses           // S9
	// kindMessages 是 Anthropic Messages 协议入站（POST /v1/messages）。
	//
	// 必须追加在末尾：这个枚举是 iota，插在中间会让所有后续值整体移位，
	// 而非测试代码有 40+ 处引用（日志、指标、测试快照都会跟着错位）。
	kindMessages
	// kindResponsesCompact 是 /v1/responses/compact（Codex 上下文压缩）。
	// 追加在末尾的理由同 kindMessages：iota 插队会让 40+ 处引用整体错位。
	kindResponsesCompact
	// kindGeminiGenerate 是 /v1beta/models/{model}:generateContent（Gemini 入站 → OpenAI 上游）。
	kindGeminiGenerate
	// kindGeminiEmbedContent 是 :embedContent 与遗留的 /v1/engines/{model}/embeddings。
	kindGeminiEmbedContent
	// kindAudioCaptions 是结构化音频标注端点（异步提交，走专用 caption 任务服务）。
	kindAudioCaptions
)

// endpointSpec 描述端点契约：上游相对路径、是否 multipart、默认模态、响应是否二进制。
//
// 字段值全部来自 internal/apidoc 的端点表（唯一真相源），这里只做 endpointKind
// 与 apidoc.Kind 的桥接 —— 两份路径字面量曾经并存，改一处漏一处就是
// 「文档说 multipart、实际拒收文件」。
type endpointSpec struct {
	path      string
	multipart bool
	modality  string
	binary    bool
}

// docKindOf 把内部端点枚举映射为文档层的稳定 id。
//
// 为什么不直接把 endpointKind 换成 apidoc.Kind：它是 iota 整数，非测试代码有 44 处引用，
// 全量替换的回归面远大于收益；而 apidoc.Kind 是字符串（要进文档、URL、models.endpoints）。
// 两者职责不同，用一张 12 项的身份对照表桥接，双向覆盖由
// TestEveryRelayKindMapsToContract 守住（少一项、多一项都红）。
var docKindOf = map[endpointKind]apidoc.Kind{
	kindChat:                apidoc.KindChatCompletions,
	kindCompletions:         apidoc.KindCompletions,
	kindEmbeddings:          apidoc.KindEmbeddings,
	kindImagesGenerations:   apidoc.KindImagesGenerations,
	kindImagesEdits:         apidoc.KindImagesEdits,
	kindImagesVariations:    apidoc.KindImagesVariations,
	kindAudioSpeech:         apidoc.KindAudioSpeech,
	kindAudioTranscriptions: apidoc.KindAudioTranscriptions,
	kindAudioTranslations:   apidoc.KindAudioTranslations,
	kindAudioCaptions:       apidoc.KindAudioCaptions,
	kindModerations:         apidoc.KindModerations,
	kindRerank:              apidoc.KindRerank,
	kindResponses:           apidoc.KindResponses,
	kindMessages:            apidoc.KindMessages,
	kindResponsesCompact:    apidoc.KindResponsesCompact,
	kindGeminiGenerate:      apidoc.KindGeminiGenerate,
	kindGeminiEmbedContent:  apidoc.KindGeminiEmbedContent,
}

// specOf 返回端点契约；Dedicated 端点（chat/completions/embeddings）path 归一为空串，
// 因为 invokeEndpoint 用「path 是否为空」决定走专用适配器方法还是通用 Forward。
func specOf(kind endpointKind) endpointSpec {
	t, ok := apidoc.TransportOf(docKindOf[kind])
	if !ok {
		// 未登记即契约缺失：返回零值会让日志变成「请求成功但 upstream 空」，
		// 必须留下明确线索（B0 阶段用 warn 而不是 panic，避免上线瞬间打挂进程）。
		logger.L().Warn("端点缺少文档契约（internal/apidoc 未登记）", zap.Int("endpoint_kind", int(kind)))
		return endpointSpec{}
	}
	p := t.Path
	if t.Dedicated {
		p = ""
	}
	return endpointSpec{path: p, multipart: t.Multipart, modality: t.Modality, binary: t.Binary}
}

// ChatCompletions 处理 POST /v1/chat/completions。
func ChatCompletions(c *gin.Context) { relayRequest(c, kindChat) }

// Completions 处理 POST /v1/completions。
func Completions(c *gin.Context) { relayRequest(c, kindCompletions) }

// Embeddings 处理 POST /v1/embeddings。
func Embeddings(c *gin.Context) { relayRequest(c, kindEmbeddings) }

// ImagesGenerations 处理 POST /v1/images/generations（JSON）。
func ImagesGenerations(c *gin.Context) { relayRequest(c, kindImagesGenerations) }

// ImagesEdits 处理 POST /v1/images/edits（multipart）。
func ImagesEdits(c *gin.Context) { relayRequest(c, kindImagesEdits) }

// ImagesVariations 处理 POST /v1/images/variations（multipart）。
func ImagesVariations(c *gin.Context) { relayRequest(c, kindImagesVariations) }

// AudioSpeech 处理 POST /v1/audio/speech（JSON 入参、二进制出参）。
func AudioSpeech(c *gin.Context) { relayRequest(c, kindAudioSpeech) }

// AudioTranscriptions 处理 POST /v1/audio/transcriptions（multipart）。
func AudioTranscriptions(c *gin.Context) { relayRequest(c, kindAudioTranscriptions) }

// AudioTranslations 处理 POST /v1/audio/translations（multipart）。
func AudioTranslations(c *gin.Context) { relayRequest(c, kindAudioTranslations) }

// AudioCaptions 处理 POST /v1/audio/captions（异步提交）。
// 画布客户端统一走 /api/canvas/.../audio-captions 专用任务服务；/v1 面经同一异步任务管线提交。
func AudioCaptions(c *gin.Context) { relayRequest(c, kindAudioCaptions) }

// Moderations 处理 POST /v1/moderations（JSON）。
func Moderations(c *gin.Context) { relayRequest(c, kindModerations) }

// Rerank 处理 POST /v1/rerank（JSON）。
func Rerank(c *gin.Context) { relayRequest(c, kindRerank) }

// Responses 处理 POST /v1/responses（JSON，设计 §4.3.1 L383）：仅 OpenAI 兼容渠道，否则 400 endpoint_unsupported。
func Responses(c *gin.Context) { relayRequest(c, kindResponses) }

// ResponsesCompact 处理 POST /v1/responses/compact（Codex 上下文压缩）。
//
// 不写独立实现：上游路径不同、语义相同，走同一条 relayRequest 管线
// （定价、冻结、选路、结算、失败释放都复用 responses 的那一套）。
func ResponsesCompact(c *gin.Context) { relayRequest(c, kindResponsesCompact) }
