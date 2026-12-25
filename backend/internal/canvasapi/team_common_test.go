package canvasapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
)

func setupWebOrigins(t *testing.T, origins string) {
	t.Helper()
	oldOrigins, had := os.LookupEnv("LD_ALLOWED_ORIGINS")
	_ = os.Setenv("LD_ALLOWED_ORIGINS", origins)
	conf.Load()
	t.Cleanup(func() {
		if had {
			_ = os.Setenv("LD_ALLOWED_ORIGINS", oldOrigins)
		} else {
			_ = os.Unsetenv("LD_ALLOWED_ORIGINS")
		}
		conf.Load()
	})
}

func setInviteSiteURL(t *testing.T, siteURL string) {
	t.Helper()
	prev, had := conf.System().Get("site")
	raw, err := json.Marshal(map[string]any{"site_url": siteURL})
	if err != nil {
		t.Fatalf("序列化 site 配置失败: %v", err)
	}
	conf.System().Set("site", raw)
	t.Cleanup(func() {
		if had {
			conf.System().Set("site", prev)
		} else {
			conf.System().Set("site", json.RawMessage("{}"))
		}
	})
}

func TestInviteURLPrefersTrustedWebOrigin(t *testing.T) {
	setupWebOrigins(t, "https://web.example.com")
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest(http.MethodPost, "https://api.example.com/api/canvas/invitations", nil)
	req.Host = "api.example.com"
	req.Header.Set("Origin", "https://web.example.com")
	c.Request = req

	if got := inviteURL(c, "tok123"); got != "https://web.example.com/#/invite/tok123" {
		t.Fatalf("受信 Web 来源应生成 Web 域名邀请链接，实际 %q", got)
	}
}

func TestInviteURLSameOriginCanvasAndFallback(t *testing.T) {
	setupWebOrigins(t, "https://web.example.com")
	setInviteSiteURL(t, "https://portal.example.com")
	gin.SetMode(gin.TestMode)

	// 同源 /canvas/ 页面：返回同源子目录基址。
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest(http.MethodPost, "https://api.example.com/api/canvas/invitations", nil)
	req.Host = "api.example.com"
	req.Header.Set("Origin", "https://api.example.com")
	req.Header.Set("Referer", "https://api.example.com/canvas/#/home")
	c.Request = req
	if got := inviteURL(c, "tok123"); got != "https://api.example.com/canvas/#/invite/tok123" {
		t.Fatalf("同源 /canvas/ 应生成子目录邀请链接，实际 %q", got)
	}

	// 同源门户根路径不是受信 Web 来源：回落到受信 Web origin，绝不再用 site_url。
	c2, _ := gin.CreateTestContext(httptest.NewRecorder())
	req2 := httptest.NewRequest(http.MethodPost, "https://api.example.com/api/canvas/invitations", nil)
	req2.Host = "api.example.com"
	req2.Header.Set("Origin", "https://api.example.com")
	req2.Header.Set("Referer", "https://api.example.com/topup")
	c2.Request = req2
	if got := inviteURL(c2, "tok123"); got != "https://web.example.com/#/invite/tok123" {
		t.Fatalf("非 Web 来源应回落受信 Web origin，实际 %q", got)
	}
}

func TestInviteURLDesktopNoRequestHeaders(t *testing.T) {
	setupWebOrigins(t, "https://web1.example.com,https://web2.example.com")
	setInviteSiteURL(t, "https://portal.example.com")
	gin.SetMode(gin.TestMode)

	// 桌面/主进程请求无 Origin/Referer：用受信 Web 第一条，不落 site_url。
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest(http.MethodPost, "https://api.example.com/api/canvas-desktop/projects/p1/team/invitations/link", nil)
	req.Host = "api.example.com"
	c.Request = req
	if got := inviteURL(c, "tok123"); got != "https://web1.example.com/#/invite/tok123" {
		t.Fatalf("无浏览器头应回落首条受信 Web origin，实际 %q", got)
	}

	// 未配置 LD_ALLOWED_ORIGINS：回落请求入口基址（同源部署由 Web 端自行拼 /canvas/）。
	setupWebOrigins(t, "")
	c2, _ := gin.CreateTestContext(httptest.NewRecorder())
	req2 := httptest.NewRequest(http.MethodPost, "https://api.example.com/api/canvas-desktop/projects/p1/team/invitations/link", nil)
	req2.Host = "api.example.com"
	c2.Request = req2
	if got := inviteURL(c2, "tok123"); got != "https://api.example.com/#/invite/tok123" {
		t.Fatalf("无受信来源应回落请求基址，实际 %q", got)
	}
}
