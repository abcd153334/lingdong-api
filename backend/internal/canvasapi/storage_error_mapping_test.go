package canvasapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/service/storage"
)

func TestFailMapsStorageObjectNotFoundTo404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/canvas/projects/p/paths/content", nil)

	fail(c, fmt.Errorf("open: %w", storage.ErrObjectNotFound))

	if w.Code != http.StatusNotFound {
		t.Fatalf("对象缺失应返回 404，实际 %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"file_not_found"`) {
		t.Fatalf("错误码应为 file_not_found: %s", w.Body.String())
	}
}

func TestFailMapsStorageBackendMissingTo503(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/canvas/projects/p/paths/content", nil)

	fail(c, errors.Join(storage.ErrBackendGone, errors.New("unknown")))

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("后端缺失应返回 503，实际 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `"storage_backend_missing"`) {
		t.Fatalf("错误码应为 storage_backend_missing: %s", w.Body.String())
	}
}
