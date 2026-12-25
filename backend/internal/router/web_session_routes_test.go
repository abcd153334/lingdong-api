package router_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"lingdong-api/internal/router"
)

// TestWebModeLoginReturnsWebTokenWithoutCookie 锁住应用内弹窗登录的跨域契约：
// X-LD-Auth-Mode: web 直接下发 lda_，不写 Cookie，可立即访问受保护接口。
func TestWebModeLoginReturnsWebTokenWithoutCookie(t *testing.T) {
	r, _ := setupUserAPI(t)
	raw, _ := json.Marshal(map[string]any{"account": "apiuser", "password": "Passw0rd!"})
	req := httptest.NewRequest(http.MethodPost, "http://example.com/api/user/login", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-LD-Auth-Mode", "web")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("web 模式登录应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	expectNoAuthCookie(t, rec, "web 模式登录")
	data := dataOf(t, rec)
	if data["auth_mode"] != "web" {
		t.Fatalf("auth_mode 应为 web，实际 %v", data["auth_mode"])
	}
	token, _ := data["token"].(string)
	if !strings.HasPrefix(token, "lda_") {
		t.Fatalf("web 模式应下发 lda_ 令牌，实际 %.8s", token)
	}
	if _, ok := data["session_expires_at"]; !ok {
		t.Fatalf("web 模式登录应返回 session_expires_at: %s", rec.Body.String())
	}

	self := doAPI(t, r, http.MethodGet, "/api/user/self", token, nil)
	if self.Code != http.StatusOK {
		t.Fatalf("lda_ 读 /self 应 200，实际 %d %s", self.Code, self.Body.String())
	}
	if channel := dataOf(t, self)["auth_channel"]; channel != "web-token" {
		t.Fatalf("auth_channel 应为 web-token，实际 %v", channel)
	}
}

// TestNoServerLoginRedirectRoutes Web 端不得再注册任何 OAuth/服务端登录跳转端点。
func TestNoServerLoginRedirectRoutes(t *testing.T) {
	r := router.New()
	var hasBridge bool
	for _, rt := range r.Routes() {
		if strings.HasPrefix(rt.Path, "/api/oauth") {
			t.Errorf("登录跳转/OAuth 端点应已删除: %s %s", rt.Method, rt.Path)
		}
		if rt.Method == http.MethodPost && rt.Path == "/api/session/bridge" {
			hasBridge = true
		}
	}
	if !hasBridge {
		t.Fatal("同源会话桥 POST /api/session/bridge 必须存在")
	}
}
