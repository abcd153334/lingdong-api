package middleware

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func sameOriginContext(origin, site, host string) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest("POST", "http://"+host+"/api/session/bridge", nil)
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if site != "" {
		req.Header.Set("Sec-Fetch-Site", site)
	}
	c.Request = req
	return c
}

func TestExactSameOrigin(t *testing.T) {
	cases := []struct {
		name   string
		origin string
		site   string
		want   bool
	}{
		{"same-origin header", "http://example.com", "same-origin", true},
		{"origin only exact", "http://example.com", "", true},
		{"cross-origin site", "http://evil.com", "cross-site", false},
		{"same-site sibling", "http://web.example.com", "same-site", false},
		{"origin mismatch", "http://evil.com", "same-origin", false},
		{"missing both", "", "", false},
		{"explicit default port", "http://example.com:80", "same-origin", true},
		{"origin with path", "http://example.com/x", "same-origin", false},
		{"port mismatch", "http://example.com:8080", "same-origin", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := sameOriginContext(tc.origin, tc.site, "example.com")
			if got := exactSameOrigin(c); got != tc.want {
				t.Fatalf("exactSameOrigin()=%v want %v", got, tc.want)
			}
		})
	}
}

func TestSameOriginCSRFAnonymousWithoutSessionCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newServer := func() *gin.Engine {
		r := gin.New()
		r.POST("/api/session/bridge", SameOriginCSRF(), func(c *gin.Context) {
			c.Status(401)
		})
		return r
	}
	// 同源匿名：无 ld_session 且无 CSRF 头，应由 handler 返回 401 而不是 CSRF 403。
	req := httptest.NewRequest("POST", "http://example.com/api/session/bridge", nil)
	req.Host = "example.com"
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	newServer().ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("同源匿名无会话应放行给 handler 返回 401，实际 %d %s", rec.Code, rec.Body.String())
	}
	// 跨源匿名仍然必须被拒绝。
	evil := httptest.NewRequest("POST", "http://example.com/api/session/bridge", nil)
	evil.Host = "example.com"
	evil.Header.Set("Origin", "http://evil.com")
	evil.Header.Set("Sec-Fetch-Site", "cross-site")
	evilRec := httptest.NewRecorder()
	newServer().ServeHTTP(evilRec, evil)
	if evilRec.Code != 403 {
		t.Fatalf("跨源匿名写请求应 403，实际 %d", evilRec.Code)
	}
}

func TestExactSameOriginHTTPSDefaultPort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest("POST", "http://api.example.com/api/session/bridge", nil)
	req.Host = "api.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Origin", "https://api.example.com")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	c.Request = req
	if !exactSameOrigin(c) {
		t.Fatal("HTTPS 默认端口下 Origin 与请求 origin 归一后应判同源")
	}
}
