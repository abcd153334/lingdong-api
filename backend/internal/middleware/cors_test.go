package middleware

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
)

func TestCORSExposesHeadersAndAllowsCrossOrigin(t *testing.T) {
	oldApp, hadApp := os.LookupEnv("APP_ENV")
	oldOrigins, hadOrigins := os.LookupEnv("LD_ALLOWED_ORIGINS")
	_ = os.Setenv("APP_ENV", "prod")
	_ = os.Setenv("LD_ALLOWED_ORIGINS", "https://app.example.com")
	conf.Load()
	t.Cleanup(func() {
		if hadApp {
			_ = os.Setenv("APP_ENV", oldApp)
		} else {
			_ = os.Unsetenv("APP_ENV")
		}
		if hadOrigins {
			_ = os.Setenv("LD_ALLOWED_ORIGINS", oldOrigins)
		} else {
			_ = os.Unsetenv("LD_ALLOWED_ORIGINS")
		}
		conf.Load()
	})

	gin.SetMode(gin.TestMode)
	handlerHit := false
	r := gin.New()
	r.Use(CORS())
	r.GET("/api/ping", func(c *gin.Context) {
		handlerHit = true
		c.Status(http.StatusOK)
	})

	// 预检：直接 204，不进入业务 handler，且头完整。
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodOptions, "https://api.example.com/api/ping", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "Idempotency-Key,X-CSRF-Token,X-LD-Auth-Mode")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("预检应 204，实际 %d", w.Code)
	}
	if handlerHit {
		t.Fatal("预检不应进入业务 handler")
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("Allow-Origin=%q", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("Bearer 跨域面不应返回 Allow-Credentials，实际 %q", got)
	}
	allowHeaders := w.Header().Get("Access-Control-Allow-Headers")
	for _, want := range []string{"Idempotency-Key", "X-CSRF-Token", "X-LD-Auth-Mode", "Range", "If-None-Match", "Cache-Control", "Pragma"} {
		if !strings.Contains(allowHeaders, want) {
			t.Errorf("Allow-Headers 缺少 %s：%q", want, allowHeaders)
		}
	}
	expose := w.Header().Get("Access-Control-Expose-Headers")
	for _, want := range []string{"ETag", "X-CSRF-Token", "X-Request-ID", "Retry-After", "Content-Disposition", "Content-Range"} {
		if !strings.Contains(expose, want) {
			t.Errorf("Expose-Headers 缺少 %s：%q", want, expose)
		}
	}
	if got := w.Header().Get("Vary"); !strings.Contains(got, "Origin") {
		t.Fatalf("Vary=%q，必须含 Origin", got)
	}

	// 非白名单来源不回显。
	evil := httptest.NewRecorder()
	ereq := httptest.NewRequest(http.MethodGet, "https://api.example.com/api/ping", nil)
	ereq.Header.Set("Origin", "https://evil.example.com")
	r.ServeHTTP(evil, ereq)
	if got := evil.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("恶意来源不应获得 Allow-Origin，实际 %q", got)
	}
}
