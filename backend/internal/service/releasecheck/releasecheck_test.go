package releasecheck

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"lingdong-api/internal/conf"
)

// setManifestURL 写配置并在用例结束后清空（conf.System 是进程级单例）。
func setManifestURL(t *testing.T, url string) {
	t.Helper()
	raw, err := json.Marshal(url)
	if err != nil {
		t.Fatal(err)
	}
	conf.System().Set(ConfigKey, raw)
	t.Cleanup(func() {
		conf.System().Reload(map[string]json.RawMessage{})
	})
}

// newTestService 返回一个把 SSRF 校验替换为空实现的实例。
//
// 为什么必须替换：httptest 监听 127.0.0.1，会被公网策略拒掉 —— 那是**正确**行为，
// 但会让解析/限流/缓存这些逻辑完全不可测。校验本身由 pkg/ssrf 的用例守住。
func newTestService(srv *httptest.Server) *Service {
	s := New()
	s.client = srv.Client()
	s.validate = func(context.Context, string) error { return nil }
	return s
}

func TestCheckParsesManifest(t *testing.T) {
	var hits int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("应声明 Accept: application/json，实际 %q", got)
		}
		_, _ = w.Write([]byte(`{"schema":1,"latest":{"version":"v2.2.0","published_at":"2026-11-18","notes":"修了一处计费"}}`))
	}))
	defer srv.Close()
	setManifestURL(t, srv.URL)

	s := newTestService(srv)
	st := s.Check(context.Background(), true)
	if !st.OK() {
		t.Fatalf("应检查成功，实际 kind=%q", st.ErrorKind)
	}
	if st.Latest.Version != "v2.2.0" {
		t.Fatalf("版本解析错：%+v", st.Latest)
	}
	// tag 缺省 = version，这是清单最常见的写法，不能要求发布者重复写两遍。
	if st.Latest.Tag != "v2.2.0" {
		t.Fatalf("tag 缺省应等于 version，实际 %q", st.Latest.Tag)
	}

	// 冷却期内再点一次：不许再出站。
	st2 := s.Check(context.Background(), false)
	if !st2.OK() {
		t.Fatalf("冷却期内应复用缓存，实际 kind=%q", st2.ErrorKind)
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("15s 冷却内只应出站一次，实际 %d 次", n)
	}
}

func TestStatusNeverFetches(t *testing.T) {
	var hits int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write([]byte(`{"schema":1,"latest":{"version":"v2.2.0"}}`))
	}))
	defer srv.Close()
	setManifestURL(t, srv.URL)

	s := newTestService(srv)
	st := s.Status()
	if !st.Configured {
		t.Fatal("已配置时应返回 Configured=true")
	}
	if st.ErrorKind != KindNone || st.Latest != nil {
		t.Fatalf("未检查过时不应有结果，实际 %+v", st)
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("Status 绝不能发起请求，实际 %d 次", n)
	}
}

// TestURLChangeInvalidatesCache 守住"改了地址还显示旧地址的结果"。
//
// 这个 bug 的后果很具体：地址从 A 改成 B，界面还显示 A 的版本，
// 管理员据此点更新 → 更新到一个 B 里不存在的 tag。
func TestURLChangeInvalidatesCache(t *testing.T) {
	body := func(v string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"schema":1,"latest":{"version":"` + v + `"}}`))
		}
	}
	srvA := httptest.NewTLSServer(body("v2.2.0"))
	defer srvA.Close()
	srvB := httptest.NewTLSServer(body("v2.3.0"))
	defer srvB.Close()

	setManifestURL(t, srvA.URL)
	s := newTestService(srvA)
	if st := s.Check(context.Background(), true); st.Latest == nil || st.Latest.Version != "v2.2.0" {
		t.Fatalf("A 应返回 v2.2.0，实际 %+v", st)
	}

	setManifestURL(t, srvB.URL)
	// 换地址后 Status 必须回到"已配置、未检查"，不能继续回显 A 的结果。
	if st := s.Status(); st.Latest != nil {
		t.Fatalf("换地址后旧结果必须作废，实际 %+v", st.Latest)
	}
	s.client = srvB.Client()
	if st := s.Check(context.Background(), true); st.Latest == nil || st.Latest.Version != "v2.3.0" {
		t.Fatalf("B 应返回 v2.3.0，实际 %+v", st)
	}
}

func TestCheckRejects(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		status int
		kind   string
	}{
		{"schema 不是 1", `{"schema":2,"latest":{"version":"v2.2.0"}}`, 200, KindUnsupportedSchema},
		{"缺 latest", `{"schema":1}`, 200, KindBadJSON},
		{"版本非法", `{"schema":1,"latest":{"version":"latest"}}`, 200, KindInvalidVersion},
		{"tag 非法", `{"schema":1,"latest":{"version":"v2.2.0","tag":"v2.2.0;ls"}}`, 200, KindInvalidVersion},
		{"commit 非法", `{"schema":1,"latest":{"version":"v2.2.0","commit":"not-a-sha"}}`, 200, KindInvalidField},
		{"url 非 https", `{"schema":1,"latest":{"version":"v2.2.0","url":"javascript:alert(1)"}}`, 200, KindInvalidField},
		{"不是 JSON", `not json`, 200, KindBadJSON},
		{"HTTP 500", `{}`, 500, KindHTTPStatus},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			setManifestURL(t, srv.URL)
			s := newTestService(srv)
			st := s.Check(context.Background(), true)
			if st.ErrorKind != c.kind {
				t.Fatalf("期望 %q，实际 %q（body=%s）", c.kind, st.ErrorKind, c.body)
			}
			if st.OK() {
				t.Fatal("失败结果不能 OK()")
			}
		})
	}
}

// TestCheckRejectsNonHTTPS 守住"清单必须走 https"。
//
// 明文链路可以被中间人替换成"最新版本 v9.9.9"，而管理台会把这条信息
// 当作升级建议展示 —— 这就是一条把人骗去执行任意 tag 的路径。
func TestCheckRejectsNonHTTPS(t *testing.T) {
	setManifestURL(t, "http://example.com/release.json")
	s := New()
	st := s.Check(context.Background(), true)
	if st.ErrorKind != KindBlocked {
		t.Fatalf("http 地址必须被判 blocked，实际 %q", st.ErrorKind)
	}
}

func TestCheckRejectsOversize(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"schema":1,"latest":{"version":"v2.2.0","notes":"`))
		_, _ = w.Write([]byte(strings.Repeat("x", maxBytes)))
		_, _ = w.Write([]byte(`"}}`))
	}))
	defer srv.Close()
	setManifestURL(t, srv.URL)
	s := newTestService(srv)
	if st := s.Check(context.Background(), true); st.ErrorKind != KindTooLarge {
		t.Fatalf("超大清单应判 too_large，实际 %q", st.ErrorKind)
	}
}

func TestNotConfigured(t *testing.T) {
	// 语义在 v2.2.7 变了：空串不再是"未配置"，而是"用出厂默认清单"——
	// 否则每个克隆部署的实例都得先去管理台填地址才可能收到更新通知。
	// 要关闭检查必须显式填 off，这两者必须能区分。
	setManifestURL(t, OffValue)
	s := New()
	st := s.Status()
	if st.Configured || st.ErrorKind != KindNotConfigured {
		t.Fatalf("off 应显式标 not_configured，实际 %+v", st)
	}
	if st2 := s.Check(context.Background(), true); st2.Configured {
		t.Fatal("关闭检查时 Check 不应尝试出站")
	}
}

// TestEmptyFallsBackToDefault 守着"出厂即可检查更新"这条承诺。
func TestEmptyFallsBackToDefault(t *testing.T) {
	setManifestURL(t, "")
	if got := ManifestURL(); got != DefaultManifestURL {
		t.Fatalf("空串应回落到出厂清单 %q，实际 %q", DefaultManifestURL, got)
	}
	setManifestURL(t, "  "+OffValue+"  ")
	if got := ManifestURL(); got != "" {
		t.Fatalf("off（含空白）应关闭检查，实际 %q", got)
	}
	setManifestURL(t, "https://example.com/r.json")
	if got := ManifestURL(); got != "https://example.com/r.json" {
		t.Fatalf("显式地址应原样生效，实际 %q", got)
	}
}

// TestFailureKeepsLastGoodForDisplay 守"一次抓取失败不能把已知版本清空"。
//
// 线上症状：更新期间容器重建，恰好撞上一次出站失败，缓存被整条覆盖成
// "不知道"；管理台于是从「当前 v2.3.4 → 最新 v2.3.5」退化成「v2.3.4 → —」，
// 看起来像版本信息坏了。失败只该影响"能不能升"，不该抹掉"上次看到的是哪一版"。
func TestFailureKeepsLastGoodForDisplay(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"schema":1,"latest":{"version":"v2.3.5","notes":"改版说明"}}`))
	}))
	defer srv.Close()
	setManifestURL(t, srv.URL)
	s := newTestService(srv)

	// 绕开 15s 冷却：同包内直接清掉上次尝试时间。
	recheck := func() Status {
		s.mu.Lock()
		s.lastAttempt = time.Time{}
		s.mu.Unlock()
		return s.Check(context.Background(), true)
	}

	if st := recheck(); !st.OK() {
		t.Fatalf("首次应成功，实际 kind=%q", st.ErrorKind)
	}

	fail.Store(true)
	st := recheck()
	if st.OK() {
		t.Fatal("抓取失败时不得判为可比较（否则会拿旧版本放行升级）")
	}
	if st.Latest != nil {
		t.Fatalf("失败时 Latest 必须为 nil，实际 %+v", st.Latest)
	}
	if st.LastGood == nil || st.LastGood.Version != "v2.3.5" {
		t.Fatalf("上次成功的结果应保留用于展示，实际 %+v", st.LastGood)
	}

	// 连续失败也不能把 LastGood 冲掉。
	if st := recheck(); st.LastGood == nil || st.LastGood.Version != "v2.3.5" {
		t.Fatalf("第二次失败后 LastGood 仍应存在，实际 %+v", st.LastGood)
	}
}

// setDefaultChain 临时替换出厂候选链，用例结束恢复。
//
// 为什么需要：出厂候选是真实公网域名，测试不能依赖外网；这里换成 httptest 的路径，
// 才能验证"第一个源 503 → 自动换下一个"。
func setDefaultChain(t *testing.T, urls ...string) {
	t.Helper()
	prevList := DefaultManifestURLs
	prevOne := DefaultManifestURL
	DefaultManifestURLs = urls
	DefaultManifestURL = urls[0]
	t.Cleanup(func() {
		DefaultManifestURLs = prevList
		DefaultManifestURL = prevOne
	})
}

// chainServer 用同一个 httptest 服务模拟多个源：/bad 返回 503，/good 返回合法清单。
func chainServer(t *testing.T) (*httptest.Server, *int32) {
	t.Helper()
	var goodHits int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/limited":
			// 模拟 GitHub Contents API 的匿名限流：403 + JSON 说明。
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
		case "/good":
			atomic.AddInt32(&goodHits, 1)
			_, _ = w.Write([]byte(`{"schema":1,"latest":{"version":"v2.3.10"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &goodHits
}

// TestDefaultChainFallsBack 守住这次事故的核心：主源 503 时必须自动换下一个源，
// 而不是把"检查更新失败（HTTP 503）"直接甩给管理员。
func TestDefaultChainFallsBack(t *testing.T) {
	srv, goodHits := chainServer(t)
	setManifestURL(t, "") // 空 = 用出厂候选链
	setDefaultChain(t, srv.URL+"/bad", srv.URL+"/good")

	s := newTestService(srv)
	st := s.Check(context.Background(), true)
	if !st.OK() {
		t.Fatalf("主源 503 后应回落成功，实际 kind=%q status=%d", st.ErrorKind, st.HTTPStatus)
	}
	if st.Source != srv.URL+"/good" {
		t.Fatalf("Source 应指向命中的备用源，实际 %q", st.Source)
	}
	if len(st.Attempts) != 2 {
		t.Fatalf("应记录两次尝试，实际 %d", len(st.Attempts))
	}
	if st.Attempts[0].HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("第一次尝试应记 503，实际 %+v", st.Attempts[0])
	}
	if st.Attempts[1].ErrorKind != KindNone {
		t.Fatalf("第二次尝试应成功，实际 %+v", st.Attempts[1])
	}
	if n := atomic.LoadInt32(goodHits); n != 1 {
		t.Fatalf("备用源应只被请求一次，实际 %d", n)
	}
}

// TestAllSourcesFail 守住"全挂了也要说清每个源怎么挂的"。
func TestAllSourcesFail(t *testing.T) {
	srv, _ := chainServer(t)
	setManifestURL(t, "")
	setDefaultChain(t, srv.URL+"/bad", srv.URL+"/missing")

	s := newTestService(srv)
	st := s.Check(context.Background(), true)
	if st.OK() {
		t.Fatal("全部失败时不应 OK")
	}
	// 保留最后一个源的错误：404 在这里比 503 更接近"该换配置了"。
	if st.ErrorKind != KindHTTPStatus || st.HTTPStatus != http.StatusNotFound {
		t.Fatalf("应保留最后一个源的错误，实际 kind=%q status=%d", st.ErrorKind, st.HTTPStatus)
	}
	if len(st.Attempts) != 2 {
		t.Fatalf("应记录两次尝试，实际 %d", len(st.Attempts))
	}
	if st.Source != srv.URL+"/missing" {
		t.Fatalf("Source 应为最后一个尝试的源，实际 %q", st.Source)
	}
}

// TestCustomURLDoesNotFallBack 守住"配了自己的清单就只认它"。
//
// 自动回落官方源会给自建 fork 推出不属于它的版本 —— 比"检查失败"危险得多。
func TestCustomURLDoesNotFallBack(t *testing.T) {
	srv, goodHits := chainServer(t)
	setManifestURL(t, srv.URL+"/bad")   // 运营显式配置
	setDefaultChain(t, srv.URL+"/good") // 官方候选可用

	s := newTestService(srv)
	st := s.Check(context.Background(), true)
	if st.ErrorKind != KindHTTPStatus || st.HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("自定义地址失败应直接报错，实际 kind=%q status=%d", st.ErrorKind, st.HTTPStatus)
	}
	if len(st.Attempts) != 1 {
		t.Fatalf("自定义地址不应触发备用源，实际尝试 %d 次", len(st.Attempts))
	}
	if n := atomic.LoadInt32(goodHits); n != 0 {
		t.Fatalf("备用源不该被访问，实际 %d 次", n)
	}
}

// TestParseManifestContentsAPI 守住备用源的第二种响应壳。
//
// GitHub Contents API 返回 base64 包装体；不脱壳会被判 bad_json，
// 等于把"raw 被挡时的实时备用源"白白丢掉。
func TestParseManifestContentsAPI(t *testing.T) {
	inner := `{"schema":1,"latest":{"version":"v2.3.10","tag":"v2.3.10"}}`
	env, err := json.Marshal(map[string]string{
		"encoding": "base64",
		"content":  base64.StdEncoding.EncodeToString([]byte(inner)),
	})
	if err != nil {
		t.Fatal(err)
	}
	rel, kind := parseManifest(env)
	if kind != KindNone {
		t.Fatalf("Contents API 响应应能解析，实际 kind=%q", kind)
	}
	if rel.Version != "v2.3.10" {
		t.Fatalf("版本解析错：%+v", rel)
	}
	// 壳里的其它字段（name/sha/…）不该影响判定。
	if _, kind := parseManifest([]byte(`{"encoding":"base64","content":"%%%"}`)); kind != KindBadJSON {
		t.Fatalf("解不开的 base64 应退回原文解析并判 bad_json，实际 %q", kind)
	}
}

// TestChainFallsBackOnRateLimit 守住"实时源排第一"的代价必须被兜住。
//
// 链首是 Contents API（没有 CDN 缓存，发版后立刻可见），代价是匿名 60 次/小时/IP。
// 限流命中时必须是"落到下一个源并成功"，而不是把 403 当成"检查更新失败"——
// 那会让点了几次刷新的管理员以为版本发现坏了。
func TestChainFallsBackOnRateLimit(t *testing.T) {
	srv, goodHits := chainServer(t)
	setManifestURL(t, "") // 空 = 用出厂候选链
	setDefaultChain(t, srv.URL+"/limited", srv.URL+"/good")

	s := newTestService(srv)
	st := s.Check(context.Background(), true)
	if !st.OK() {
		t.Fatalf("限流后应回落到第二源，实际 kind=%q status=%d", st.ErrorKind, st.HTTPStatus)
	}
	if st.Source != srv.URL+"/good" {
		t.Fatalf("Source 应为第二源，实际 %q", st.Source)
	}
	if len(st.Attempts) != 2 {
		t.Fatalf("应记录两次尝试，实际 %d", len(st.Attempts))
	}
	if st.Attempts[0].HTTPStatus != http.StatusForbidden {
		t.Fatalf("第一次尝试应记 403，实际 %+v", st.Attempts[0])
	}
	if st.Attempts[1].ErrorKind != KindNone {
		t.Fatalf("第二次尝试应成功，实际 %+v", st.Attempts[1])
	}
	if n := atomic.LoadInt32(goodHits); n != 1 {
		t.Fatalf("第二源应只被请求一次，实际 %d", n)
	}
}

// memCache 是 Cache 的进程内实现，用来模拟"两个副本共享同一个 Redis"。
type memCache struct {
	mu sync.Mutex
	m  map[string][]byte
}

func newMemCache() *memCache { return &memCache{m: map[string][]byte{}} }

func (c *memCache) Load(_ context.Context, key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, ok := c.m[key]
	return raw, ok
}

func (c *memCache) Store(_ context.Context, key string, data []byte, _ time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[key] = data
}

// TestStatusSharedAcrossReplicas 守住"非 leader 副本也能回答同一份清单结论"。
//
// 同时守住脱敏边界：共享缓存里不得出现自定义清单地址 / 逐源 Attempts 的原始 URL。
func TestStatusSharedAcrossReplicas(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"schema":1,"latest":{"version":"v2.2.0","notes":"修了一处计费"}}`))
	}))
	defer srv.Close()
	setManifestURL(t, srv.URL)

	cache := newMemCache()
	a := newTestService(srv)
	a.SetCache(cache)
	if st := a.Check(context.Background(), true); !st.OK() {
		t.Fatalf("副本 A 检查应成功，实际 kind=%q", st.ErrorKind)
	}

	// 副本 B 从未检查过：Status 必须从共享缓存读到同一结论，且不发起请求。
	b := newTestService(srv)
	b.SetCache(cache)
	st := b.Status()
	if !st.OK() || st.Latest == nil || st.Latest.Version != "v2.2.0" {
		t.Fatalf("副本 B 应从共享缓存拿到 v2.2.0，实际 %+v", st)
	}
	if st.Source != "" || len(st.Attempts) != 0 {
		t.Fatalf("共享缓存不得包含原始源地址/Attempts，实际 source=%q attempts=%d", st.Source, len(st.Attempts))
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for k, raw := range cache.m {
		if strings.Contains(string(raw), srv.URL) {
			t.Fatalf("缓存值泄露了自定义清单地址（key=%s）", k)
		}
	}
}
