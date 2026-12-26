package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/apps/default/model"
)

func TestServeWorkAssetFileNotModifiedKeepsCacheHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	asset := &model.WorkAsset{SHA256: "abc123", ContentType: "image/png", SizeBytes: 10}

	for _, inm := range []string{`"abc123"`, `W/"abc123"`, `"other", "abc123"`, `*`} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/apps/default/works/01/assets/cover", nil)
		c.Request.Header.Set("If-None-Match", inm)

		serveWorkAssetFile(c, asset, "public, max-age=60")

		if w.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match=%q 应回 304，实际 %d", inm, w.Code)
		}
		if got := w.Header().Get("ETag"); got != `"abc123"` {
			t.Fatalf("304 缺少 ETag，实际 %q", got)
		}
		if got := w.Header().Get("Cache-Control"); got != "public, max-age=60" {
			t.Fatalf("304 缺少 Cache-Control，实际 %q", got)
		}
		if got := w.Header().Get("Accept-Ranges"); got != "bytes" {
			t.Fatalf("304 缺少 Accept-Ranges，实际 %q", got)
		}
		if got := w.Header().Get("Content-Type"); got != "" {
			t.Fatalf("304 不应带 Content-Type，实际 %q", got)
		}
		if w.Body.Len() != 0 {
			t.Fatalf("304 不应有响应体，实际 %q", w.Body.String())
		}
	}
}
