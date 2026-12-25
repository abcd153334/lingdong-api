package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func cookieModeContext(header, origin, site, proto string) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest(http.MethodPost, "http://api.example.com/api/user/login", nil)
	req.Host = "api.example.com"
	if header != "" {
		req.Header.Set("X-LD-Auth-Mode", header)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if site != "" {
		req.Header.Set("Sec-Fetch-Site", site)
	}
	if proto != "" {
		req.Header.Set("X-Forwarded-Proto", proto)
	}
	c.Request = req
	return c
}

func TestWebModeRequested(t *testing.T) {
	cases := []struct {
		header string
		want   bool
	}{
		{"web", true},
		{"WEB", true},
		{"cookie", false},
		{"", false},
	}
	for _, tc := range cases {
		c := cookieModeContext(tc.header, "https://web.example.com", "cross-site", "https")
		if got := webModeRequested(c); got != tc.want {
			t.Fatalf("webModeRequested(%q)=%v want %v", tc.header, got, tc.want)
		}
	}
}

func TestCookieModeRequestedUsesExactSameOrigin(t *testing.T) {
	cases := []struct {
		name   string
		header string
		origin string
		site   string
		proto  string
		want   bool
	}{
		{"同源 HTTPS 默认端口", "cookie", "https://api.example.com", "same-origin", "https", true},
		{"缺 header 不允许", "", "https://api.example.com", "same-origin", "https", false},
		{"跨源不允许", "cookie", "https://web.example.com", "cross-site", "https", false},
		{"同站子域不允许", "cookie", "https://web.example.com", "same-site", "https", false},
		{"origin 不匹配即使 same-origin 也不允许", "cookie", "https://evil.example.com", "same-origin", "https", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := cookieModeContext(tc.header, tc.origin, tc.site, tc.proto)
			if got := cookieModeRequested(c); got != tc.want {
				t.Fatalf("cookieModeRequested()=%v want %v", got, tc.want)
			}
		})
	}
}
