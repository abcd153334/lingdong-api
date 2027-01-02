package canvasapi

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/errs"
)

func TestPickASRResponseFormat(t *testing.T) {
	disabled := false
	enabled := true
	if got := pickASRResponseFormat([]modelcap.Option{
		{Value: "srt", Enabled: &enabled},
		{Value: "verbose_json", Enabled: &disabled},
	}); got != "srt" {
		t.Fatalf("应跳过停用项并回退 srt，实际 %q", got)
	}
	if got := pickASRResponseFormat([]modelcap.Option{
		{Value: "srt", Enabled: &enabled},
		{Value: "verbose_json"},
	}); got != "verbose_json" {
		t.Fatalf("应优先 verbose_json，实际 %q", got)
	}
	if got := pickASRResponseFormat([]modelcap.Option{{Value: "json"}}); got != "" {
		t.Fatalf("无时间戳格式应返回空，实际 %q", got)
	}
}

func readASRMultipart(t *testing.T, body []byte, contentType string) (map[string][]string, string, string, string) {
	t.Helper()
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" {
		t.Fatalf("Content-Type 非法: %q (%v)", contentType, err)
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	fields := map[string][]string{}
	var filename, fileType, fileBody string
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("读取 multipart 失败: %v", err)
		}
		data, _ := io.ReadAll(part)
		if part.FormName() == "file" {
			filename = part.FileName()
			fileType = part.Header.Get("Content-Type")
			fileBody = string(data)
			continue
		}
		fields[part.FormName()] = append(fields[part.FormName()], string(data))
	}
	return fields, filename, fileType, fileBody
}

func TestBuildASRMultipart(t *testing.T) {
	body, contentType, err := buildASRMultipart("assets/voice.mp3", []byte("audio-bytes"), asrMultipartOptions{
		Model:                  "qwen-asr",
		ResponseFormat:         "verbose_json",
		SpeakerDiarization:     true,
		TimestampGranularities: []string{"segment"},
	})
	if err != nil {
		t.Fatalf("构造 multipart 失败: %v", err)
	}
	fields, filename, fileType, fileBody := readASRMultipart(t, body, contentType)
	if got := fields["model"]; len(got) != 1 || got[0] != "qwen-asr" {
		t.Fatalf("model 字段不符: %+v", fields)
	}
	if got := fields["response_format"]; len(got) != 1 || got[0] != "verbose_json" {
		t.Fatalf("response_format 字段不符: %+v", fields)
	}
	if got := fields["speaker_diarization"]; len(got) != 1 || got[0] != "true" {
		t.Fatalf("speaker_diarization 字段不符: %+v", fields)
	}
	if got := fields["timestamp_granularities[]"]; len(got) != 1 || got[0] != "segment" {
		t.Fatalf("timestamp_granularities[] 字段不符: %+v", fields)
	}
	if filename != "voice.mp3" || fileBody != "audio-bytes" || !strings.HasPrefix(fileType, "audio/") {
		t.Fatalf("文件 part 不符: filename=%q type=%q body=%q", filename, fileType, fileBody)
	}
}

func TestBuildASRMultipartOmitsUnsupportedFields(t *testing.T) {
	body, contentType, err := buildASRMultipart("assets/voice.mp3", []byte("audio-bytes"), asrMultipartOptions{
		Model:          "qwen-asr",
		ResponseFormat: "verbose_json",
	})
	if err != nil {
		t.Fatalf("构造 multipart 失败: %v", err)
	}
	fields, _, _, _ := readASRMultipart(t, body, contentType)
	if _, ok := fields["speaker_diarization"]; ok {
		t.Fatalf("未声明说话人分离时不应发送 speaker_diarization: %+v", fields)
	}
	if _, ok := fields["timestamp_granularities[]"]; ok {
		t.Fatalf("未启用 segment 粒度时不应发送 timestamp_granularities[]: %+v", fields)
	}
}

func TestASRResponseToSRTVerboseJSON(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"text":     "你好世界",
		"duration": 3.5,
		"segments": []map[string]any{
			{"start": 0, "end": 1.25, "text": "你好"},
			{"start": 1.25, "end": 3.5, "text": " 世界 "},
			{"start": 3.5, "end": 3.5, "text": "忽略"},
		},
	})
	srt, err := asrResponseToSRT("verbose_json", raw)
	if err != nil {
		t.Fatalf("转换失败: %v", err)
	}
	want := "1\n00:00:00,000 --> 00:00:01,250\n你好\n\n2\n00:00:01,250 --> 00:00:03,500\n世界"
	if srt != want {
		t.Fatalf("SRT 不符:\n%s\nwant:\n%s", srt, want)
	}
}

func TestASRResponseToSRTFallbackAndSRT(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"text": "整段文字", "duration": 2.0})
	srt, err := asrResponseToSRT("verbose_json", raw)
	if err != nil || !strings.Contains(srt, "00:00:00,000 --> 00:00:02,000") || !strings.Contains(srt, "整段文字") {
		t.Fatalf("无 segments 兜底失败: %q (%v)", srt, err)
	}
	if got, err := asrResponseToSRT("srt", []byte("1\n00:00:00,000 --> 00:00:01,000\nhi\n")); err != nil || !strings.HasPrefix(got, "1\n") {
		t.Fatalf("srt 透传失败: %q (%v)", got, err)
	}
	if _, err := asrResponseToSRT("verbose_json", []byte("{}")); err == nil {
		t.Fatal("无有效字幕应报错")
	}
	if _, err := asrResponseToSRT("srt", []byte("   ")); err == nil {
		t.Fatal("空 srt 应报错")
	}
}

func TestFailASRRelayMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		status int
		body   string
		code   string
		http   int
	}{
		{http.StatusRequestEntityTooLarge, `{}`, errs.CodeAudioTooLarge, http.StatusRequestEntityTooLarge},
		{http.StatusBadRequest, `{"error":{"code":"audio_format_unsupported","message":"bad"}}`, errs.CodeAudioFormatUnsupported, http.StatusBadRequest},
		{http.StatusBadRequest, `{"error":{"code":"response_format_unsupported","message":"bad"}}`, errs.CodeResponseFormatUnsupported, http.StatusBadRequest},
		{http.StatusConflict, `{"error":{"code":"idempotent_replay","message":"dup"}}`, errs.CodeIdempotentReplay, http.StatusConflict},
		{http.StatusBadGateway, `{}`, errs.CodeUserAIProviderError, http.StatusBadGateway},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		failASRRelay(c, tc.status, []byte(tc.body))
		if rec.Code != tc.http {
			t.Fatalf("status=%d body=%s: http=%d want=%d", tc.status, tc.body, rec.Code, tc.http)
		}
		var payload struct {
			ErrorCode string `json:"error_code"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || payload.ErrorCode != tc.code {
			t.Fatalf("status=%d body=%s: code=%q want=%q (%v)", tc.status, tc.body, payload.ErrorCode, tc.code, err)
		}
	}
}

func TestBodyCapture(t *testing.T) {
	capture := &bodyCapture{header: http.Header{}}
	capture.Header().Set("Content-Type", "application/json")
	capture.WriteHeader(http.StatusOK)
	_, _ = capture.Write([]byte(`{"srt":"x"}`))
	if capture.status != http.StatusOK || string(capture.body()) != `{"srt":"x"}` {
		t.Fatalf("bodyCapture 记录不符: status=%d body=%s", capture.status, capture.body())
	}
}
func TestEditorTranscriptionsUserRequiresMultipart(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/canvas-desktop/editor/transcriptions", strings.NewReader("{}"))
	ctx.Request.Header.Set("Content-Type", "application/json")
	ctx.Set("user_id", uint64(7))
	editorTranscriptionsUser(ctx)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非 multipart 请求应返回 400，实际 %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "请上传音频文件") {
		t.Fatalf("错误文案不符: %s", rec.Body.String())
	}
}
