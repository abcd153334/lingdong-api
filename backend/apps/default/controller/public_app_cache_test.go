package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRespondCachedWeakETagNotModified(t *testing.T) {
	gin.SetMode(gin.TestMode)
	payload := gin.H{"ok": true}

	first := httptest.NewRecorder()
	c1, _ := gin.CreateTestContext(first)
	c1.Request = httptest.NewRequest(http.MethodGet, "/api/apps/default/plugin-catalog", nil)
	respondCached(c1, payload, 60)
	if first.Code != http.StatusOK || first.Header().Get("ETag") == "" {
		t.Fatalf("首次响应应 200 且带 ETag，实际 %d %q", first.Code, first.Header().Get("ETag"))
	}
	etag := first.Header().Get("ETag")
	strong := strings.TrimPrefix(etag, "W/")

	for _, inm := range []string{etag, strong, "W/" + strong, `"other", ` + strong, `*`} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/apps/default/plugin-catalog", nil)
		c.Request.Header.Set("If-None-Match", inm)
		respondCached(c, payload, 60)
		if w.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match=%q 应 304，实际 %d", inm, w.Code)
		}
		if w.Header().Get("ETag") != etag || w.Header().Get("Cache-Control") != "public, max-age=60" {
			t.Fatalf("304 缺少缓存头：ETag=%q Cache-Control=%q", w.Header().Get("ETag"), w.Header().Get("Cache-Control"))
		}
		if w.Body.Len() != 0 {
			t.Fatalf("304 不应有正文")
		}
	}
}
