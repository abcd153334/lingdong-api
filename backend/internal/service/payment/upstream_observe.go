package payment

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"lingdong-api/internal/pkg/metrics"
)

// 支付出网指标的结果标签值域必须封闭：标签基数即内存，不能塞原始错误文本。
// 取值：ok / timeout / canceled / dns / tls / connect / network / status / invalid。
func classifyTransportStage(err error) string {
	if err == nil {
		return "ok"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "timeout"
	}
	s := strings.ToLower(err.Error())
	switch {
	case strings.Contains(s, "no such host"),
		strings.Contains(s, "server misbehaving"),
		strings.Contains(s, "lookup "):
		return "dns"
	case strings.Contains(s, "certificate"),
		strings.Contains(s, "x509"),
		strings.Contains(s, "tls:"):
		return "tls"
	case strings.Contains(s, "connection refused"),
		strings.Contains(s, "connection reset"),
		strings.Contains(s, "connect: "):
		return "connect"
	default:
		return "network"
	}
}

// upstreamResult 把一次出网调用的错误归一成封闭枚举。
func upstreamResult(err error, status int) string {
	if err == nil {
		if status != 0 && (status < 200 || status >= 300) {
			return "status"
		}
		return "ok"
	}
	var qre *qrUpstreamError
	if errors.As(err, &qre) {
		return qre.stage
	}
	return classifyTransportStage(err)
}

// observePayUpstream 记录一次支付渠道出网调用。
// op 值域：create / query / qr_probe / qr_image。
func observePayUpstream(op string, start time.Time, err error, status int) {
	metrics.Observe(metrics.NamePayUpstreamDuration, time.Since(start).Seconds(), "op", op)
	metrics.Inc(metrics.NamePayUpstreamTotal, "op", op, "result", upstreamResult(err, status))
}

// qrUpstreamError 携带失败阶段，供指标与日志区分「DNS 挂了」还是「上游返回异常」。
type qrUpstreamError struct {
	stage string
	err   error
}

func (e *qrUpstreamError) Error() string { return e.err.Error() }

// Unwrap 保留 ErrQRUpstreamUnavailable 哨兵与底层原因，便于调用方 errors.Is 判断。
func (e *qrUpstreamError) Unwrap() error { return e.err }

func qrTransportFail(cause error) error {
	return &qrUpstreamError{
		stage: classifyTransportStage(cause),
		err:   fmt.Errorf("%w: %v", ErrQRUpstreamUnavailable, cause),
	}
}

func qrStatusFail(status int) error {
	return &qrUpstreamError{
		stage: "status",
		err:   fmt.Errorf("%w: HTTP %d", ErrQRUpstreamUnavailable, status),
	}
}

func qrInvalidFail(cause error) error {
	return &qrUpstreamError{
		stage: "invalid",
		err:   fmt.Errorf("%w: %v", ErrQRUpstreamUnavailable, cause),
	}
}
