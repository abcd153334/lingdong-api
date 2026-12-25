package controller

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestContractRequestKeyAllowsWebToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest(http.MethodGet, "/api/model-contracts", nil)
	req.Header.Set("Authorization", "Bearer lda_web-session-token")
	c.Request = req
	key, ok := contractRequestKey(c)
	if !ok || key != nil {
		t.Fatalf("lda_ 应作为公开会话访问契约，不应按 API KEY 校验: key=%v ok=%v", key, ok)
	}
}
