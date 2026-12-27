package payment

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"lingdong-api/internal/pkg/netguard"
)

// 二维码获取的限额与重试。
const (
	// maxQRBytes 是单张二维码图片的上限：正常二维码 5–20KB，512KB 足够且能防超大响应。
	maxQRBytes = 512 << 10
	// qrFetchTimeout 是跟随重定向拉图的总超时（含最多 2 跳）。
	qrFetchTimeout = 8 * time.Second
	// qrProbeTimeout 是「不跟随重定向探测二维码内容」的超时。
	qrProbeTimeout = 8 * time.Second
	// qrMaxRedirects 是允许的重定向跳数（CDN 常见一跳，留一跳余量）。
	qrMaxRedirects = 2
	// qrRetryBackoff 是取码失败后唯一一次重试前的等待。
	qrRetryBackoff = 250 * time.Millisecond
	// qrContentMaxLen 是从 302 Location.data 解出的二维码内容长度上限。
	qrContentMaxLen = 512
)

var (
	// ErrQRBlocked 表示 qr_ref 地址非法或被出网守卫拒绝：重试不会恢复（映射 410）。
	ErrQRBlocked = errors.New("payment: 二维码地址不被允许")
	// ErrQRUpstreamUnavailable 表示取码时支付服务暂时不可用（DNS/连接/超时/非 2xx/响应非法），可重试（映射 503）。
	ErrQRUpstreamUnavailable = errors.New("payment: 支付服务暂不可用")
	// errQRBodyInvalid 是内部哨兵：上游响应不是合格图片（HTML 错误页等）。
	errQRBodyInvalid = errors.New("二维码响应不是有效图片")
)

// QRMode 表示 qr_ref 的形态，前端据此选择渲染方式。
type QRMode string

const (
	// QRModeImage：qr_ref 是图片地址，后端已代理成 data URL。
	QRModeImage QRMode = "image"
	// QRModeContent：二维码内容原值（如 weixin://xxx），由前端渲染成矢量二维码。
	QRModeContent QRMode = "content"
	// QRModeNone：没有二维码（易支付这类跳转式收银台）。
	QRModeNone QRMode = "none"
)

// QRPayload 是二维码展示数据。
type QRPayload struct {
	Mode    QRMode `json:"mode"`
	DataURL string `json:"data_url,omitempty"`
	Content string `json:"content,omitempty"`
}

// qrOutboundPolicy 是取码出网策略（测试注入回环用；生产恒为仅公网）。
var qrOutboundPolicy = netguard.Policy{}

// qrClient 是拉图客户端的**测试注入点**，生产恒为「公网 + 限 2 跳」。
var qrClient = func(timeout time.Duration, p netguard.Policy, hops int) *http.Client {
	return netguard.ClientWithRedirects(timeout, p, hops)
}

// qrProbeClient 是「不跟随重定向探测」的客户端注入点，生产恒为仅公网 + 禁重定向。
var qrProbeClient = func(timeout time.Duration, p netguard.Policy) *http.Client {
	return netguard.Client(timeout, p)
}

// ResolveQRFor 按协议决定 qr_ref 的形态。
//
// 为什么必须按协议而不是嗅探 scheme：支付宝当面付返回的 `qr_code` 是
// `https://qr.alipay.com/xxx` —— 它长得像图片地址，实际是**二维码内容**。
// 按 scheme 判断会去拉它，拿回一段 HTML，被 allowedImageType 拒绝后
// 前端拿不到二维码，支付宝 100% 不可用。
//
// 微信 Native 的 `code_url`（`weixin://wxpay/bizpayurl?pr=...`）同样是内容型。
//
// 虎皮椒（xunhupay）的 `url_qrcode` 是一个会 302 到二维码图片的地址：
// 其 302 Location 的 `data` 参数携带了原始二维码内容（base64）。先做一次
// **不跟随重定向** 的探测尝试取出内容，失败则回退到原来的「跟随重定向拉图」，
// 两条路径对调用方都是同一个 QRPayload。
func ResolveQRFor(ctx context.Context, protocol Protocol, qrRef string) (*QRPayload, error) {
	qrRef = strings.TrimSpace(qrRef)
	if qrRef == "" {
		return &QRPayload{Mode: QRModeNone}, nil
	}
	// 官方直连的 qr_ref 一律是**内容**：零网络请求是硬要求，
	// 否则既多一个失败模式，又会把用户可见的支付链接发到第三方域名上去。
	switch protocol {
	case ProtocolWxpay, ProtocolAlipay:
		return &QRPayload{Mode: QRModeContent, Content: qrRef}, nil
	}
	if !strings.HasPrefix(strings.ToLower(qrRef), "http://") &&
		!strings.HasPrefix(strings.ToLower(qrRef), "https://") {
		// 内容型（weixin:// 等）：交给前端渲染。
		return &QRPayload{Mode: QRModeContent, Content: qrRef}, nil
	}
	if err := netguard.ValidateURL(qrRef, qrOutboundPolicy); err != nil {
		return nil, ErrQRBlocked
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(qrRetryBackoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		payload, err := resolveURLQROnce(ctx, protocol, qrRef)
		if err == nil {
			return payload, nil
		}
		lastErr = err
		// 只有「支付服务暂时不可用」值得重试；地址被拒/上下文取消立即返回。
		if !errors.Is(err, ErrQRUpstreamUnavailable) || ctx.Err() != nil {
			return nil, err
		}
	}
	return nil, lastErr
}

// resolveURLQROnce 执行一次解析尝试：虎皮椒先探测 302 内容，未命中则拉图。
func resolveURLQROnce(ctx context.Context, protocol Protocol, raw string) (*QRPayload, error) {
	if protocol == ProtocolXunhuPay {
		payload, handled, err := probeXunhuQRContent(ctx, raw)
		if err != nil {
			return nil, err
		}
		if handled {
			return payload, nil
		}
	}
	return fetchQRImage(ctx, raw)
}

// probeXunhuQRContent 尝试用「不跟随重定向」的一次请求取出二维码内容。
//
// 返回值 handled=false 表示上游是 3xx 但 Location 没有可用的 data 参数，
// 调用方应回退到跟随重定向拉图（不视为错误）。
func probeXunhuQRContent(ctx context.Context, raw string) (*QRPayload, bool, error) {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, true, ErrQRBlocked
	}
	req.Header.Set("User-Agent", "lingdong-api/payment")

	resp, err := qrProbeClient(qrProbeTimeout, qrOutboundPolicy).Do(req)
	if err != nil {
		observePayUpstream("qr_probe", start, err, 0)
		return nil, true, qrTransportFail(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if content, ok := qrContentFromLocation(resp.Header.Get("Location")); ok {
			observePayUpstream("qr_probe", start, nil, 0)
			return &QRPayload{Mode: QRModeContent, Content: content}, true, nil
		}
		// 上游改了跳转形态或没有 data 参数：交给图片路径，探针不记指标避免污染成功率。
		return nil, false, nil
	}
	if resp.StatusCode == http.StatusOK {
		body, ctype, err := readQRImage(resp)
		if err != nil {
			ierr := qrInvalidFail(errQRBodyInvalid)
			observePayUpstream("qr_probe", start, ierr, 0)
			return nil, true, ierr
		}
		observePayUpstream("qr_probe", start, nil, 0)
		return &QRPayload{
			Mode:    QRModeImage,
			DataURL: "data:" + ctype + ";base64," + base64.StdEncoding.EncodeToString(body),
		}, true, nil
	}
	observePayUpstream("qr_probe", start, nil, resp.StatusCode)
	return nil, true, qrStatusFail(resp.StatusCode)
}

// fetchQRImage 拉取图片并校验类型与大小（虎皮椒回退路径与其他 URL 型 qr_ref 的通用路径）。
//
// 为什么不直接把上游地址给前端当 <img src>：
//  1. 上游可能做 Referer 防盗链，浏览器直接加载会 403 裂图；
//  2. 站点是 HTTPS 而上游图片是 HTTP 时，浏览器按混合内容直接拦截；
//  3. <img> 无法携带 Authorization 头（本项目是 Bearer 鉴权，不是 Cookie）。
//
// 用 base64 data URL 而不是二进制代理，是因为 data URL 对前端零成本（img src 直接用），
// 而二维码只有 10–30KB，收银台弹窗一次性使用。
func fetchQRImage(ctx context.Context, raw string) (*QRPayload, error) {
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, ErrQRBlocked
	}
	req.Header.Set("User-Agent", "lingdong-api/payment")

	resp, err := qrClient(qrFetchTimeout, qrOutboundPolicy, qrMaxRedirects).Do(req)
	if err != nil {
		observePayUpstream("qr_image", start, err, 0)
		return nil, qrTransportFail(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		observePayUpstream("qr_image", start, nil, resp.StatusCode)
		return nil, qrStatusFail(resp.StatusCode)
	}
	body, ctype, err := readQRImage(resp)
	if err != nil {
		ierr := qrInvalidFail(err)
		observePayUpstream("qr_image", start, ierr, 0)
		return nil, ierr
	}
	observePayUpstream("qr_image", start, nil, 0)
	return &QRPayload{
		Mode:    QRModeImage,
		DataURL: "data:" + ctype + ";base64," + base64.StdEncoding.EncodeToString(body),
	}, nil
}

// readQRImage 读取并校验图片响应（大小上限 + content-type 白名单）。
func readQRImage(resp *http.Response) ([]byte, string, error) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxQRBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("读取二维码响应失败: %w", err)
	}
	if len(body) == 0 || len(body) > maxQRBytes {
		return nil, "", errQRBodyInvalid
	}
	ctype := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	if !allowedImageType(ctype) {
		// 上游返回的不是图片（可能是 HTML 错误页），不能当图片下发。
		return nil, "", errQRBodyInvalid
	}
	return body, ctype, nil
}

// qrContentFromLocation 从虎皮椒 302 的 Location 中解析原始二维码内容。
//
// 只取 data 参数并做严格校验（base64 可解码、长度 8–512、可打印 ASCII、已知 scheme）：
// 这是上游私有参数而非公开契约，任何一项不满足都返回 false 回退到拉图，
// 不允许把未知字符串当二维码内容交给前端渲染。
func qrContentFromLocation(loc string) (string, bool) {
	loc = strings.TrimSpace(loc)
	if loc == "" {
		return "", false
	}
	u, err := url.Parse(loc)
	if err != nil {
		return "", false
	}
	raw := strings.TrimSpace(u.Query().Get("data"))
	if raw == "" {
		return "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(raw)
		if err != nil {
			return "", false
		}
	}
	if len(decoded) < 8 || len(decoded) > qrContentMaxLen {
		return "", false
	}
	for _, b := range decoded {
		if b < 0x20 || b > 0x7e {
			return "", false
		}
	}
	content := strings.TrimSpace(string(decoded))
	lower := strings.ToLower(content)
	for _, prefix := range []string{"weixin://", "alipays://", "alipay://", "https://", "http://"} {
		if strings.HasPrefix(lower, prefix) {
			return content, true
		}
	}
	return "", false
}

// allowedImageType 是允许的图片类型白名单。
//
// **排除 svg**：svg 可以内嵌 <script>，作为 data URL 内联到页面里等于给上游一个 XSS 入口。
func allowedImageType(ctype string) bool {
	switch ctype {
	case "image/png", "image/jpeg", "image/jpg", "image/gif", "image/webp":
		return true
	}
	return false
}
