package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// 下载处置：默认保持内联/安全类型 attachment；download=1 强制附件并带安全文件名。
func TestDownloadArtifactDisposition(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newCtx := func(query, filename string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/api/file"+query, nil)
		if filename != "" {
			c.Set("download_filename", filename)
		}
		return c
	}

	if got := downloadArtifactDisposition(newCtx("", ""), true); got != "inline" {
		t.Fatalf("默认安全类型应为 inline，实际 %q", got)
	}
	if got := downloadArtifactDisposition(newCtx("", ""), false); got != "attachment" {
		t.Fatalf("非安全类型应为 attachment，实际 %q", got)
	}
	got := downloadArtifactDisposition(newCtx("?download=1", "report 1.png"), true)
	if !strings.HasPrefix(got, "attachment") || !strings.Contains(got, "report") {
		t.Fatalf("download=1 应强制附件并带文件名，实际 %q", got)
	}
	if got := downloadArtifactDisposition(newCtx("?download=1", ""), true); got != "attachment" {
		t.Fatalf("无文件名时也应强制 attachment，实际 %q", got)
	}
}
