package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestTrackInflightExcludesProbeAndInternal 守排空口径：探针、健康检查与执行节点
// 内部长轮询都不算在途业务请求，否则升级排空永远归不了零。
func TestTrackInflightExcludesProbeAndInternal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	httpInflight.Store(0)
	r := gin.New()
	r.Use(TrackInflight())

	var seen int64
	r.GET("/api/health", func(c *gin.Context) {
		seen = HTTPInflight()
		c.Status(http.StatusOK)
	})
	r.GET("/metrics", func(c *gin.Context) {
		seen = HTTPInflight()
		c.Status(http.StatusOK)
	})
	r.GET("/internal/canvas/worker/calls/claim", func(c *gin.Context) {
		seen = HTTPInflight()
		c.Status(http.StatusOK)
	})
	r.GET("/api/canvas/projects", func(c *gin.Context) {
		seen = HTTPInflight()
		c.Status(http.StatusOK)
	})

	cases := []struct {
		path string
		want int64
	}{
		{"/api/health", 0},
		{"/metrics", 0},
		{"/internal/canvas/worker/calls/claim", 0},
		{"/api/canvas/projects", 1},
	}
	for _, tc := range cases {
		seen = -1
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s status = %d", tc.path, w.Code)
		}
		if seen != tc.want {
			t.Fatalf("%s 执行中 inflight = %d，期望 %d", tc.path, seen, tc.want)
		}
		if got := HTTPInflight(); got != 0 {
			t.Fatalf("%s 结束后 inflight 泄漏为 %d", tc.path, got)
		}
	}
}
