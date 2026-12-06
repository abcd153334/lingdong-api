package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/modelcontract"
)

func withAudioParam(t *testing.T, param *modelcontract.ParamElement) {
	t.Helper()
	prev := audioReferenceParam
	audioReferenceParam = func(string) (*modelcontract.ParamElement, error) { return param, nil }
	t.Cleanup(func() { audioReferenceParam = prev })
}

func withAudioUpload(t *testing.T, url string) *[]byte {
	t.Helper()
	prev := audioReferenceUpload
	got := &[]byte{}
	audioReferenceUpload = func(_ context.Context, _ *gin.Context, _ string, data []byte) (string, error) {
		*got = append([]byte(nil), data...)
		return url, nil
	}
	t.Cleanup(func() { audioReferenceUpload = prev })
	return got
}

func decodeAudioFields(t *testing.T, in *audioSpeechInput) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(in.jsonBody(), &got); err != nil {
		t.Fatalf("归一化结果不是 JSON: %v", err)
	}
	return got
}

func audioTestContext() *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/audio/speech", nil)
	return c
}

func buildAudioMultipart(t *testing.T, fields map[string]string,
	files []struct {
		field    string
		filename string
		data     []byte
	}) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	for _, f := range files {
		fw, err := w.CreateFormFile(f.field, f.filename)
		if err != nil {
			t.Fatalf("创建表单文件失败: %v", err)
		}
		if _, err := fw.Write(f.data); err != nil {
			t.Fatalf("写入表单文件失败: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("关闭 multipart 失败: %v", err)
	}
	return buf.Bytes(), w.FormDataContentType()
}

func wavBytes() []byte {
	return []byte("RIFF\x24\x00\x00\x00WAVEfmt ")
}

func m4aBytes() []byte {
	return append([]byte{0, 0, 0, 0x20}, []byte("ftypM4A ")...)
}

func TestAudioSpeechJSONVoiceOnly(t *testing.T) {
	withAudioParam(t, nil)
	body := []byte(`{"model":"tts-1","input":"你好","voice":"alloy"}`)
	in, err := prepareAudioSpeechInput(body, body, "application/json", "tts-1")
	if err != nil {
		t.Fatalf("不应失败: %v", err)
	}
	got := decodeAudioFields(t, in)
	if got["voice"] != "alloy" {
		t.Fatalf("voice 应保留: %+v", got)
	}
	if got["model"] != "tts-1" {
		t.Fatalf("model 应被归一化为 head.Model: %+v", got)
	}
}

func TestAudioSpeechJSONReferenceWins(t *testing.T) {
	withAudioParam(t, &modelcontract.ParamElement{Key: "reference_audio"})
	body := []byte(`{"model":"indextts2","input":"你好","voice":"alloy","reference_audio":"https://example.com/v.wav"}`)
	in, err := prepareAudioSpeechInput(body, body, "application/json", "indextts2")
	if err != nil {
		t.Fatalf("不应失败: %v", err)
	}
	got := decodeAudioFields(t, in)
	if got["reference_audio"] != "https://example.com/v.wav" {
		t.Fatalf("reference_audio 应保留: %+v", got)
	}
	if _, ok := got["voice"]; ok {
		t.Fatalf("reference_audio 优先时 voice 必须删除: %+v", got)
	}
}

func TestAudioSpeechJSONReferenceMustBeString(t *testing.T) {
	withAudioParam(t, nil)
	body := []byte(`{"model":"m","input":"你好","reference_audio":123}`)
	if _, err := prepareAudioSpeechInput(body, body, "application/json", "m"); err == nil {
		t.Fatal("非字符串 reference_audio 应报错")
	}
}

func TestAudioSpeechInputValidation(t *testing.T) {
	withAudioParam(t, nil)
	cases := []struct {
		name string
		body string
		want string
	}{
		{"missing", `{"model":"m"}`, "input 不能为空"},
		{"blank", `{"model":"m","input":"   "}`, "input 不能为空"},
		{"too-long", `{"model":"m","input":"` + strings.Repeat("a", audioSpeechMaxInputRunes+1) + `"}`, "超过"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := []byte(c.body)
			_, err := prepareAudioSpeechInput(body, body, "application/json", "m")
			var ce *CallerParamError
			if !errors.As(err, &ce) || !strings.Contains(ce.Msg, c.want) {
				t.Fatalf("错误应包含 %q，实际 %v", c.want, err)
			}
		})
	}
}

func TestAudioSpeechReferenceUnsupported(t *testing.T) {
	withAudioParam(t, nil)
	body := []byte(`{"model":"tts-1","input":"你好","reference_audio":"https://example.com/v.wav"}`)
	_, err := prepareAudioSpeechInput(body, body, "application/json", "tts-1")
	var ce *CallerParamError
	if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "不支持参考音频") {
		t.Fatalf("应报不支持参考音频，实际 %v", err)
	}
}

func TestAudioSpeechReferenceRequired(t *testing.T) {
	yes := true
	withAudioParam(t, &modelcontract.ParamElement{Key: "reference_audio", Required: &yes})
	body := []byte(`{"model":"indextts2","input":"你好"}`)
	_, err := prepareAudioSpeechInput(body, body, "application/json", "indextts2")
	var ce *CallerParamError
	if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "缺少必填参数 reference_audio") {
		t.Fatalf("应报缺少参考音频，实际 %v", err)
	}
}

func TestAudioSpeechMultipartReference(t *testing.T) {
	withAudioParam(t, &modelcontract.ParamElement{Key: "reference_audio"})
	uploaded := withAudioUpload(t, "https://cdn.example.com/ref.wav")

	body, ct := buildAudioMultipart(t,
		map[string]string{"model": "indextts2", "input": "你好", "voice": "alloy"},
		[]struct {
			field    string
			filename string
			data     []byte
		}{{"reference_audio", "ref.wav", wavBytes()}})

	in, err := prepareAudioSpeechInput(body, body, ct, "indextts2")
	if err != nil {
		t.Fatalf("Phase A 不应失败: %v", err)
	}
	if in.pendingRef == nil {
		t.Fatal("Phase A 应保留待上传文件")
	}
	before := decodeAudioFields(t, in)
	if _, ok := before["voice"]; ok {
		t.Fatalf("参考音频模式下 voice 应删除: %+v", before)
	}
	if _, ok := before["reference_audio"]; ok {
		t.Fatalf("Phase A 不应提前写入直链: %+v", before)
	}

	if err := materializeAudioSpeechReference(audioTestContext(), in); err != nil {
		t.Fatalf("Phase B 不应失败: %v", err)
	}
	if string(*uploaded) != string(wavBytes()) {
		t.Fatalf("上传内容不符: %q", *uploaded)
	}
	after := decodeAudioFields(t, in)
	if after["reference_audio"] != "https://cdn.example.com/ref.wav" {
		t.Fatalf("Phase B 未注入直链: %+v", after)
	}
}

func TestAudioSpeechMultipartRejectsMultipleReferenceFiles(t *testing.T) {
	withAudioParam(t, &modelcontract.ParamElement{Key: "reference_audio"})
	body, ct := buildAudioMultipart(t,
		map[string]string{"model": "indextts2", "input": "你好"},
		[]struct {
			field    string
			filename string
			data     []byte
		}{
			{"reference_audio", "a.wav", wavBytes()},
			{"reference_audio", "b.wav", wavBytes()},
		})
	_, err := prepareAudioSpeechInput(body, body, ct, "indextts2")
	if err == nil || !strings.Contains(err.Error(), "只支持一个参考音频") {
		t.Fatalf("多个参考音频应报错，实际 %v", err)
	}
}

func TestAudioSpeechMultipartRejectsNonAudio(t *testing.T) {
	withAudioParam(t, &modelcontract.ParamElement{Key: "reference_audio"})
	body, ct := buildAudioMultipart(t,
		map[string]string{"model": "indextts2", "input": "你好"},
		[]struct {
			field    string
			filename string
			data     []byte
		}{{"reference_audio", "ref.wav", []byte("hello, not audio")}})
	_, err := prepareAudioSpeechInput(body, body, ct, "indextts2")
	if err == nil || !strings.Contains(err.Error(), "参考音频只接受") {
		t.Fatalf("非音频应报错，实际 %v", err)
	}
}

func TestAudioSpeechMultipartAcceptsM4A(t *testing.T) {
	withAudioParam(t, &modelcontract.ParamElement{Key: "reference_audio"})
	body, ct := buildAudioMultipart(t,
		map[string]string{"model": "indextts2", "input": "你好"},
		[]struct {
			field    string
			filename string
			data     []byte
		}{{"reference_audio", "ref.m4a", m4aBytes()}})
	in, err := prepareAudioSpeechInput(body, body, ct, "indextts2")
	if err != nil {
		t.Fatalf("m4a 应通过音频族校验: %v", err)
	}
	if in.pendingRef == nil {
		t.Fatal("m4a 文件应进入待上传")
	}
}

// ftyp 容器同时覆盖 m4a 与 mp4；后缀不是音频类别时必须拒绝，
// 否则一个 mp4 视频能通过魔数族校验并被当成参考音频上传。
func TestAudioSpeechMultipartRejectsVideoContainer(t *testing.T) {
	withAudioParam(t, &modelcontract.ParamElement{Key: "reference_audio"})
	body, ct := buildAudioMultipart(t,
		map[string]string{"model": "indextts2", "input": "你好"},
		[]struct {
			field    string
			filename string
			data     []byte
		}{{"reference_audio", "ref.mp4", m4aBytes()}})
	_, err := prepareAudioSpeechInput(body, body, ct, "indextts2")
	if err == nil || !strings.Contains(err.Error(), "参考音频只接受") {
		t.Fatalf("mp4 容器应被拒绝，实际 %v", err)
	}
}
