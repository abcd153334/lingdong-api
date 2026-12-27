package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/apps/default/model"
	"lingdong-api/internal/service/storage"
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

func TestFailWorkAssetObjectNotFoundIs404NoStore(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/apps/default/works/01/assets/cover", nil)
	failWorkAsset(c, storage.Ref{Backend: "oss", Bucket: "ling-ai", Key: "works/x/cover/y.jpg"}, storage.ErrObjectNotFound)
	if w.Code != http.StatusNotFound {
		t.Fatalf("对象缺失必须返回 404，实际 %d", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("错误响应必须 no-store，实际 %q", got)
	}
	if got := w.Header().Get("ETag"); got != "" {
		t.Fatalf("错误响应不应带 ETag，实际 %q", got)
	}
	if !strings.Contains(w.Body.String(), `"file_not_found"`) {
		t.Fatalf("错误码应为 file_not_found: %s", w.Body.String())
	}
}

func TestServeWorkAssetFileMissingBackendDoesNotCacheError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	asset := &model.WorkAsset{SHA256: "abc123", ContentType: "image/png", SizeBytes: 10, StorageBackend: "no-such-backend", StorageKey: "works/x/cover/y.jpg"}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(method, "/api/apps/default/works/01/assets/cover", nil)
		serveWorkAssetFile(c, asset, "public, max-age=60")
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s 后端缺失应 503，实际 %d", method, w.Code)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("%s 错误响应必须 no-store，实际 %q", method, got)
		}
		if got := w.Header().Get("ETag"); got != "" {
			t.Fatalf("%s 错误响应不应带 ETag，实际 %q", method, got)
		}
	}
}
