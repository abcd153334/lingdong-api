package relay

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/service/billing"
)

// errText 取错误文案（nil 安全），供脱敏与落库使用。
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// callAdapter 按端点语义调用适配器（**显式列表，无 default**）。
//
// 曾经是 `default: a.Chat(...)`：新增端点漏登记时会**静默**把请求当对话发到
// /v1/chat/completions —— 渠道返回 200，账单按 chat 算，只有一条 warn 日志。
// 现在落成 ConfigError（不计渠道健康、不重试、逐次打 Error），把"看起来通了、
// 钱算错了"变成一条响亮的配置错误。
func callAdapter(ctx context.Context, a Adapter, kind endpointKind, cfg *ChannelConfig, req *RelayRequest) (*RelayResponse, error) {
	switch kind {
	case kindChat, kindMessages, kindGeminiGenerate:
		return a.Chat(ctx, cfg, req)
	case kindCompletions:
		return a.Completions(ctx, cfg, req)
	case kindEmbeddings, kindGeminiEmbedContent:
		return a.Embeddings(ctx, cfg, req)
	default:
		return nil, &ConfigError{
			Scope: "网关端点实现缺失",
			Field: "endpoint_kind",
			Msg:   "端点 " + kindLabel(kind) + " 没有对应的适配器方法（callAdapter 缺登记）",
		}
	}
}

// settleSession 结算成功调用：按上游 usage 复核计费并落终态（先落账后回响应）。
// 失败重试 2 次（幂等由 usages.status + 流水唯一索引双保险）；最终失败必须留 Error 日志，交由回收任务兜底。
func settleSession(c *gin.Context, sess *billing.Session, cand Candidate, usage billing.Usage, status int,
	start time.Time, upstreamID, reqDigest, source, anomaly string, cm *callMeta) {
	recordChannel(cand, true)
	// 真实记录已产生：预检层的兜底记录必须让位（否则同一次调用会写两条）。
	markUsageRecorded(c)
	if cm == nil {
		cm = &callMeta{}
	}
	if upstreamID == "" {
		upstreamID = cm.upstreamID
	}
	// 成功响应原文进 call_io（流式由采集器自己拼最终文本）。
	if rec := recorderOf(c); rec != nil {
		rec.respSize = cm.respSize
		rec.success(cm.respBody, cm.respCType)
	}
	// 统一任务内核已预扣与结算：无网关会话时只保留渠道健康与调用证据。
	if sess == nil {
		return
	}
	in := billing.SettleInput{
		StatusCode: status, ChannelID: cand.Channel.ID, AdapterID: cand.AdapterID,
		ChannelKeyID:      cm.keyID,
		UpstreamRequestID: upstreamID,
		UpstreamMs:        upstreamMsOf(start, cm),
		Attempts:          cm.attempts,
		FirstTokenMs:      cm.firstTokenMs,
		RequestDigest:     reqDigest, Usage: usage, UsageSource: source,
		// 尺寸解释产生的标记只记在 cm.anomaly 上（档位未配价 / 张数夹紧 / 面积越窗…）。
		// 不并进来，它们就只会在"失败释放"路径落库，成功结算全丢 —— 而成功单
		// 恰恰是最需要解释"为什么按这一档收"的那批。
		Anomaly:  joinFlags([]string{anomaly, cm.anomaly}),
		RawUsage: cm.rawUsage, CallKind: cm.callKind, UpstreamSpec: cm.upstreamSpec,
		// 失败但已结算的场景（流式中断）必须留下原因，
		// 否则这条记录在账单上是完美成功，无法解释「用户只拿到半条流」。
		ErrorMsg: cm.errMsg,
	}
	// 账务上下文必须与请求生命周期解耦：客户端断流时 c.Request.Context() 已取消，
	// 而"这一单到底收了多少"不能取决于客户端还在不在。billing 内部也做了
	// WithoutCancel，但那是跨包约定 —— 这里显式写一次，改动 billing 时不会静默丢结算。
	settleCtx, cancelSettle := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 10*time.Second)
	defer cancelSettle()
	// 先留交付证据：Settle 可能失败并回滚，但上游已经产出内容时不能再按
	// “无证据孤儿”退款。MarkDelivery 独立短事务，不改终态。
	evidenceCtx, cancelEvidence := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 3*time.Second)
	if err := billingService().MarkDelivery(evidenceCtx, sess.UsageID, upstreamID, source, status); err != nil {
		metrics.Inc(metrics.NameUsageMarkDeliveryFailed, "reason", "db")
		logger.L().Warn("交付证据落库失败（主结算继续）",
			zap.Uint64("usage_id", sess.UsageID), zap.String("upstream_id", upstreamID), zap.Error(err))
	}
	cancelEvidence()
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		_, err = billingService().Settle(settleCtx, sess, in)
		if err == nil {
			return
		}
		// 会话已关闭 = 这一单已经被别人结过（回收任务抢先 / 迟到补结 / 重复调用）。
		// 绝不能静默：它正是「用户拿到结果、账单却停在估算额」的唯一出口，
		// 不落痕就永远查不出是谁先结的、结成了多少。
		if errors.Is(err, billing.ErrSessionClosed) {
			metrics.Inc(metrics.NameUsageSettleClosed, "phase", "settle")
			logger.L().Warn("结算会话已关闭（已被回收/迟到补结抢先）",
				zap.Bool("billing_session_closed", true),
				zap.Uint64("usage_id", sess.UsageID),
				zap.Uint64("user_id", sess.UserID),
				zap.Int("http_status", status),
				zap.String("usage_source", source))
			return
		}
		time.Sleep(time.Duration(50*(attempt+1)) * time.Millisecond)
	}
	logger.L().Error("计费结算失败（等待回收任务兜底）",
		zap.Bool("billing_settle_failed", true),
		zap.Uint64("usage_id", sess.UsageID),
		zap.Uint64("user_id", sess.UserID),
		zap.Uint64("key_id", sess.KeyID),
		zap.Uint64("channel_id", in.ChannelID),
		zap.String("adapter", in.AdapterID),
		zap.String("usage_source", source),
		zap.Int64("prompt_tokens", usage.PromptTokens),
		zap.Int64("completion_tokens", usage.CompletionTokens),
		zap.Error(err))
}

// upstreamMsOf 返回本次请求「最后一次上游调用」的耗时。
//
// 优先用采集到的较大值：终局失败路径的调用方传的是 time.Now()（拿不到最后一次 start），
// 直接算会恒为 0，而 cm.upstreamMs 在循环里已经被填成真实的最后一次耗时。
func upstreamMsOf(start time.Time, cm *callMeta) int {
	v := 0
	if !start.IsZero() {
		v = int(time.Since(start).Milliseconds())
	}
	if cm != nil && cm.upstreamMs > v {
		v = cm.upstreamMs
	}
	if v < 0 {
		return 0
	}
	return v
}

// releaseSession 释放冻结（失败/取消/超时/耗尽），charge=0。
// adapterMissReason 返回适配器不可用的可读原因（负缓存里带着，取不到时给兜底文案）。
func adapterMissReason(id string) string {
	if err := AdapterResolveReason(id); err != nil {
		return err.Error()
	}
	return "适配器未注册：" + id
}

func releaseSession(c *gin.Context, sess *billing.Session, status int, cand Candidate, upstreamID string,
	start time.Time, errMsg string, cm *callMeta) {
	var channelID uint64
	var adapterID string
	if cand.Channel != nil {
		channelID, adapterID = cand.Channel.ID, cand.AdapterID
	}
	if cm == nil {
		cm = &callMeta{}
	}
	markUsageRecorded(c)
	// 上游错误原文进 call_io：列表里的 error_msg 只有 500 字符，排障时经常不够。
	if rec := recorderOf(c); rec != nil && len(cm.respErr) > 0 {
		rec.failure(cm.respErr)
	}
	// 统一任务内核已预扣：无网关会话时不触碰网关账本，释放由任务内核负责。
	if sess == nil {
		return
	}
	// 统一走 ReleaseByUsageID：冻结额以账本（freeze 流水）为准，不依赖手里这个
	// Session 是否还新鲜。调用方 27 处签名不变，差异只在实现。
	released, err := billingService().ReleaseByUsageID(context.WithoutCancel(c.Request.Context()), sess.UsageID, billing.SettleInput{
		StatusCode: status, ChannelID: channelID, AdapterID: adapterID,
		ChannelKeyID:      cm.keyID,
		UpstreamRequestID: upstreamID, UpstreamMs: upstreamMsOf(start, cm),
		Attempts: cm.attempts, FirstTokenMs: cm.firstTokenMs,
		ErrorMsg: errMsg, UsageSource: "none", CallKind: cm.callKind, Anomaly: cm.anomaly,
	})
	if !released && err == nil {
		// 已被结算/回收抢先（幂等成功）：这里不再动钱，但必须留痕。
		metrics.Inc(metrics.NameUsageSettleClosed, "phase", "release")
		logger.L().Warn("释放会话已关闭（已被结算/回收抢先）",
			zap.Bool("billing_session_closed", true),
			zap.Uint64("usage_id", sess.UsageID),
			zap.Uint64("user_id", sess.UserID),
			zap.Int("http_status", status))
	} else if err != nil {
		logger.L().Error("预扣释放失败（等待回收任务兜底）",
			zap.Bool("billing_release_failed", true),
			zap.Uint64("usage_id", sess.UsageID),
			zap.Uint64("user_id", sess.UserID),
			zap.Uint64("key_id", sess.KeyID),
			zap.Int("http_status", status),
			zap.Error(err))
	}
}

// guardFreezeOnPanic 是 Freeze 之后的 panic 兜底，必须直接 defer 调用。
//
// 它只做一件事：把这次冻结退回去，然后把 panic 原样抛回 middleware.Recover
// （保留 500 与完整堆栈）。守卫自身再套一层 recover —— 释放过程中再 panic
// 绝不能把真正的业务 panic 吞掉，那会变成"静默 200 + 账没退"。
func guardFreezeOnPanic(c *gin.Context, sess *billing.Session) {
	r := recover()
	if r == nil {
		return
	}
	func() {
		defer func() { _ = recover() }()
		// 让 PreflightRecorder 不再补一条"预检失败"记录：这次请求已经真实冻结过。
		markUsageRecorded(c)
		logger.L().Error("网关请求 panic，正在释放预扣",
			zap.Bool("billing_panic_release", true),
			zap.Uint64("usage_id", sess.UsageID),
			zap.Uint64("user_id", sess.UserID),
			zap.Any("panic", r))
		ctx := context.WithoutCancel(c.Request.Context())
		if _, err := billingService().ReleaseByUsageID(ctx, sess.UsageID, billing.SettleInput{
			StatusCode: 500, ErrorMsg: "内部错误（panic），已全额释放", UsageSource: "none",
			CallKind: CallKindSync,
		}); err != nil {
			metrics.Inc(metrics.NameTaskSettleFailures, "stage", "panic_release")
			logger.L().Error("panic 后释放预扣失败（等待回收任务兜底）",
				zap.Bool("billing_release_failed", true),
				zap.Uint64("usage_id", sess.UsageID), zap.Error(err))
			return
		}
		metrics.Inc(metrics.NameUsageSettleClosed, "phase", "panic")
	}()
	panic(r)
}

func retryableStatus(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}
