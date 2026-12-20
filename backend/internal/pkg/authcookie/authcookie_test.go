package authcookie

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/service/session"
)

func withEnv(t *testing.T, key, value string) {
	t.Helper()
	old, had := os.LookupEnv(key)
	if err := os.Setenv(key, value); err != nil {
		t.Fatal(err)
	}
	conf.Load()
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
		conf.Load()
	})
}

func TestSetSessionEmitsCsrfHeaderAndSameSite(t *testing.T) {
	withEnv(t, "LD_COOKIE_SAMESITE", "none")
	withEnv(t, "LD_COOKIE_SECURE", "true")

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	SetSession(c, "lds_ticket", "csrf-token", 3600)

	if got := w.Header().Get(session.CSRFHeaderName); got != "csrf-token" {
		t.Fatalf("X-CSRF-Token = %q，期望 csrf-token", got)
	}
	cookies := w.Result().Cookies()
	if len(cookies) < 2 {
		t.Fatalf("应写会话与 CSRF Cookie，实际 %d", len(cookies))
	}
	for _, ck := range cookies {
		if ck.SameSite != http.SameSiteNoneMode {
			t.Fatalf("%s SameSite=%v，期望 None", ck.Name, ck.SameSite)
		}
		if !ck.Secure {
			t.Fatalf("%s 必须带 Secure（SameSite=None 要求）", ck.Name)
		}
	}
}

func TestClearRemovesCsrfHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Header(session.CSRFHeaderName, "stale")
	Clear(c)
	if got := w.Header().Get(session.CSRFHeaderName); got != "" {
		t.Fatalf("Clear 后 X-CSRF-Token 应清空，实际 %q", got)
	}
}
