package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/pkg/errs"
)

func TestFailRateLimitUsesProtocolEnvelopeOnCanvasLLM(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/canvas-llm/v1/chat/completions", nil)
	failRateLimit(c, errs.RateLimited)

	if w.Code != errs.RateLimited.HTTP {
		t.Fatalf("状态码应为 %d，实际 %d", errs.RateLimited.HTTP, w.Code)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON：%v %s", err, w.Body.String())
	}
	if _, ok := body["error"]; !ok {
		t.Fatalf("协议面限流必须返回 OpenAI error 形状：%s", w.Body.String())
	}
	if _, ok := body["error_code"]; ok {
		t.Fatalf("协议面限流不应出现控制面字段 error_code：%s", w.Body.String())
	}
}

func TestFailRateLimitKeepsControlEnvelope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/canvas/projects", nil)
	failRateLimit(c, errs.RateLimited)

	if w.Code != errs.RateLimited.HTTP {
		t.Fatalf("状态码应为 %d，实际 %d", errs.RateLimited.HTTP, w.Code)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是 JSON：%v %s", err, w.Body.String())
	}
	if _, ok := body["error_code"]; !ok {
		t.Fatalf("控制面限流应保持 {code,message,error_code,data} 信封：%s", w.Body.String())
	}
	if _, ok := body["error"]; ok {
		t.Fatalf("控制面限流不应返回 OpenAI error 形状：%s", w.Body.String())
	}
}
