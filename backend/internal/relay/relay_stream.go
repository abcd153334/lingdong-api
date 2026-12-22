package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/gateway"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/siteurl"
	"lingdong-api/internal/relay/conv"
	"lingdong-api/internal/service/billing"
)

// streamDispatch 处理流式对话；返回 true 表示本次请求已终结（无需再 failover）。
//
// ref 用于把本次结果归因到具体密钥（401/429 只冷却这一枚；空 ID 只记渠道级）。
// codec 非 nil 时上游每帧经编码器翻译后再写给客户端（入站协议 ≠ 上游协议）。
func streamDispatch(c *gin.Context, ctx context.Context, sess *billing.Session, cand Candidate,
	adapter Adapter, cfg *ChannelConfig, req *RelayRequest, body []byte, start time.Time,
	est promptCompletionEst, mode string, ref KeyRef, cm *callMeta, codec ingressCodec) bool {
	started := false
	flusher, _ := c.Writer.(http.Flusher)
	rec := recorderOf(c)
	// 本次响应唯一的对外 id：所有帧共用，客户端看到的是同一个。
	respID := shapeRespID()

	// writeFrame 是唯一的写出点（原始帧与编码后的事件共用）。
	//
	// event 为空时输出 "data: <payload>\n\n"，与改造前**逐字节一致**
	// ——OpenAI 端点的流式输出正在被大量客户端解析，顺手改格式会打掉一片。
	writeFrame := func(event string, data []byte) error {
		if !started {
			// P2-2：必须**先设头再写状态码**。原实现先 Status(200) 后设头，
			// 一旦 Writer 已写出响应头，Content-Type / X-Accel-Buffering 就会丢失
			// （表现为客户端按 text/plain 处理、Nginx 侧缓冲导致「假卡住」）。
			for k, v := range gateway.StreamHeaders() {
				c.Header(k, v)
			}
			c.Status(http.StatusOK)
			started = true
		}
		if event == "" && len(data) == 0 {
			return nil
		}
		_, err := c.Writer.Write(gateway.Frame(event, data))
		if flusher != nil {
			flusher.Flush()
		}
		return err
	}

	// 编码器按「每次真实尝试」新建：它持有块序号与已关闭状态，
	// 复用会让第二次尝试从半截接着写。
	var enc conv.StreamEncoder
	if codec != nil {
		enc = codec.NewStream(req.ModelID, writeFrame)
	}

	onFrame := func(f SSEFrame) error {
		if f.Done {
			// 编码器自己出 message_stop，不能再发 [DONE]（Claude 客户端不认识它）。
			if codec != nil {
				return nil
			}
			return writeFrame("", []byte("[DONE]"))
		}
		if len(f.Data) == 0 {
			return nil
		}
		// 采集器只吃上游原始载荷：拼接最终文本 / 记首帧延迟 / 计帧数。
		// 必须在转换之前——它记录的是"上游说了什么"，排障与用量复核都靠它。
		rec.onFrame(f.Data)
		if codec != nil {
			return enc.OnChunk(f.Data)
		}
		// 帧内归一：只改已存在的 id/model。采集器拿到的仍是上游原文，
		// 客户端看到的是平台 id 与平台模型名（否则流式与非流式会是两套 id）。
		return writeFrame(f.Event, shapeFrame(kindChat, req.ModelID, respID, f.Data))
	}

	res, err := adapter.StreamChat(ctx, cfg, req, onFrame)
	if err != nil {
		// P1-12：首帧之前客户端就断开了 —— 上游一个 token 都没产出，
		// 必须全额释放（原实现走 settle(200) 兜底估算，等于零输出也收费）。
		if !started && ctx.Err() != nil {
			recordAttempt(cand, ref, outcomeClientAbort, 0)
			releaseSession(c, sess, statusClientClosed, cand, "", start, "客户端断开（未收到首帧）", cm)
			c.Abort()
			return true
		}
		if started {
			// 已开始输出：按已收结算（无 usage 时用兜底估算，不再视为免费），并记一次上游失败。
			recordAttempt(cand, ref, classify(0, err, ctx.Err() != nil), 0)
			var usage UsageInfo
			observed := int64(0)
			if res != nil {
				usage = res.Usage
				observed = res.CompletionTokensEst
			}
			billUsage, source, anomaly := buildBillingUsage(kindChat, usage, est, mode, billing.Usage{},
				nil, observed, false, true, 0)
			msg := redactUpstream(err.Error(), cand.Channel, ref.Key)
			// clientAborted 已由 buildBillingUsage 打了 client_abort；
			// 只有「客户端仍在等、上游断了」才是 stream_interrupted。
			// 两种情况都写 error_msg：账单要能解释「为什么这次金额只算了半截」。
			if ctx.Err() == nil {
				anomaly = joinFlags([]string{anomaly, model.AnomalyStreamInterrupted})
			}
			cm.setErr(msg, callerTextStreamInterrupted, cand.Channel, ref.Key)
			// 先告诉客户端"这条流断了"，再结算：
			// 不发 error 事件的话，客户端会把半截回答当成正常结束。
			if enc != nil {
				_ = enc.Fail(callerTextStreamInterrupted)
			}
			settleSession(c, sess, cand, billUsage, http.StatusOK, start, "", digest(body), source, anomaly, cm)
			c.Abort()
			return true
		}
		recordAttempt(cand, ref, classify(0, err, false), 0)
		// 首帧前就判定为调用方参数错（如模型不支持某个参数）：换渠道也不会变好，
		// 立刻 400 并透出原因，与同步链路同一口径。
		var callerErr *CallerParamError
		if errors.As(err, &callerErr) {
			cm.setErr(callerErr.Error(), callerTextParamInvalid, cand.Channel, ref.Key)
			msg := cm.errMsg
			releaseSession(c, sess, http.StatusBadRequest, cand, "", start, msg, cm)
			gateway.FailDef(c, errs.InvalidParam.WithMessage(msg))
			return true
		}
		return false
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		recordAttempt(cand, ref, classify(res.StatusCode, nil, false), res.StatusCode)
		// settleSession 的 ErrorMsg 取自 cm.errMsg：只写 respErr 的话，
		// "交付了 N 张后上游断流"在账单上会是完美成功、error_msg 空。
		cm.setErr(res.ErrorMsg, friendlyUpstreamStatusMessage(res.StatusCode), cand.Channel, ref.Key)
		if started {
			releaseSession(c, sess, res.StatusCode, cand, "", start, cm.errMsg, cm)
			c.Abort()
			return true
		}
		if retryableStatus(res.StatusCode) {
			return false
		}
		releaseSession(c, sess, res.StatusCode, cand, "", start, cm.errMsg, cm)
		if !failUpstreamCallerWithDetail(c, res.StatusCode, CallerMessage(res.ErrorMsg, cand.Channel, ref.Key)) {
			gateway.FailDef(c, errs.ServiceUnavailable)
		}
		return true
	}
	if res.ErrorMsg != "" {
		// 流中错误帧。两种结局必须分开，否则同一事件会有两个价格：
		//   - 已交付 ≥1 帧：用户拿到了内容，按**已收**结算 + stream_interrupted
		//     （与上面「已开始输出 + 上游断」同一口径）；
		//   - 零帧：用户一无所获，全额释放。
		// 以前这里一律全额释放，于是「上游推了 30 帧再报错」变成免费交付，
		// 而上游成本已经发生 —— 与同文件另一条分支的结论正好相反。
		recordAttempt(cand, ref, outcomeUpstream, res.StatusCode)
		cm.setErr(res.ErrorMsg, callerTextStreamInterrupted, cand.Channel, ref.Key)
		if enc != nil {
			_ = enc.Fail(cm.errMsg)
		}
		if res.Frames > 0 {
			billUsage, source, anomaly := buildBillingUsage(kindChat, res.Usage, est, mode, billing.Usage{},
				nil, res.CompletionTokensEst, false, true, 0)
			anomaly = joinFlags([]string{anomaly, model.AnomalyStreamInterrupted})
			settleSession(c, sess, cand, billUsage, http.StatusOK, start, "", digest(body), source, anomaly, cm)
			c.Abort()
			return true
		}
		releaseSession(c, sess, http.StatusOK, cand, res.UpstreamRequestID, start, cm.errMsg, cm)
		if !started {
			// OpenAI 线格式（codec == nil）此前没有任何写出；释放会话后补一份安全错误体，
			// 避免调用方把空响应误判为「模型未返回内容」。codec 非空时 enc.Fail 已写 SSE error。
			gateway.FailDef(c, errs.ServiceUnavailable.WithMessage(callerTextStreamInterrupted))
		}
		return true
	}
	// P1-31：上游 200 却一帧数据都没给（空 SSE / 只回 [DONE] / 写完响应头就断开）。
	//
	// 改造前这类响应会走「成功但无 usage」分支 → 按估算结算 → 用户为一无所获付钱，
	// 且渠道健康度完全正常（谁都不会发现这条渠道在空转）。
	// 现在一律：全额释放 + 502 empty_response + 记一次上游失败。
	if res.Frames == 0 {
		recordAttempt(cand, ref, outcomeUpstream, res.StatusCode)
		releaseSession(c, sess, http.StatusBadGateway, cand, res.UpstreamRequestID, start,
			callerTextEmptyStream, cm)
		if !started {
			// 客户端还没收到任何响应头：回明确的错误体，别让它以为是空答案。
			// 走 response 包而不是直写 JSON —— 直写就绕过了线格式判定，
			// Claude 入站会拿到 OpenAI 形状的错误体。
			gateway.FailDef(c, errs.EmptyResponse)
			return true
		}
		// 已经按 SSE 写了头（只可能是 [DONE]）：不能再写 JSON 体，直接断开。
		c.Abort()
		return true
	}
	recordAttempt(cand, ref, outcomeSuccess, res.StatusCode)
	// 正常收尾：编码器补 message_delta（含完整用量）与 message_stop。
	// 写失败只记日志、不改变结算：正文已逐帧交付，缺的只是一个终止事件，
	// 把它当成"未送达"会把这些用户实际收到的回答变成免费。
	if enc != nil {
		if cerr := enc.Close(); cerr != nil {
			logger.L().Warn("流式收尾写入失败（客户端可能已断开）",
				zap.Uint64("usage_id", sess.UsageID), zap.Error(cerr))
		}
	}
	billUsage, source, anomaly := buildBillingUsage(kindChat, res.Usage, est, mode, billing.Usage{},
		nil, res.CompletionTokensEst, false, false, 0)
	cm.upstreamID = res.UpstreamRequestID
	cm.rawUsage = res.Usage.Raw
	cm.upstreamMs = int(time.Since(start).Milliseconds())
	settleSession(c, sess, cand, billUsage, res.StatusCode, start, res.UpstreamRequestID, digest(body), source, anomaly, cm)
	return true
}

// streamForwardDispatch 处理「按上游路径逐帧转发 SSE」的端点（/v1/responses 及其 compact）。
// 返回 true 表示本次请求已终结（无需再 failover）。
//
// 与 streamDispatch 的关系：结构对齐（同样的先交付后结算、同样的释放/结算出口），
// 但**不复用函数**，因为终止语义完全不同：
//   - chat 流靠 `[DONE]` 结束、usage 在任一帧的顶层 usage 里；
//   - responses 流**不发 [DONE]**，终态是一条 `response.completed|incomplete|failed` 事件，
//     usage 嵌在 `response.usage`（顶层没有）—— 按 chat 的解析器读它会得到 0，
//     于是"按估算计费 + output_unmeasured"，每一笔都偏。
//
// 三条不变量（漏一条就会静默出错）：
//  1. 先设头再写状态码（P2-2 教训）；
//  2. 心跳与帧写共用一把锁（gin 的 ResponseWriter 非并发安全）；
//  3. 只有非文本事件也要判成功：工具调用型回答没有文本 delta，按文本判会误退款。
func streamForwardDispatch(c *gin.Context, ctx context.Context, sess *billing.Session, cand Candidate,
	adapter Adapter, cfg *ChannelConfig, req *RelayRequest, body []byte, start time.Time,
	est promptCompletionEst, mode string, ref KeyRef, cm *callMeta, kind endpointKind, path string) bool {

	streamer, ok := adapter.(PathStreamer)
	if !ok {
		// 不能回落 Forward：客户端要的是 SSE，拿到整段 JSON 是**静默的协议破坏**
		// （SDK 按事件流解析会报 unexpected token，而平台记录里是一次 200 成功）。
		return false
	}
	flusher, _ := c.Writer.(http.Flusher)
	rec := recorderOf(c)
	respID := shapeRespID()

	var wmu sync.Mutex
	started := false
	var frames int

	// write 是唯一的写出点（帧与心跳共用，必须串行）。
	write := func(event string, data []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		if !started {
			for k, v := range gateway.StreamHeaders() {
				c.Header(k, v)
			}
			c.Status(http.StatusOK)
			started = true
		}
		if event == "" && len(data) == 0 {
			return nil
		}
		_, err := c.Writer.Write(gateway.Frame(event, data))
		if flusher != nil {
			flusher.Flush()
		}
		return err
	}

	// 心跳：上游长时间不吐字时（推理模型的首帧可能要几十秒），中间的代理与客户端 SDK
	// 都按「多久没收到字节」判卡死。注释帧对解析器无副作用。
	hbStop := make(chan struct{})
	var hbOnce sync.Once
	var hbDone sync.WaitGroup
	hbDone.Add(1)
	stopHeartbeat := func() {
		hbOnce.Do(func() { close(hbStop) })
		hbDone.Wait()
	}
	defer stopHeartbeat()
	go func() {
		defer hbDone.Done()
		t := time.NewTicker(imageStreamHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-hbStop:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				wmu.Lock()
				if started {
					_, _ = c.Writer.Write([]byte(": ping\n\n"))
					if flusher != nil {
						flusher.Flush()
					}
				}
				wmu.Unlock()
			}
		}
	}()

	// 终态观测：文本累计（无 usage 时用于估算）+ 终态事件类型 + 终态 usage。
	var outText strings.Builder
	var terminal string
	var failMsg string
	var finalUsage UsageInfo

	onFrame := func(f SSEFrame) error {
		if f.Done {
			// responses 协议不发 [DONE]；上游真发了也不转给客户端（解析器会当成脏数据）。
			return nil
		}
		if len(f.Data) == 0 {
			return nil
		}
		rec.onFrame(f.Data)
		frames++
		var ev respStreamEvent
		if json.Unmarshal(f.Data, &ev) == nil {
			switch ev.Type {
			case "response.output_text.delta":
				outText.WriteString(ev.Delta)
			case "response.output_text.done":
				// 与 delta 累计交叉校验：取较大值，避免上游只发 done 不发 delta 时
				// 把输出量记成 0（那会让这次调用按"零输出"结算）。
				if len(ev.Text) > outText.Len() {
					outText.Reset()
					outText.WriteString(ev.Text)
				}
			case "response.completed", "response.incomplete":
				terminal = ev.Type
				if ev.Response != nil && len(ev.Response.Usage) > 0 {
					if u, ok := usageFromResponses(ev.Response.Usage); ok {
						finalUsage = u
					}
				}
			case "response.failed", "error":
				terminal = ev.Type
				if ev.Response != nil && ev.Response.Error != nil && ev.Response.Error.Message != "" {
					failMsg = ev.Response.Error.Message
				}
				if ev.Error != nil && ev.Error.Message != "" {
					failMsg = ev.Error.Message
				}
			}
		}
		return write(f.Event, shapeFrame(kind, req.ModelID, respID, f.Data))
	}

	res, err := streamer.StreamPath(ctx, cfg, req, path, onFrame)
	if err != nil {
		if !started && ctx.Err() != nil {
			recordAttempt(cand, ref, outcomeClientAbort, 0)
			releaseSession(c, sess, statusClientClosed, cand, "", start, "客户端断开（未收到首帧）", cm)
			c.Abort()
			return true
		}
		if started {
			recordAttempt(cand, ref, classify(0, err, ctx.Err() != nil), 0)
			var usage UsageInfo
			if res != nil {
				usage = res.Usage
			}
			billUsage, source, anomaly := buildBillingUsage(kind, usage, est, mode, billing.Usage{},
				nil, estimateTextTokens(outText.String()), false, true, 0)
			msg := redactUpstream(err.Error(), cand.Channel, ref.Key)
			if ctx.Err() == nil {
				anomaly = joinFlags([]string{anomaly, model.AnomalyStreamInterrupted})
			}
			cm.setErr(msg, callerTextStreamInterrupted, cand.Channel, ref.Key)
			settleSession(c, sess, cand, billUsage, http.StatusOK, start, "", digest(body), source, anomaly, cm)
			c.Abort()
			return true
		}
		recordAttempt(cand, ref, classify(0, err, false), 0)
		var callerErr *CallerParamError
		if errors.As(err, &callerErr) {
			cm.setErr(callerErr.Error(), callerTextParamInvalid, cand.Channel, ref.Key)
			msg := cm.errMsg
			releaseSession(c, sess, http.StatusBadRequest, cand, "", start, msg, cm)
			gateway.FailDef(c, errs.InvalidParam.WithMessage(msg))
			return true
		}
		return false
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		recordAttempt(cand, ref, classify(res.StatusCode, nil, false), res.StatusCode)
		cm.setErr(res.ErrorMsg, friendlyUpstreamStatusMessage(res.StatusCode), cand.Channel, ref.Key)
		if started {
			releaseSession(c, sess, res.StatusCode, cand, "", start, cm.errMsg, cm)
			c.Abort()
			return true
		}
		if retryableStatus(res.StatusCode) {
			return false
		}
		releaseSession(c, sess, res.StatusCode, cand, "", start, cm.errMsg, cm)
		if !failUpstreamCallerWithDetail(c, res.StatusCode, CallerMessage(res.ErrorMsg, cand.Channel, ref.Key)) {
			gateway.FailDef(c, errs.ServiceUnavailable)
		}
		return true
	}

	observed := estimateTextTokens(outText.String())

	// 终态是失败事件：上游明确告诉你这条流不成立。
	if terminal == "response.failed" || terminal == "error" {
		recordAttempt(cand, ref, outcomeUpstream, res.StatusCode)
		msg := failMsg
		if msg == "" {
			msg = "stream_failed"
		}
		cm.setErr(msg, callerTextResponseInvalid, cand.Channel, ref.Key)
		if frames > 0 {
			// 已经交付了内容：按已收结算 + stream_interrupted（与 chat 流同一口径：
			// 用户拿到了东西就不能全退，但账单要能解释为什么只算了半截）。
			billUsage, source, anomaly := buildBillingUsage(kind, finalUsage, est, mode, billing.Usage{},
				nil, observed, false, true, 0)
			anomaly = joinFlags([]string{anomaly, model.AnomalyStreamInterrupted})
			settleSession(c, sess, cand, billUsage, http.StatusOK, start, "", digest(body), source, anomaly, cm)
			c.Abort()
			return true
		}
		releaseSession(c, sess, http.StatusBadGateway, cand, res.UpstreamRequestID, start, cm.errMsg, cm)
		if !started {
			gateway.FailDef(c, errs.UpstreamBodyError)
			return true
		}
		c.Abort()
		return true
	}

	// 零帧且没有终态：上游写了响应头就断开（或在空转）。
	if frames == 0 {
		recordAttempt(cand, ref, outcomeUpstream, res.StatusCode)
		releaseSession(c, sess, http.StatusBadGateway, cand, res.UpstreamRequestID, start,
			callerTextEmptyStream, cm)
		if !started {
			gateway.FailDef(c, errs.EmptyResponse)
			return true
		}
		c.Abort()
		return true
	}

	recordAttempt(cand, ref, outcomeSuccess, res.StatusCode)
	// 没有终态事件但有内容帧：上游直接关连接是常见形态（与 chat 流一致），按成功结算。
	// usage 缺失时由 ensureUsage 退回估算并打 output_unmeasured 标记。
	billUsage, source, anomaly := buildBillingUsage(kind, finalUsage, est, mode, billing.Usage{},
		nil, observed, false, false, 0)
	cm.upstreamID = res.UpstreamRequestID
	cm.rawUsage = finalUsage.Raw
	cm.upstreamMs = int(time.Since(start).Milliseconds())
	settleSession(c, sess, cand, billUsage, res.StatusCode, start, res.UpstreamRequestID, digest(body), source, anomaly, cm)
	return true
}

// respStreamEvent 是 Responses 流式事件的判别视图（只取网关关心的字段）。
type respStreamEvent struct {
	Type     string `json:"type"`
	Delta    string `json:"delta"`
	Text     string `json:"text"`
	Response *struct {
		Usage json.RawMessage `json:"usage"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"response"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// streamImageDispatch 处理图片端点流式转发；返回 true 表示本次请求已终结（无需再 failover）。
//
// 与 streamDispatch（对话流式）**同结构、不共用**计费与采集：
//   - 对话流式按 token 结算、采集靠文本拼接；
//   - 图片流式按「实际交付张数」结算，采集只留 completed 帧原文。
//
// 强行合并会让两条链路的判定条件互相污染（例如把图片帧塞进 rec.onFrame 的文本拼接器）。
//
// 关键设计：**先交付、后结算**。与同步链路同一哲学（relay.go 的 settle 顺序注释）——
// 反过来会在客户端已断开时把一次没送达的调用记成 settled：钱扣了、图没到，
// 而调用记录显示 200 成功。
func streamImageDispatch(c *gin.Context, ctx context.Context, sess *billing.Session, cand Candidate,
	adapter Adapter, cfg *ChannelConfig, req *RelayRequest, body []byte, start time.Time,
	specUsage billing.Usage, ref KeyRef, cm *callMeta, declaredN int64) bool {

	streamer, ok := adapter.(ImageStreamer)
	if !ok {
		return false
	}
	started := false
	var wrote int64 // 已写字节数（cm.respSize）
	delivered := 0  // 成功下发的图帧数（结算口径之一）
	flusher, _ := c.Writer.(http.Flusher)
	rec := recorderOf(c)
	// 对外基址：与 rewriteMediaURLs 同一来源（site.api_base_url 优先，回落 Host）。
	base := siteurl.Base(c)

	// 写锁：心跳是**另一个 goroutine**，gin 的 ResponseWriter 不是并发安全的。
	// 两处写必须串行，否则一帧图的字节会被心跳插进中间，客户端解析直接炸。
	var wmu sync.Mutex

	// writeHead 写 SSE 响应头（幂等）。触发点有两个：
	//   1. 适配器回调「上游已接受」（P1-9）—— 首帧可能还要 90 秒，先让客户端看到 200；
	//   2. 第一帧真的到来（未实现回调的适配器走这里，行为与改造前一致）。
	writeHead := func() {
		wmu.Lock()
		defer wmu.Unlock()
		if started {
			return
		}
		// 顺序不能反：先设头再写状态码（P2-2 教训，见 streamDispatch）。
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("X-Accel-Buffering", "no")
		c.Status(http.StatusOK)
		started = true
	}

	// 心跳：SSE 注释帧（客户端与解析器都忽略，零风险）。
	//
	// 为什么必须有：Ark 接受了请求但 4K 组图可能 90 秒不出帧。中间的反向代理
	// 与客户端 SDK 都按「多久没收到字节」判空闲，静默 90 秒会被当成卡死并主动断开，
	// 于是一次真实的生成变成「客户端断开 + 全额退款 + 上游成本照付」。
	hbStop := make(chan struct{})
	var hbOnce sync.Once
	var hbDone sync.WaitGroup
	hbDone.Add(1)
	// stopHeartbeat 关闭心跳并**等它退出**。必须等：wrote 是心跳与 onFrame 共享的
	// 累加量，收尾时读它做 resp_size，若心跳还在写就是数据竞争（且会漏/多记字节）。
	stopHeartbeat := func() {
		hbOnce.Do(func() { close(hbStop) })
		hbDone.Wait()
	}
	defer stopHeartbeat()
	headerSent := func() bool {
		wmu.Lock()
		defer wmu.Unlock()
		return started
	}
	go func() {
		defer hbDone.Done()
		t := time.NewTicker(imageStreamHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-hbStop:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if !headerSent() {
					continue
				}
				wmu.Lock()
				n, werr := c.Writer.Write([]byte(": ping\n\n"))
				wrote += int64(n)
				if flusher != nil {
					flusher.Flush()
				}
				wmu.Unlock()
				if werr != nil {
					return
				}
			}
		}
	}()

	onFrame := func(f ImageFrame) error {
		writeHead()
		// 计数必须用**改写前**的事实（f.HasImage / f.URL）：base 为空时（未配
		// site.api_base_url 且 Host 不可用）不改写，但这一帧仍然有图 —— 用改写结果判
		// 「有没有图」会把它漏计成免费单。b64 帧没有 url，靠 HasImage 兜住。
		hasImage := f.HasImage || strings.TrimSpace(f.URL) != ""
		data := f.Data
		if hasImage && base != "" && strings.TrimSpace(f.URL) != "" {
			if out, ok := rewriteImageFrameURL(f.Data, base); ok {
				data = out
			}
		}
		buf := make([]byte, 0, len(data)+64)
		if f.Event != "" {
			buf = append(buf, "event: "...)
			buf = append(buf, f.Event...)
			buf = append(buf, '\n')
		}
		buf = append(buf, "data: "...)
		buf = append(buf, data...)
		buf = append(buf, '\n', '\n')
		wmu.Lock()
		n, err := c.Writer.Write(buf)
		wrote += int64(n)
		wmu.Unlock()
		if err == nil && hasImage {
			delivered++
		}
		if flusher != nil {
			flusher.Flush()
		}
		return err
	}

	// 适配器在拿到 2xx 时回调：先把头写出去，让客户端立刻看到「已开始」。
	req.OnAccepted = writeHead
	defer func() { req.OnAccepted = nil }()

	res, err := streamer.StreamImages(ctx, cfg, req, onFrame)
	// 流已结束：先停心跳再记账（wrote 是两者共享的累加量）。
	stopHeartbeat()
	if res == nil {
		// 适配器违约返回 nil：当成「零帧」处理，绝不能带着 nil 走到结算
		// （结算会按「≥1 张」兜底，等于用户为一无所获付钱）。
		res = &ImageStreamResult{}
	}
	res.Delivered = delivered

	// —— 200 但上游回的是整段 JSON（P3-2）：按普通响应交付，绝不能当空流丢弃 ——
	//
	// 上游已经出图并计费，此时判「零帧」= 用户付钱拿到 502 + 图被丢掉。
	if len(res.RawJSON) > 0 {
		return imageStreamJSONFallback(c, sess, cand, specUsage, res, body, start, ref, cm, rec, declaredN)
	}

	// —— 未开流（上游还没接受就失败）：不写 SSE 头，按普通错误处理（可 failover）——
	// 注意判据是 headerSent 而不是「有没有帧」：上游接受后我们会立刻写头（P1-9），
	// 此时即使零帧也已经无法改状态码，必须走下面的「已开流」收尾。
	if !started {
		if ctx.Err() != nil {
			recordAttempt(cand, ref, outcomeClientAbort, 0)
			releaseSession(c, sess, statusClientClosed, cand, "", start, "客户端断开（未收到首帧）", cm)
			c.Abort()
			return true
		}
		// 调用方参数错（例如该模型不支持 stream、size 非法）：换渠道不会变好，立刻 400。
		var callerErr *CallerParamError
		if errors.As(err, &callerErr) {
			cm.setErr(callerErr.Error(), callerTextParamInvalid, cand.Channel, ref.Key)
			msg := cm.errMsg
			releaseSession(c, sess, http.StatusBadRequest, cand, "", start, msg, cm)
			gateway.FailDef(c, errs.InvalidParam.WithMessage(msg))
			return true
		}
		if res != nil && (res.StatusCode < 200 || res.StatusCode >= 300) {
			recordAttempt(cand, ref, classify(res.StatusCode, nil, false), res.StatusCode)
			cm.setErr(res.ErrorMsg, friendlyUpstreamStatusMessage(res.StatusCode), cand.Channel, ref.Key)
			if retryableStatus(res.StatusCode) {
				return false
			}
			releaseSession(c, sess, res.StatusCode, cand, "", start, cm.errMsg, cm)
			if !failUpstreamCaller(c, res.StatusCode) {
				gateway.FailDef(c, errs.ServiceUnavailable)
			}
			return true
		}
		// 网络层错误（连接/超时/上游体超限）：记一次上游失败，交给 failover。
		recordAttempt(cand, ref, classify(0, err, false), 0)
		cm.setErr(errText(err), callerTextResponseInvalid, cand.Channel, ref.Key)
		return false
	}

	// —— 已开流：客户端的响应头已经发出，只能按「已交付多少」收尾 ——
	if delivered == 0 {
		// 客户端先断开（P3-3）：这不是上游违约。
		//
		// 判在「上游零数据帧」之前：客户端取消后适配器必然立刻返回 ctx 错误、
		// 一帧都没有，若按上游失败记，一次用户关页面就会给渠道记一次失败样本，
		// 反复几次就把一条健康渠道熔断；同时会把 499 说成 502「上游返回零数据帧」。
		if ctx.Err() != nil {
			recordAttempt(cand, ref, outcomeClientAbort, 0)
			releaseSession(c, sess, statusClientClosed, cand, "", start, "客户端断开（未收到图片帧）", cm)
			c.Abort()
			return true
		}
		// 一张图都没下发（上游写完头就断开 / 只回 [DONE] / 只回用量帧）。
		// 判据用 delivered 而不是 res.Frames：帧数包含心跳与用量帧，
		// 有帧不等于用户拿到了图，那种情况照样是「付了钱拿到空气」。
		// 必须 502 empty_response + 全额释放。
		recordAttempt(cand, ref, outcomeUpstream, res.StatusCode)
		releaseSession(c, sess, http.StatusBadGateway, cand, "", start,
			callerTextEmptyStream, cm)
		c.Abort()
		return true
	}

	billUsage, source, anomaly := imageStreamBillUsage(specUsage, res, declaredN)
	if err != nil {
		recordAttempt(cand, ref, classify(0, err, ctx.Err() != nil), 0)
		cm.setErr(errText(err), callerTextResponseInvalid, cand.Channel, ref.Key)
	} else {
		recordAttempt(cand, ref, outcomeSuccess, res.StatusCode)
	}
	// 采集：图片帧不能进 rec.onFrame（那是文本拼接口），必须显式写 resp_raw。
	// 不写的话 success() 的 stream 分支会回落成「空的对话聚合体」，排查时看不到张数。
	rec.noteStreamRaw(res.UsageRaw)
	cm.rawUsage = string(res.UsageRaw)
	rec.respSize = wrote
	cm.respSize = wrote
	cm.upstreamMs = int(time.Since(start).Milliseconds())
	// 状态码固定 200（SSE 头已经发出，改不了）：结算张数才是「交付了多少」的真相。
	settleSession(c, sess, cand, billUsage, http.StatusOK, start, "", digest(body), source, anomaly, cm)
	c.Abort()
	return true
}

// imageStreamJSONFallback 交付「上游 200、但报文是整段 JSON 而不是 SSE」的结果（P3-2）。
//
// 为什么不能按「零帧空流」处理：上游已经出图并计费，判零帧 = 用户付钱拿到 502 + 图被丢掉。
//
// 交付形态由「响应头是否已经发出」决定，而不是由我们的偏好决定：
//   - 已发出（适配器在拿到 2xx 时回调过 accepted）→ 包成**一帧 SSE**。此时改
//     Content-Type 已经来不及，客户端本来就是按流解析的；一帧承载完整 JSON 的 data
//     是它能拿到的最好结果，且与「上游其实支持流式、只是这一单回得短」同形。
//   - 未发出 → 按普通 JSON 200 交付，语义最准确（客户端拿到的是它请求的那份结构）。
//
// 无论哪种形态都要按实际张数计费并打 stream_json_fallback 标记：
// 这条标记是「客户端按流写、实际拿到的不是流」的唯一可筛痕迹。
func imageStreamJSONFallback(c *gin.Context, sess *billing.Session, cand Candidate,
	specUsage billing.Usage, res *ImageStreamResult, body []byte, start time.Time,
	ref KeyRef, cm *callMeta, rec *ioRecorder, declaredN int64) bool {

	raw := res.RawJSON

	// 先做语义判定：上游对「整单没出图」的表示是 **HTTP 200 + 顶层 error**
	// （审核拦截 / 服务异常）。以前这条路径只看"数得出几张"，数不出就按 1 张结算 ——
	// 于是同一份响应在同步链路是「400/502 + 全额释放」，在流式兜底却是
	// 「原样转发 + 收 1 张钱」。两条链路必须同一口径。
	out := judgeImageResponse(raw)
	if out.Verdict == imageUpstreamRejected || out.Verdict == imageUpstreamFailed {
		code, def := http.StatusBadGateway, errs.ServiceUnavailable
		if out.Verdict == imageUpstreamRejected {
			code, def = http.StatusBadRequest, errs.InvalidParam
		}
		recordAttempt(cand, ref, outcomeUpstream, code)
		// 上游原文进 call_io：对客户只回一句中性话，原文留给运营。
		// 进 usages.error_msg 的那一份必须脱敏（上游 code/message 里常带上游主机名）。
		cm.setErr(string(raw), out.UserMessage(), cand.Channel, ref.Key)
		if !c.Writer.Written() {
			c.Header("Content-Type", "application/json")
			gateway.FailDef(c, def.WithMessage(out.UserMessage()))
		} else {
			// 头已发出（客户端已收到 200）：钱一分不能收，但失败必须让客户端看得见。
			// 必须包成 SSE 帧 —— 客户端此刻按 event-stream 解析，裸 JSON 不是合法帧，
			// 合规解析器会整段丢弃，客户端只看到「一条正常结束的空流」，
			// 与「白送一次生成」同症状，且没人能从客户端侧发现。
			payload, _ := json.Marshal(map[string]any{
				"error": map[string]string{"code": "generation_failed", "message": out.UserMessage()},
			})
			buf := make([]byte, 0, len(payload)+16)
			buf = append(buf, "data: "...)
			buf = append(buf, payload...)
			buf = append(buf, '\n', '\n')
			_, _ = c.Writer.Write(buf)
			if f, ok := c.Writer.(http.Flusher); ok {
				f.Flush()
			}
		}
		releaseSession(c, sess, code, cand, "", start, cm.errMsg, cm)
		c.Abort()
		return true
	}

	n := out.Count
	source := "upstream"
	if n <= 0 {
		// 数不出 data 数组（上游换了结构）：按 1 张结算并标 estimated，
		// 让对账能认出这批记录 —— 按 0 张算等于白送一次生成。
		// 注意这只在"没有任何 error 依据"时才会走到（上面已把明确失败分流出去）。
		n = 1
		source = "estimated"
	}
	anomaly := model.AnomalyStreamJSONFallback
	// 上游多给的图不向用户收费：用户只下单了 declaredN 张。
	// 与 SSE 路径（imageStreamBillUsage）同一判据，否则同一份响应在两条出口上
	// 会算出两个价格（整段 JSON 兜底按全张数收 = 多收）。
	if capped, over := capImageCountToDeclared(n, declaredN); over {
		n = capped
		anomaly = joinFlags([]string{anomaly, model.AnomalyImageNOverDelivered})
	}

	if c.Writer.Written() {
		// 已发过 SSE 头：压成单行再包一帧（多行 JSON 直接拼进 data: 会破坏 SSE 分帧）。
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			// 走到这里说明 res.RawJSON 不是合法 JSON —— 适配器契约被破坏，
			// 但不能改成 502：头已发出，且上游确实计费了。原样发出，让客户端看到原文。
			compact.Reset()
			compact.Write(raw)
		}
		frame := make([]byte, 0, compact.Len()+16)
		frame = append(frame, "data: "...)
		frame = append(frame, compact.Bytes()...)
		frame = append(frame, '\n', '\n')
		if _, werr := c.Writer.Write(frame); werr != nil {
			// 客户端已经走了：上游成本无处追偿，按客户端断开全额释放。
			recordAttempt(cand, ref, outcomeClientAbort, 0)
			releaseSession(c, sess, statusClientClosed, cand, "", start, "客户端断开（JSON 兜底交付失败）", cm)
			c.Abort()
			return true
		}
		if f, ok := c.Writer.(http.Flusher); ok {
			f.Flush()
		}
	} else {
		c.Header("Content-Type", "application/json")
		c.Status(http.StatusOK)
		if _, werr := c.Writer.Write(raw); werr != nil {
			recordAttempt(cand, ref, outcomeClientAbort, 0)
			releaseSession(c, sess, statusClientClosed, cand, "", start, "客户端断开（JSON 兜底交付失败）", cm)
			c.Abort()
			return true
		}
	}

	recordAttempt(cand, ref, outcomeSuccess, http.StatusOK)
	if rec != nil {
		rec.noteStreamRaw(raw)
	}
	cm.rawUsage = string(raw)
	cm.respSize = int64(len(raw))
	cm.upstreamMs = int(time.Since(start).Milliseconds())
	billUsage := billing.Usage{ImageN: n}
	carrySpecFields(&billUsage, specUsage)
	settleSession(c, sess, cand, billUsage, http.StatusOK, start, "", digest(body), source, anomaly, cm)
	c.Abort()
	return true
}

// rawJSONImageCount 数「整段 JSON」里到底有几张图（`data[]` 中带 url 或 b64_json 的项）。
//
// 不用 len(data)：Ark 的整段响应里 data 项可能带 error（单张失败），那是没产出的。
func rawJSONImageCount(raw []byte) int64 {
	var probe struct {
		Data []struct {
			URL     string `json:"url"`
			B64JSON string `json:"b64_json"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return 0
	}
	var n int64
	for _, d := range probe.Data {
		if strings.TrimSpace(d.URL) != "" || strings.TrimSpace(d.B64JSON) != "" {
			n++
		}
	}
	return n
}

// imageStreamBillUsage 计算图片流式的结算张数（**唯一实现**）。
//
//	n = max(1, min(completed.usage.generated_images, 实际下发成功帧数))
//
// 为什么取 min：completed 是**上游口径**（它按生成张数收我们的钱），
// 下发帧数才是**用户实际拿到的**。两者不同时按用户拿到的收费，差额靠 anomaly 对账，
// 不转嫁给用户 —— 否则「上游生成了但流断了」会变成用户付钱买空气。
//
// 为什么下限是 1：已经开了流就说明至少交付了一张（onFrame 写过一次），
// 否则会出现「收到图却记 0 张」的免费单。
//
// 为什么这里**不夹 max_n**：结算走 imageCharge（strictLimits=false），它已按 spec.MaxN
// 钳过并标记 capped。在这里再夹一次就是第二处上限判定，运营调 max_n 后两处会不同步。
//
// 第三个返回值是 anomaly（两条口径不一致时的对账标记）。
func imageStreamBillUsage(spec billing.Usage, res *ImageStreamResult, declaredN int64) (billing.Usage, string, string) {
	var delivered, generated int64
	if res != nil {
		delivered = int64(res.Delivered)
		generated = res.GeneratedImages
	}
	// 张数规则单源（billing.ResolveImageCount）：流式把「上游报的生成数」当产出、
	// 「已下发帧数」当交付。规则细节不在这里重复，避免与同步路径分叉。
	n, partial := billing.ResolveImageCount(generated, delivered, spec.ImageN)
	// 上游多给的帧不收费：用户只下单了 declaredN 张（未写 n 时不收敛，见 capImageCountToDeclared）。
	overDelivered := false
	if capped, over := capImageCountToDeclared(n, declaredN); over {
		n, overDelivered = capped, true
	}
	u := billing.Usage{ImageN: n}
	carrySpecFields(&u, spec)
	source := "upstream"
	if generated <= 0 {
		// 上游没报张数：退化成「按已交付算」，来源标记为估算，对账要能筛出来。
		source = "estimated"
	}
	anomaly := ""
	if partial {
		anomaly = model.AnomalyStreamPartialDelivered
	}
	if overDelivered {
		anomaly = joinFlags([]string{anomaly, model.AnomalyImageNOverDelivered})
	}
	return u, source, anomaly
}
