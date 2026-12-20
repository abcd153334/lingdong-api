package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/pkg/siteurl"
)

// TestAdminAppIconURLIgnoresConfiguredAPIBase 管理台品牌/列表图标地址必须同源相对路径，
// 不能跟随站点配置的对外 API 域名（配置坏域名时管理台整片坏图）。
func TestAdminAppIconURLIgnoresConfiguredAPIBase(t *testing.T) {
	prev, had := conf.System().Get("site")
	conf.System().Set("site", []byte(`{"api_base_urls":["https://broken.invalid"]}`))
	t.Cleanup(func() {
		if had {
			conf.System().Set("site", prev)
			return
		}
		conf.System().Set("site", []byte(`{}`))
	})
	token := "upload:01j9z3k4m5n6p7q8r9s0t1v2w3"
	if got := adminIconPath(token); got != "/api/icons/u/01j9z3k4m5n6p7q8r9s0t1v2w3" {
		t.Fatalf("管理台图标地址 = %q，期望同源相对路径", got)
	}
	if strings.Contains(adminIconPath(token), "broken.invalid") {
		t.Fatalf("管理台图标地址不得包含配置域名: %q", adminIconPath(token))
	}

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	if base := siteurl.Base(c); base != "https://broken.invalid" {
		t.Fatalf("用例前提不成立：siteurl.Base = %q", base)
	}
	if got := publicIconURL(c, token); !strings.HasPrefix(got, "https://broken.invalid/api/icons/u/") {
		t.Fatalf("公开面图标地址应按请求入口派生绝对地址，实际 %q", got)
	}
}
