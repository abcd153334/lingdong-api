package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
)

func oauthTestContext(t *testing.T, origin, xfh, xfp string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/oauth/authorize", nil)
	if origin != "" {
		req.Host = origin
	}
	if xfh != "" {
		req.Header.Set("X-Forwarded-Host", xfh)
	}
	if xfp != "" {
		req.Header.Set("X-Forwarded-Proto", xfp)
	}
	c.Request = req
	return c
}

func withOAuthEnv(t *testing.T, appEnv, origins string) {
	t.Helper()
	prev := conf.System().All()
	oldApp, hadApp := os.LookupEnv("APP_ENV")
	oldOrigins, hadOrigins := os.LookupEnv("LD_ALLOWED_ORIGINS")
	bind := func(key, val string, had bool) {
		if had {
			_ = os.Setenv(key, val)
		} else {
			_ = os.Unsetenv(key)
		}
	}
	bind("APP_ENV", appEnv, true)
	bind("LD_ALLOWED_ORIGINS", origins, true)
	conf.Load()
	t.Cleanup(func() {
		conf.System().Reload(prev)
		bind("APP_ENV", oldApp, hadApp)
		bind("LD_ALLOWED_ORIGINS", oldOrigins, hadOrigins)
		conf.Load()
	})
}

func TestOAuthRedirectAllowedSameOrigin(t *testing.T) {
	withOAuthEnv(t, "prod", "")
	c := oauthTestContext(t, "api.example.com", "", "https")
	if !oauthRedirectAllowed(c, "https://api.example.com/") {
		t.Fatal("同源根路径回调应允许")
	}
	if !oauthRedirectAllowed(c, "https://api.example.com/canvas/") {
		t.Fatal("同源 /canvas/ 子路径回调应允许")
	}
	for _, bad := range []string{
		"https://api.example.com/other/",
		"https://api.example.com/?a=1",
		"https://api.example.com/#x",
		"https://user@api.example.com/",
		"/relative",
	} {
		if oauthRedirectAllowed(c, bad) {
			t.Fatalf("非法同源回调应拒绝: %s", bad)
		}
	}
}

func TestOAuthRedirectAllowedHonorsForwardedHost(t *testing.T) {
	withOAuthEnv(t, "prod", "")
	raw, err := json.Marshal(map[string]any{"api_base_urls": []string{"https://api.example.com"}})
	if err != nil {
		t.Fatalf("构造 site 配置失败: %v", err)
	}
	conf.System().Reload(map[string]json.RawMessage{"site": raw})
	c := oauthTestContext(t, "127.0.0.1", "api.example.com", "https")
	if !oauthRedirectAllowed(c, "https://api.example.com/") {
		t.Fatal("反代头还原的同源回调应允许")
	}
}

func TestOAuthRedirectAllowedCrossOrigin(t *testing.T) {
	withOAuthEnv(t, "prod", "https://web.example.com")
	c := oauthTestContext(t, "api.example.com", "", "https")
	if !oauthRedirectAllowed(c, "https://web.example.com/") {
		t.Fatal("LD_ALLOWED_ORIGINS 根路径回调应允许")
	}
	for _, bad := range []string{
		"https://web.example.com/canvas/",
		"http://web.example.com/",
		"https://evil.example.com/",
		"https://web.example.com/?" + url.Values{"a": {"1"}}.Encode(),
	} {
		if oauthRedirectAllowed(c, bad) {
			t.Fatalf("非法跨域回调应拒绝: %s", bad)
		}
	}
}
