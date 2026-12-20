package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/service/apikey"
	"lingdong-api/internal/service/session"
)

// 本文件守的是应用模块用户面（`/api/apps/*`：作品分享）**双通道**鉴权的边界。
//
// 改造前这组只认 Bearer：Web 端只有 Cookie 会话，于是「点分享 → 401 → 被登出」。
// 开口子之后必须同时守住两条，缺任何一条都是漏洞或回归：
//  1. Cookie 面的写请求一定要过 CSRF —— 否则第三方页面能借浏览器发作品、删作品；
//  2. Bearer 面行为不变 —— 桌面主进程与脚本没有 Cookie 罐，不能被 CSRF 拦成 403。

// newCookieCSRFEngine 用一个写死 auth_channel 的桩中间件模拟鉴权结果（不需要 DB）。
func newCookieCSRFEngine(channel string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("auth_channel", channel)
		c.Next()
	}, CSRFForCookie())
	r.POST("/api/apps/default/works", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/api/apps/default/works/mine", func(c *gin.Context) { c.Status(http.StatusOK) })
	return r
}

// TestCSRFForCookieOnlyGuardsCookieWrites 断言 CSRF 只落在「Cookie 会话 + 写方法」上。
func TestCSRFForCookieOnlyGuardsCookieWrites(t *testing.T) {
	const writeTarget = "https://example.com/api/apps/default/works"
	const readTarget = "https://example.com/api/apps/default/works/mine"
	ck := []*http.Cookie{{Name: session.CSRFCookieName, Value: "csrf-abc"}}
	sameOrigin := map[string]string{"Origin": "https://example.com"}
	withToken := map[string]string{"Origin": "https://example.com", session.CSRFHeaderName: "csrf-abc"}

	// Cookie 会话：写请求缺令牌必须 403（第三方页面读不到 ld_csrf）。
	if code := run(newCookieCSRFEngine("session"), http.MethodPost, writeTarget, sameOrigin, ck); code != http.StatusForbidden {
		t.Fatalf("Cookie 会话写请求缺令牌必须 403，实际 %d", code)
	}
	// Cookie 会话：同源 + 令牌匹配放行。
	if code := run(newCookieCSRFEngine("session"), http.MethodPost, writeTarget, withToken, ck); code != http.StatusOK {
		t.Fatalf("Cookie 会话同源 + 令牌匹配应放行，实际 %d", code)
	}
	// Cookie 会话：只读方法不受影响（否则「我的分享」列表打不开）。
	if code := run(newCookieCSRFEngine("session"), http.MethodGet, readTarget, nil, nil); code != http.StatusOK {
		t.Fatalf("GET 不应被 CSRF 拦截，实际 %d", code)
	}
	// Bearer 两个通道：没有 Cookie 罐，写请求一律不校验。
	for _, ch := range []string{"session-token", "api-key"} {
		if code := run(newCookieCSRFEngine(ch), http.MethodPost, writeTarget, nil, nil); code != http.StatusOK {
			t.Fatalf("Bearer 通道（%s）不应被 CSRF 拦截，实际 %d", ch, code)
		}
	}
}

// TestDualChannelAuthOnWorksUserSurface 锁死读/写两个分组在四种凭证形态下的行为。
func TestDualChannelAuthOnWorksUserSurface(t *testing.T) {
	gdb := middlewareTestDB(t)
	gin.SetMode(gin.TestMode)

	u := model.User{Username: "u-dual", PasswordHash: "x", Group: "default", Status: 1}
	if err := gdb.Create(&u).Error; err != nil {
		t.Fatalf("造用户失败: %v", err)
	}
	ticket := newTestSession(t, gdb, u.ID)

	const plainKey = "ld-ABCDEFGHIJKLMNOPQRSTUVWXYZ012345"
	if err := gdb.Create(&model.APIKey{
		UserID: u.ID, KeyCipher: "x", KeyHash: apikey.Hash(plainKey), Status: apikey.KeyStatusEnabled,
	}).Error; err != nil {
		t.Fatalf("造密钥失败: %v", err)
	}

	read := gin.New()
	read.Use(UserTokenOrCookieAuth())
	read.GET("/api/apps/default/works/mine", func(c *gin.Context) { c.Status(http.StatusOK) })

	write := gin.New()
	write.Use(SessionTokenOrCookieAuth(), CSRFForCookie())
	write.POST("/api/apps/default/works", func(c *gin.Context) { c.Status(http.StatusOK) })

	const readTarget = "https://example.com/api/apps/default/works/mine"
	const writeTarget = "https://example.com/api/apps/default/works"
	sessionCookie := []*http.Cookie{{Name: session.CookieName, Value: ticket}}
	csrfCookie := &http.Cookie{Name: session.CSRFCookieName, Value: "csrf-abc"}

	call := func(r *gin.Engine, method, target string, headers map[string]string, cookies []*http.Cookie) (int, string) {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, target, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r.ServeHTTP(w, req)
		var body struct {
			ErrorCode string `json:"error_code"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body.ErrorCode
	}
	bearer := func(token string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + token}
	}

	cases := []struct {
		name     string
		engine   *gin.Engine
		method   string
		target   string
		headers  map[string]string
		cookies  []*http.Cookie
		wantCode int
		wantErr  string
	}{
		{"读面 Bearer 会话票", read, http.MethodGet, readTarget, bearer(ticket), nil, http.StatusOK, ""},
		{"读面 API KEY", read, http.MethodGet, readTarget, bearer(plainKey), nil, http.StatusOK, ""},
		{"读面 Cookie 会话", read, http.MethodGet, readTarget, nil, sessionCookie, http.StatusOK, ""},
		{"读面 无凭证", read, http.MethodGet, readTarget, nil, nil, http.StatusUnauthorized, errs.CodeUnauthorized},
		{"写面 Bearer 会话票（无 CSRF）", write, http.MethodPost, writeTarget, bearer(ticket), nil, http.StatusOK, ""},
		{"写面 API KEY", write, http.MethodPost, writeTarget, bearer(plainKey), nil, http.StatusForbidden, errs.CodeSessionRequired},
		{
			"写面 Cookie 会话缺令牌", write, http.MethodPost, writeTarget,
			map[string]string{"Origin": "https://example.com"}, sessionCookie,
			http.StatusForbidden, errs.CodeCSRFRejected,
		},
		{
			"写面 Cookie 会话同源 + 令牌", write, http.MethodPost, writeTarget,
			map[string]string{"Origin": "https://example.com", session.CSRFHeaderName: "csrf-abc"},
			[]*http.Cookie{sessionCookie[0], csrfCookie},
			http.StatusOK, "",
		},
		{"写面 无凭证", write, http.MethodPost, writeTarget, nil, nil, http.StatusUnauthorized, errs.CodeUnauthorized},
	}
	for _, tc := range cases {
		code, errCode := call(tc.engine, tc.method, tc.target, tc.headers, tc.cookies)
		if code != tc.wantCode {
			t.Errorf("%s：期望 %d，实际 %d（error_code=%s）", tc.name, tc.wantCode, code, errCode)
			continue
		}
		if tc.wantErr != "" && errCode != tc.wantErr {
			t.Errorf("%s：期望 error_code=%s，实际 %s", tc.name, tc.wantErr, errCode)
		}
	}
}
