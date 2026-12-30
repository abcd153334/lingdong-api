package relay

import (
	"context"
	"io"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"
)

// slotReleaser 把「只释放一次」包成幂等操作：限流槽位重复释放会把额度放大。
type slotReleaser struct {
	once sync.Once
	fn   func()
}

func (r *slotReleaser) Release() {
	if r == nil || r.fn == nil {
		return
	}
	r.once.Do(r.fn)
}

// relayResult 是派发结果的统一视图（JSON 或二进制体 + 解析出的上游用量）。
type relayResult struct {
	status int
	ctype  string
	body   []byte
	// stream 非 nil 时 body 为空：大二进制体（TTS 音频）边收边发，不整段驻留内存。
	// 结算口径不变（先完整发送再结算，§4.3.4 规则5），只是不再先收完再发。
	stream io.ReadCloser
	usage  UsageInfo
}

// invokeEndpoint 调用适配器：多模态端点走通用透传，其余走专用方法。
//
// path 由调用方按**对外 kind** 给出（而不是在这里用 kind 现查）：kind 是归一后的
// 上游语义（compact → responses），拿它去 specOf 会取到 /v1/responses；
// 而上游真正要打的是 /v1/responses/compact。路径归路径、语义归语义。
func invokeEndpoint(ctx context.Context, a Adapter, kind endpointKind, path string, cfg *ChannelConfig, req *RelayRequest) (*relayResult, error) {
	if path != "" {
		raw, err := a.Forward(ctx, cfg, req, path)
		if err != nil {
			return nil, err
		}
		ct := raw.ContentType
		if ct == "" {
			ct = "application/json"
		}
		// 桥接链路回传的产物时长：有值时作为上游用量交给结算，
		// 让"按秒计费"落在**实际生成秒数**上而不是请求参数上。
		var usage UsageInfo
		if raw.DurationSecs > 0 {
			usage.AudioDurationSecs = raw.DurationSecs
		}
		// 没有 extract.duration 的规格（上游查询接口不给时长）：从音频头读。
		// 这是按秒计费在没有上游时长时的最后一道真实来源；读不出来就是 0，
		// 由结算按最低消费兜底并记 anomaly —— 绝不拿"请求要了 5 秒"冒充产物 5 秒。
		if usage.AudioDurationSecs == 0 && kind == kindAudioSpeech && len(raw.Body) > 0 {
			usage.AudioDurationSecs = AudioDurationSecs(raw.Body)
		}
		if raw.Stream != nil {
			// 二进制流式体：usage 恒为上游给不出（音频没有 token 用量），
			// 计费口径来自请求侧估算（specUsage），这里不解析。
			return &relayResult{status: raw.StatusCode, ctype: ct, stream: raw.Stream, usage: usage}, nil
		}
		if parsed := ParseUsage(raw.Body); parsed.HasTokenUsage() || parsed.AudioDurationSecs > 0 {
			// 整块搬用量而不是逐字段赋值：逐字段写法每新增一条通道就要记得加一行，
			// 漏了就是"上游报了、账单没算"（CacheWrite5m/1h 与 ImageTokens 曾经如此）。
			// 只有 AudioDurationSecs 例外：raw.DurationSecs（规格 extract.duration）
			// 是上游**显式**给的产物时长，优先于响应体里的 duration 字段。
			dur := usage.AudioDurationSecs
			usage.Usage = parsed.Usage
			if dur > 0 {
				usage.AudioDurationSecs = dur
			}
			usage.Source, usage.Raw = parsed.Source, parsed.Raw
		}
		return &relayResult{status: raw.StatusCode, ctype: ct, body: raw.Body, usage: usage}, nil
	}
	resp, err := callAdapter(ctx, a, kind, cfg, req)
	if err != nil {
		return nil, err
	}
	return &relayResult{status: resp.StatusCode, ctype: "application/json", body: resp.Body, usage: ParseUsage(resp.Body)}, nil
}

// writeResponse 写出二进制/非 JSON 响应；返回 error 表示未完整发送。
//
// 区分「客户端断开」与「上游体超限」：两者的处置完全不同——
// 前者是用户取消（499、全额释放），后者是上游违约（502、全额释放 + 渠道健康度）。
// 用布尔值表达会把超限误记成客户端断开，运维永远查不到真实原因。
func writeResponse(c *gin.Context, r *relayResult) (int64, error) {
	if r.ctype != "" {
		c.Header("Content-Type", r.ctype)
	}
	c.Status(r.status)
	if r.stream != nil {
		defer r.stream.Close()
		// 用 32KiB 定长缓冲直传：既不攒整段音频，也让客户端逐块收到。
		buf := make([]byte, 32*1024)
		n, err := io.CopyBuffer(c.Writer, r.stream, buf)
		if err != nil {
			// 返回已写出的字节数：调用方要拿它记"音频实际多大"。
			// 记 0 会让调用记录里出现"mime=audio/mpeg · 0 B"这种自相矛盾的行。
			return n, err
		}
		if f, ok := c.Writer.(http.Flusher); ok {
			f.Flush()
		}
		return n, nil
	}
	n, err := c.Writer.Write(r.body)
	return int64(n), err
} // failoverAllowed 区分「可安全重试的只读/同步文本」与「一提交就可能计费的多模态」。

// 图片/语音上游收到 5xx 或连接重置时，可能已经完成提交；换渠道等于再付一次上游成本。
func failoverAllowed(kind endpointKind) bool {
	switch kind {
	case kindImagesGenerations, kindImagesEdits, kindImagesVariations,
		kindAudioSpeech, kindAudioTranscriptions, kindAudioTranslations, kindAudioCaptions:
		return false
	default:
		return true
	}
}
