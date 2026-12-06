package netguard

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"unicode/utf8"

	"lingdong-api/internal/pkg/textx"
)

// BodyTap 接收「真正写到连接上的请求」。
//
// 只做留痕：不参与请求构造、不改 header、不改 body。任何实现都必须保证
// 幂等且不阻塞（它在 RoundTrip 的同步路径上）。
type BodyTap interface {
	// NoteUpstreamRequest 在请求发出**之前**调用。
	// body 为 nil 且 truncated=false 表示「取不到请求体」（GetBody 为空，多为流式上传）。
	NoteUpstreamRequest(ctx context.Context, method, url, contentType string, body []byte, truncated bool)
	// NoteUpstreamResponse 在收到响应头之后调用；err != nil 时 status 为 0。
	NoteUpstreamResponse(ctx context.Context, status int)
}

// ResponseBodyTap 是可选的响应体留痕能力。
//
// 只有**显式实现**它的 tap 才会被采集响应体（目前是异步任务的提交/轮询）。
// 同步链路的 ioRecorder 不实现它：它已经从适配器返回值拿到了响应，不需要
// 传输层再复制一份，避免同一份大响应在内存里存两次。
type ResponseBodyTap interface {
	// NoteUpstreamResponseBody 在响应体读完/关闭后调用一次。
	// body 最多 tapMaxResponseBytes 字节，truncated 表示是否被截断。
	NoteUpstreamResponseBody(ctx context.Context, status int, body []byte, truncated bool)
}

type bodyTapKey struct{}

// WithBodyTap 把 tap 挂到 ctx 上。适配器的 client 会从 req.Context() 取它。
//
// 用 ctx 而不是 ClientConfig 字段：适配器的 `client(cfg)` 是包内共享函数，
// 拿不到 request 级状态；而探活/轮询/支付/存储的 ctx 没有 tap，天然零开销。
func WithBodyTap(ctx context.Context, t BodyTap) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, bodyTapKey{}, t)
}

// BodyTapOf 取 ctx 上的 tap（没有则返回 nil）。
func BodyTapOf(ctx context.Context) BodyTap {
	if ctx == nil {
		return nil
	}
	t, _ := ctx.Value(bodyTapKey{}).(BodyTap)
	return t
}

// tapMaxBytes 是单次留痕的请求体上限。
//
// 超过则只记前缀并标 truncated：图像编辑的 multipart / base64 内联可能很大，
// 而排障要看的是「字段结构」，不是几十 MB 的像素。
const tapMaxBytes = 8 << 20

// tapMaxResponseBytes 是响应体留痕上限（256 KiB）。
//
// 与请求体 8 MiB 不同：这里只服务异步任务轮询的 JSON 状态体（通常几 KB），
// 256 KiB 足够覆盖带产物链接/用量的响应；再大就只保留前缀并标记 truncated。
const tapMaxResponseBytes = 256 << 10

// WrapTap 用 tap 包装 transport。
//
// 必须在 **Client 层**包装，不能在 transportFor 里：后者是进程级共享对象，
// 支付（xunhupay）、媒体代理、对象存储都用同一份，包在那里会把它们一起套上抓包层。
func WrapTap(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &tapTransport{base: base}
}

type tapTransport struct{ base http.RoundTripper }

func (t *tapTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tap := BodyTapOf(req.Context())
	if tap == nil {
		return t.base.RoundTrip(req)
	}
	hasBody := req.Body != nil && req.Body != http.NoBody
	responseTap, wantsResponse := tap.(ResponseBodyTap)
	// 没有请求体（轮询 GET）时，只有需要响应体的 tap 才继续；其余保持原行为。
	if !hasBody && !wantsResponse {
		return t.base.RoundTrip(req)
	}
	if hasBody {
		t.noteRequest(req, tap)
	}
	resp, err := t.base.RoundTrip(req)
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	tap.NoteUpstreamResponse(req.Context(), status)
	if wantsResponse && resp != nil && resp.Body != nil && err == nil &&
		captureResponseContentType(resp.Header.Get("Content-Type")) {
		resp.Body = &tapResponseBody{
			rc: resp.Body, tap: responseTap, ctx: req.Context(), status: status,
		}
	}
	return resp, err
}

// captureResponseContentType 只对可读文本（JSON/text）留痕。
//
// 二进制音频/图片进 text 列既看不了又占空间；异步轮询都是 JSON。
func captureResponseContentType(ct string) bool {
	base := strings.ToLower(strings.TrimSpace(ct))
	if i := strings.IndexByte(base, ';'); i >= 0 {
		base = strings.TrimSpace(base[:i])
	}
	if base == "" || base == "application/json" || strings.HasSuffix(base, "+json") {
		return true
	}
	return strings.HasPrefix(base, "text/")
}

// tapResponseBody 包住响应体，在读取/关闭时把前 tapMaxResponseBytes 字节交给 tap。
type tapResponseBody struct {
	rc     io.ReadCloser
	tap    ResponseBodyTap
	ctx    context.Context
	status int

	once      sync.Once
	buf       []byte
	truncated bool
}

func (t *tapResponseBody) Read(p []byte) (int, error) {
	n, err := t.rc.Read(p)
	if n > 0 {
		remain := tapMaxResponseBytes - len(t.buf)
		if remain > 0 {
			take := n
			if take > remain {
				take = remain
			}
			t.buf = append(t.buf, p[:take]...)
		}
		if n > remain {
			t.truncated = true
		}
	}
	if err == io.EOF {
		t.flush()
	}
	return n, err
}

func (t *tapResponseBody) Close() error {
	err := t.rc.Close()
	t.flush()
	return err
}

func (t *tapResponseBody) flush() {
	t.once.Do(func() {
		body := append([]byte(nil), t.buf...)
		t.tap.NoteUpstreamResponseBody(t.ctx, t.status, body, t.truncated)
	})
}

func (t *tapTransport) noteRequest(req *http.Request, tap BodyTap) {
	ct := req.Header.Get("Content-Type")
	u := sanitizeTapURL(req.URL)
	// GetBody 为空 = 流式体（io.Pipe / LimitReader）。绝不能读 req.Body：
	// 读掉之后上游收到的是空体，请求会「莫名 400」，而钱已经冻结了。
	if req.GetBody == nil {
		tap.NoteUpstreamRequest(req.Context(), req.Method, u, ct, nil, false)
		return
	}
	rc, err := req.GetBody()
	if err != nil {
		tap.NoteUpstreamRequest(req.Context(), req.Method, u, ct, nil, false)
		return
	}
	defer rc.Close()
	buf, err := io.ReadAll(io.LimitReader(rc, tapMaxBytes+1))
	if err != nil {
		tap.NoteUpstreamRequest(req.Context(), req.Method, u, ct, nil, false)
		return
	}
	truncated := len(buf) > tapMaxBytes
	if truncated {
		buf = buf[:tapMaxBytes]
	}
	// 二进制请求体（图片编辑/音频上传的 multipart）不落库：留存表是 text 列，
	// 写进无效 UTF-8 会让**整条调用记录**插入失败（PostgreSQL: invalid byte sequence），
	// 排障时反而什么都看不到。结构类信息仍可从 URL/状态码/Content-Type 得到。
	if !utf8.Valid(buf) {
		tap.NoteUpstreamRequest(req.Context(), req.Method, u, ct, nil, false)
		return
	}
	// 拷贝：*bytes.Buffer 的 GetBody 返回底层数组切片，调用方若复用 buffer 会改动它。
	tap.NoteUpstreamRequest(req.Context(), req.Method, u, ct, append([]byte(nil), buf...), truncated)
}

// sanitizeTapURL 去掉 query 里的凭据，只保留排障需要的路径与普通参数。
func sanitizeTapURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	cp := *u
	cp.User = nil
	if cp.RawQuery != "" {
		q := cp.Query()
		// 与访问日志共用 textx 的唯一清单（含大小写不敏感匹配）：两份清单各写一遍时，
		// 「哪个泄漏」只取决于走的是访问日志还是抓包。
		if textx.RedactValues(q) {
			cp.RawQuery = q.Encode()
		}
	}
	// 去掉 fragment：它不参与请求，留着只会让两次记录看起来不同。
	cp.Fragment = ""
	return strings.TrimSpace(cp.String())
}
