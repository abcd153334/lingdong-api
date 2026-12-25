package canvasapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/canvasjob"
	"lingdong-api/internal/middleware"
)

func TestRewriteModelPreservesRawFields(t *testing.T) {
	raw := []byte(`{"model":"cloud:old","temperature":0.7,"max_tokens":9007199254740993,"tools":[{"type":"function"}]}`)
	out, err := rewriteModel(raw, "deepseek-v4.1-flash")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	if string(body["model"]) != `"deepseek-v4.1-flash"` {
		t.Fatalf("model 未替换：%s", body["model"])
	}
	if string(body["max_tokens"]) != "9007199254740993" {
		t.Fatalf("大整数被改写：%s", body["max_tokens"])
	}
	if string(body["tools"]) == "" {
		t.Fatal("tools 字段丢失")
	}
}

func TestUnsupportedGatewayInputUsesModelConfig(t *testing.T) {
	raw := []byte(`{"model":"x","messages":[{"role":"user","content":[{"type":"text","text":"看"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}},{"type":"input_audio","input_audio":{"data":"AA==","format":"wav"}},{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AA=="}}]}]}`)

	if input, bad := unsupportedGatewayInput(raw, ChatInputCaps{Image: true, Audio: false, Video: false}); !bad || input != "音频" {
		t.Fatalf("应识别音频不支持，实际 input=%q bad=%v", input, bad)
	}
	if input, bad := unsupportedGatewayInput(raw, ChatInputCaps{Image: true, Audio: true, Video: true}); bad {
		t.Fatalf("模型配置允许时不应拦截，实际 input=%q", input)
	}
}

func TestGatewayBodyLimitHasRoomForMultimodalHistory(t *testing.T) {
	if middleware.MaxChatBodyBytes <= 8<<20 {
		t.Fatalf("网关请求上限 %d 不应低于旧值 8MiB", middleware.MaxChatBodyBytes)
	}
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func TestLLMGatewayProtocolErrorsUseOpenAIEnvelope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/v1/chat/completions", func(c *gin.Context) {
		if c.GetHeader("X-Test-Claims") == "1" {
			c.Set("canvas_run_claims", &canvasjob.RunClaims{UserID: 1, ProjectID: "p1", EntryID: "e1"})
		}
		llmChatCompletions(c)
	})
	assertErrorEnvelope := func(w *httptest.ResponseRecorder, wantStatus int) {
		t.Helper()
		if w.Code != wantStatus {
			t.Fatalf("状态码应为 %d，实际 %d：%s", wantStatus, w.Code, w.Body.String())
		}
		var body struct {
			Error map[string]any `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("响应不是 JSON：%v %s", err, w.Body.String())
		}
		if body.Error == nil || body.Error["message"] == nil {
			t.Fatalf("协议面错误体必须包含 error.message：%s", w.Body.String())
		}
	}

	// 未鉴权：401 + OpenAI 错误体。
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{}`)))
	assertErrorEnvelope(w, http.StatusUnauthorized)

	// 读体触发 MaxBytesError：413 + OpenAI 错误体，且错误码不能命中 pi-ai 溢出正则 request_too_large。
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", failingReader{err: &http.MaxBytesError{Limit: middleware.MaxChatBodyBytes}})
	req.Header.Set("X-Test-Claims", "1")
	r.ServeHTTP(w, req)
	assertErrorEnvelope(w, http.StatusRequestEntityTooLarge)
	if strings.Contains(w.Body.String(), "request_too_large") {
		t.Fatalf("413 错误体不得包含 pi-ai 溢出正则 request_too_large：%s", w.Body.String())
	}
	var tooLarge struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &tooLarge); err != nil {
		t.Fatalf("413 响应不是 JSON：%v", err)
	}
	if tooLarge.Error.Code != chatPayloadTooLargeCode {
		t.Fatalf("413 错误码应为 %s，实际 %q", chatPayloadTooLargeCode, tooLarge.Error.Code)
	}

	// 非法 JSON：400 + OpenAI 错误体。
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", io.NopCloser(strings.NewReader(`{`)))
	req.Header.Set("X-Test-Claims", "1")
	r.ServeHTTP(w, req)
	assertErrorEnvelope(w, http.StatusBadRequest)
}
