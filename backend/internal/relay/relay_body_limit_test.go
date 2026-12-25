package relay

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/middleware"
)

func TestRelayBodyLimitSelectsChatTier(t *testing.T) {
	if got := relayBodyLimitFor(kindChat, "application/json"); got != middleware.MaxChatBodyBytes {
		t.Fatalf("chat 上限应为 %d，实际 %d", middleware.MaxChatBodyBytes, got)
	}
	if got := relayBodyLimitFor(kindMessages, "application/json"); got != middleware.MaxChatBodyBytes {
		t.Fatalf("messages 上限应为 %d，实际 %d", middleware.MaxChatBodyBytes, got)
	}
	if got := relayBodyLimitFor(kindEmbeddings, "application/json"); got != middleware.MaxRelayBodyBytes {
		t.Fatalf("非对话端点应保持 %d，实际 %d", middleware.MaxRelayBodyBytes, got)
	}
	if got := relayBodyLimitFor(kindImagesEdits, "multipart/form-data; boundary=b"); got != middleware.UploadBodyCap() {
		t.Fatalf("multipart 应走上传上限 %d，实际 %d", middleware.UploadBodyCap(), got)
	}
}

func TestReadRelayBodyUsesPreloadedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newContext := func(body string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
		return c
	}

	c := newContext("original")
	SetPreloadedBody(c, []byte(`{"rewritten":true}`))
	body, tooLarge, err := readRelayBody(c, kindChat, "application/json")
	if err != nil || tooLarge {
		t.Fatalf("预读 body 应直接放行：tooLarge=%v err=%v", tooLarge, err)
	}
	if string(body) != `{"rewritten":true}` {
		t.Fatalf("应优先使用预读 body，实际 %q", body)
	}

	c = newContext("from-request")
	body, tooLarge, err = readRelayBody(c, kindChat, "application/json")
	if err != nil || tooLarge || string(body) != "from-request" {
		t.Fatalf("无预读 body 时应读取 Request.Body：body=%q tooLarge=%v err=%v", body, tooLarge, err)
	}

	c = newContext("")
	SetPreloadedBody(c, bytes.Repeat([]byte("a"), middleware.MaxRelayBodyBytes+1))
	_, tooLarge, err = readRelayBody(c, kindEmbeddings, "application/json")
	if err != nil || !tooLarge {
		t.Fatalf("预读 body 超限必须返回 tooLarge：tooLarge=%v err=%v", tooLarge, err)
	}
}
