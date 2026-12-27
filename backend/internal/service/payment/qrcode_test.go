package payment

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"lingdong-api/internal/pkg/netguard"
)

// TestResolveQRForOfficialProtocolsNeverFetch 官方直连的二维码必须是「零出站」。
//
// 这是支付宝上线即故障的回归点：`qr_code` 是 `https://qr.alipay.com/...`，
// 按 scheme 嗅探会被当成图片地址去拉，拿回 HTML 后被拒 → 前端显示「二维码已失效」。
// 这里把 qrClient 换成会 panic 的实现：只要真的发起了请求，用例立刻炸。
func TestResolveQRForOfficialProtocolsNeverFetch(t *testing.T) {
	prev := qrClient
	qrClient = func(timeout time.Duration, p netguard.Policy, hops int) *http.Client {
		t.Fatal("官方直连的二维码不应发起任何网络请求")
		return nil
	}
	defer func() { qrClient = prev }()

	cases := []struct {
		protocol Protocol
		ref      string
	}{
		{ProtocolAlipay, "https://qr.alipay.com/bax0123456789"},
		{ProtocolWxpay, "weixin://wxpay/bizpayurl?pr=abc"},
	}
	for _, c := range cases {
		payload, err := ResolveQRFor(context.Background(), c.protocol, c.ref)
		if err != nil {
			t.Fatalf("%s 应直接返回内容型: %v", c.protocol, err)
		}
		if payload.Mode != QRModeContent {
			t.Fatalf("%s 的二维码模式应为 content，实际 %s", c.protocol, payload.Mode)
		}
		if payload.Content != c.ref {
			t.Fatalf("%s 的内容应原样返回，实际 %q", c.protocol, payload.Content)
		}
		if payload.DataURL != "" {
			t.Fatalf("%s 不应产生 data_url（说明拉了图）", c.protocol)
		}
	}
}

// TestResolveQRForEmptyAndLegacyEmpty 空值返回 none；未知协议保持旧的嗅探行为。
func TestResolveQRForEmptyAndLegacyEmpty(t *testing.T) {
	p, err := ResolveQRFor(context.Background(), ProtocolAlipay, "   ")
	if err != nil || p.Mode != QRModeNone {
		t.Fatalf("空 qr_ref 应返回 none，实际 %+v / %v", p, err)
	}
	// 未知协议 + 非 http 前缀：仍是内容型（等价改造前的行为）。
	p2, err := ResolveQRFor(context.Background(), "", "weixin://wxpay/bizpayurl?pr=x")
	if err != nil || p2.Mode != QRModeContent {
		t.Fatalf("非 http 前缀应返回 content，实际 %+v / %v", p2, err)
	}
}

// withQRTestSeams 在用例期间把取码出网策略放开回环并替换两个客户端注入点。
func withQRTestSeams(t *testing.T, probe, follow func() *http.Client) {
	t.Helper()
	prevPolicy, prevProbe, prevClient := qrOutboundPolicy, qrProbeClient, qrClient
	qrOutboundPolicy = netguard.Policy{AllowLoopback: true}
	qrProbeClient = func(time.Duration, netguard.Policy) *http.Client { return probe() }
	qrClient = func(time.Duration, netguard.Policy, int) *http.Client { return follow() }
	t.Cleanup(func() {
		qrOutboundPolicy, qrProbeClient, qrClient = prevPolicy, prevProbe, prevClient
	})
}

// noRedirectClient 返回独立客户端（不修改 srv.Client() 共享指针，避免影响其他注入点）。
func noRedirectClient(srv *httptest.Server) *http.Client {
	return &http.Client{
		Transport: srv.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// followClient 返回会正常跟随重定向的独立客户端（独立 Transport 连接池同 srv）。
func followClient(srv *httptest.Server) *http.Client {
	return &http.Client{Transport: srv.Client().Transport}
}

// TestResolveQRForXunhuProbeExtractsContent 守 302 Location.data 直出内容：
// 只发一次不跟随重定向的请求，不再请求 PNG，前端拿到的是 mode=content。
func TestResolveQRForXunhuProbeExtractsContent(t *testing.T) {
	var hits atomic.Int32
	content := "weixin://wxpay/bizpayurl?pr=testABC123"
	loc := "https://api.xunhupay.com/qrcode/x.html?data=" + base64.StdEncoding.EncodeToString([]byte(content))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Location", loc)
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	withQRTestSeams(t,
		func() *http.Client { return noRedirectClient(srv) },
		func() *http.Client {
			t.Fatal("探针命中内容后不应再走拉图客户端")
			return nil
		},
	)
	payload, err := ResolveQRFor(context.Background(), ProtocolXunhuPay, srv.URL+"/qrcode_v3?id=1")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if payload.Mode != QRModeContent || payload.Content != content || payload.DataURL != "" {
		t.Fatalf("应返回内容型，实际 %+v", payload)
	}
	if hits.Load() != 1 {
		t.Fatalf("应只请求一次上游，实际 %d 次", hits.Load())
	}
}

// TestResolveQRForXunhuFallbackToImageWhenNoData 守 302 无 data 时回退原拉图路径。
func TestResolveQRForXunhuFallbackToImageWhenNoData(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nfakepngdata")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/qrcode":
			w.Header().Set("Location", "/img.png")
			w.WriteHeader(http.StatusFound)
		case "/img.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	withQRTestSeams(t,
		func() *http.Client { return noRedirectClient(srv) },
		func() *http.Client { return followClient(srv) },
	)
	payload, err := ResolveQRFor(context.Background(), ProtocolXunhuPay, srv.URL+"/qrcode")
	if err != nil {
		t.Fatalf("回退拉图失败: %v", err)
	}
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	if payload.Mode != QRModeImage || payload.DataURL != want {
		t.Fatalf("应回退为图片型，实际 %+v", payload)
	}
}

// TestResolveQRForXunhuRejectsUnsafeContent 守 data 解出非白名单 scheme 时回退拉图，不当内容下发。
func TestResolveQRForXunhuRejectsUnsafeContent(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nfakepngdata")
	var probeHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/qrcode" {
			probeHits.Add(1)
			if probeHits.Load() == 1 {
				loc := "/qr.html?data=" + base64.StdEncoding.EncodeToString([]byte("javascript:alert(1)"))
				w.Header().Set("Location", loc)
				w.WriteHeader(http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
			return
		}
		if r.URL.Path == "/qr.html" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	withQRTestSeams(t,
		func() *http.Client { return noRedirectClient(srv) },
		func() *http.Client { return followClient(srv) },
	)
	payload, err := ResolveQRFor(context.Background(), ProtocolXunhuPay, srv.URL+"/qrcode")
	if err != nil {
		t.Fatalf("应回退拉图成功: %v", err)
	}
	if payload.Mode != QRModeImage || payload.Content != "" {
		t.Fatalf("不安全的 data 不得当内容下发，实际 %+v", payload)
	}
}

// TestResolveQRForRetriesOnceOnTransientError 守传输/5xx 失败重试一次。
func TestResolveQRForRetriesOnceOnTransientError(t *testing.T) {
	content := "weixin://wxpay/bizpayurl?pr=retryOK"
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		loc := "https://api.xunhupay.com/qrcode/x.html?data=" + base64.StdEncoding.EncodeToString([]byte(content))
		w.Header().Set("Location", loc)
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	withQRTestSeams(t,
		func() *http.Client { return noRedirectClient(srv) },
		func() *http.Client { return followClient(srv) },
	)
	payload, err := ResolveQRFor(context.Background(), ProtocolXunhuPay, srv.URL+"/qrcode")
	if err != nil || payload.Content != content {
		t.Fatalf("应重试一次后成功，实际 %+v / %v", payload, err)
	}
	if hits.Load() != 2 {
		t.Fatalf("应恰好重试一次（共 2 次），实际 %d 次", hits.Load())
	}
}

// TestResolveQRForUpstreamUnavailableAfterRetry 守两次都失败返回可重试哨兵，而非内容/图片错误。
func TestResolveQRForUpstreamUnavailableAfterRetry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	withQRTestSeams(t,
		func() *http.Client { return noRedirectClient(srv) },
		func() *http.Client { return followClient(srv) },
	)
	_, err := ResolveQRFor(context.Background(), ProtocolXunhuPay, srv.URL+"/qrcode")
	if !errors.Is(err, ErrQRUpstreamUnavailable) {
		t.Fatalf("应返回 ErrQRUpstreamUnavailable，实际 %v", err)
	}
}

// TestResolveQRForBlockedURLIsNotRetried 守地址被守卫拒绝时直接失败、不重试。
func TestResolveQRForBlockedURLIsNotRetried(t *testing.T) {
	prevPolicy, prevProbe, prevClient := qrOutboundPolicy, qrProbeClient, qrClient
	t.Cleanup(func() { qrOutboundPolicy, qrProbeClient, qrClient = prevPolicy, prevProbe, prevClient })
	qrOutboundPolicy = netguard.Policy{} // 默认拒绝回环
	qrProbeClient = func(time.Duration, netguard.Policy) *http.Client {
		t.Fatal("被守卫拒绝的地址不应发起请求")
		return nil
	}
	qrClient = func(time.Duration, netguard.Policy, int) *http.Client {
		t.Fatal("被守卫拒绝的地址不应发起请求")
		return nil
	}
	_, err := ResolveQRFor(context.Background(), ProtocolXunhuPay, "http://127.0.0.1:9/qrcode")
	if !errors.Is(err, ErrQRBlocked) {
		t.Fatalf("应返回 ErrQRBlocked，实际 %v", err)
	}
}

func TestQRContentFromLocation(t *testing.T) {
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	cases := []struct {
		name   string
		loc    string
		want   string
		wantOK bool
	}{
		{"微信内容", "https://api.xunhupay.com/qrcode/x.html?data=" + enc("weixin://wxpay/bizpayurl?pr=abc"), "weixin://wxpay/bizpayurl?pr=abc", true},
		{"https内容", "https://x/q?data=" + enc("https://qr.alipay.com/bax0123456789"), "https://qr.alipay.com/bax0123456789", true},
		{"无data", "https://x/q?foo=bar", "", false},
		{"非法base64", "https://x/q?data=!!!", "", false},
		{"非法scheme", "https://x/q?data=" + enc("javascript:alert(1)"), "", false},
		{"空Location", "", "", false},
	}
	for _, c := range cases {
		got, ok := qrContentFromLocation(c.loc)
		if ok != c.wantOK || got != c.want {
			t.Fatalf("%s: got (%q,%v)，期望 (%q,%v)", c.name, got, ok, c.want, c.wantOK)
		}
	}
}
