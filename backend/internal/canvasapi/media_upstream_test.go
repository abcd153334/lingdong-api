package canvasapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/pkg/errs"
)

func TestUpstreamMessage(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"标准信封 message", `{"code":402,"message":"渠道余额不足","error_code":"x","data":null}`, "渠道余额不足"},
		{"嵌套 error.message", `{"error":{"message":"bad key"}}`, "bad key"},
		{"非 JSON 响应体", `<html>502</html>`, ""},
		{"空信封", `{}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := upstreamMessage([]byte(tc.raw)); got != tc.want {
				t.Fatalf("upstreamMessage = %q，期望 %q", got, tc.want)
			}
		})
	}

	long := strings.Repeat("字", 600)
	got := upstreamMessage([]byte(`{"message":"` + long + `"}`))
	if len([]rune(got)) != 513 || !strings.HasSuffix(got, "…") {
		t.Fatalf("超长文案应截断到 512 + 省略号，实际长度 %d", len([]rune(got)))
	}
}

func TestUpstreamErrorText(t *testing.T) {
	if got := (&upstreamError{status: 402}).Error(); got != "模型服务返回 HTTP 402" {
		t.Fatalf("无文案时应只给状态码：%q", got)
	}
	if got := (&upstreamError{status: 402, message: "余额不足"}).Error(); got != "模型服务返回 HTTP 402：余额不足" {
		t.Fatalf("带文案时应拼接：%q", got)
	}
}

// 媒体上游失败必须落到 502 + 可读文案，而不是经 fail() 变成裸 500。
func TestFailMediaErr(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newContext := func() (*gin.Context, *httptest.ResponseRecorder) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/canvas/projects/p1/media/generate", nil)
		return c, recorder
	}

	c, recorder := newContext()
	failMediaErr(c, &upstreamError{status: 402, message: "渠道余额不足"})
	if recorder.Code != 502 {
		t.Fatalf("上游失败应 502，实际 %d：%s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Message   string `json:"message"`
		ErrorCode string `json:"error_code"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应体不是合法 JSON：%v", err)
	}
	if body.ErrorCode != errs.CodeUserAIProviderError {
		t.Fatalf("错误码不符：%+v", body)
	}
	if body.Message != "模型服务暂时无法处理，请稍后重试" || strings.Contains(body.Message, "渠道余额不足") {
		t.Fatalf("对外文案必须为 L1 且不含上游信息：%+v", body)
	}

	// 非上游错误保持原有映射（不改变既有语义）。
	c, recorder = newContext()
	failMediaErr(c, errs.CanvasProjectNotFound)
	if recorder.Code != 404 {
		t.Fatalf("非上游错误应保持原映射，实际 %d：%s", recorder.Code, recorder.Body.String())
	}

	// 未包装的普通错误仍走 fail() 兜底（500），由新增日志留痕。
	c, recorder = newContext()
	failMediaErr(c, errors.New("boom"))
	if recorder.Code != 500 {
		t.Fatalf("普通错误应保持 500，实际 %d：%s", recorder.Code, recorder.Body.String())
	}
}
