package adapters

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"lingdong-api/internal/relay"
)

func qwenTestConfig(baseURL string) *relay.ChannelConfig {
	return &relay.ChannelConfig{ID: 1, Name: "qwen-test", BaseURL: baseURL, APIKey: "sk-test"}
}

func wavBytes(seconds int) []byte {
	dataLen := 8000 * 2 * seconds
	buf := bytes.NewBuffer(nil)
	buf.WriteString("RIFF")
	_ = binaryWriteU32(buf, uint32(36+dataLen))
	buf.WriteString("WAVEfmt ")
	_ = binaryWriteU32(buf, 16)
	_ = binaryWriteU16(buf, 1)
	_ = binaryWriteU16(buf, 1)
	_ = binaryWriteU32(buf, 8000)
	_ = binaryWriteU32(buf, 16000)
	_ = binaryWriteU16(buf, 2)
	_ = binaryWriteU16(buf, 16)
	buf.WriteString("data")
	_ = binaryWriteU32(buf, uint32(dataLen))
	buf.Write(make([]byte, dataLen))
	return buf.Bytes()
}

func binaryWriteU32(w io.Writer, v uint32) error {
	_, err := w.Write([]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)})
	return err
}

func binaryWriteU16(w io.Writer, v uint16) error {
	_, err := w.Write([]byte{byte(v), byte(v >> 8)})
	return err
}

func TestQwenAudioSupportsEndpoints(t *testing.T) {
	q := QwenAudio{}
	if q.Name() != "qwen-audio" {
		t.Fatalf("name = %q", q.Name())
	}
	if !q.SupportsEndpoint(relay.KindAudioSpeech) || !q.SupportsEndpoint(relay.KindAudioTranscriptions) {
		t.Fatal("应支持 speech 与 transcriptions")
	}
	if q.SupportsEndpoint(relay.KindAudioTranslations) {
		t.Fatal("不应声明支持 translations")
	}
	if _, ok := relay.GetAdapter("qwen-audio"); !ok {
		t.Fatal("适配器应已注册")
	}
	if _, ok := relay.GetVoiceAdapter("qwen-audio"); !ok {
		t.Fatal("应实现 VoiceAdapter")
	}
}

func TestQwenAudioForwardTTS(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	audio := wavBytes(1)
	var gotInput map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case qwenAudioTTSPath:
			if got := r.Header.Get("Authorization"); got != "Bearer sk-test" {
				t.Errorf("Authorization = %q", got)
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotInput, _ = body["input"].(map[string]any)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id": "req-1",
				"output": map[string]any{
					"audio": map[string]any{"url": "http://" + r.Host + "/audio.wav"},
				},
			})
		case "/audio.wav":
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(audio)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	body, _ := json.Marshal(map[string]any{
		"model":           "qwen-audio-3.1-tts-flash",
		"input":           "你好世界",
		"voice":           "longanhuan_v3.1",
		"response_format": "wav",
		"speed":           1.2,
		"pitch":           0.9,
		"volume":          80,
		"sample_rate":     24000,
		"instruction":     "温柔",
		"language":        "zh",
		"ssml":            true,
	})
	req := &relay.RelayRequest{Model: "qwen-audio-3.1-tts-flash", ModelID: "qwen-audio-3.1-tts-flash", Body: body, ContentType: "application/json"}
	resp, err := (QwenAudio{}).Forward(context.Background(), qwenTestConfig(srv.URL), req, relay.PathAudioSpeech)
	if err != nil {
		t.Fatalf("Forward error: %v", err)
	}
	// Content-Length 缺失（chunked）时适配器整段读取并放入 Body；有长度时走 Stream。
	var got []byte
	if resp.Stream != nil {
		got, _ = io.ReadAll(resp.Stream)
		_ = resp.Stream.Close()
	} else {
		got = resp.Body
	}
	if !bytes.Equal(got, audio) {
		t.Fatalf("音频内容不一致：%d vs %d", len(got), len(audio))
	}
	if resp.DurationSecs != 1 {
		t.Fatalf("DurationSecs = %d, want 1", resp.DurationSecs)
	}
	if gotInput["text"] != "你好世界" || gotInput["voice"] != "longanhuan_v3.1" || gotInput["format"] != "wav" {
		t.Fatalf("input 映射错误：%+v", gotInput)
	}
	if gotInput["rate"] != 1.2 || gotInput["pitch"] != 0.9 || gotInput["volume"] != float64(80) {
		t.Fatalf("参数映射错误：%+v", gotInput)
	}
	if hints, _ := gotInput["language_hints"].([]any); len(hints) != 1 || hints[0] != "zh" {
		t.Fatalf("language_hints = %+v", gotInput["language_hints"])
	}
	if gotInput["enable_ssml"] != true {
		t.Fatalf("enable_ssml = %+v", gotInput["enable_ssml"])
	}
}

func TestQwenAudioForwardTTSErrorStatus(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"InvalidParameter","message":"bad voice"}`))
	}))
	defer srv.Close()
	body, _ := json.Marshal(map[string]any{"model": "m", "input": "hi", "voice": "bad"})
	_, err := (QwenAudio{}).Forward(context.Background(), qwenTestConfig(srv.URL),
		&relay.RelayRequest{Model: "m", Body: body, ContentType: "application/json"}, relay.PathAudioSpeech)
	if err == nil {
		t.Fatal("上游 400 应返回错误")
	}
	if got := relay.StatusOf(err); got != http.StatusBadRequest {
		t.Fatalf("StatusOf = %d, want 400", got)
	}
}

func buildASRMultipart(t *testing.T, fields map[string]string, fileBytes []byte, filename string) ([]byte, string) {
	t.Helper()
	buf := bytes.NewBuffer(nil)
	w := multipart.NewWriter(buf)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	if fileBytes != nil {
		fw, err := w.CreateFormFile("file", filename)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		_, _ = fw.Write(fileBytes)
	}
	_ = w.Close()
	return buf.Bytes(), w.FormDataContentType()
}

func TestQwenAudioForwardASRFileAndFormats(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != qwenAudioASRPath {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{
			"request_id":"req-asr",
			"output":{
				"text":"你好世界",
				"language":"zh",
				"sentences":[
					{"begin_time":0,"end_time":1500,"text":"你好","speaker_id":0},
					{"begin_time":1500,"end_time":3000,"text":"世界","speaker_id":1}
				]
			},
			"usage":{"duration":3.0,"input_tokens":10,"output_tokens":5}
		}`))
	}))
	defer srv.Close()
	body, ct := buildASRMultipart(t, map[string]string{
		"model":                     "qwen-audio-3.1-asr-flash",
		"language":                  "zh",
		"prompt":                    "上下文",
		"response_format":           "verbose_json",
		"keep_dialect":              "true",
		"speaker_diarization":       "true",
		"hotwords":                  `{"启源":5}`,
		"sample_rate":               "16000",
		"timestamp_granularities[]": "segment",
	}, []byte("fake-wav-bytes"), "sample.wav")
	req := &relay.RelayRequest{Model: "qwen-audio-3.1-asr-flash", Body: body, ContentType: ct}
	resp, err := (QwenAudio{}).Forward(context.Background(), qwenTestConfig(srv.URL), req, relay.PathAudioTranscriptions)
	if err != nil {
		t.Fatalf("Forward ASR error: %v", err)
	}
	if resp.DurationSecs != 3 {
		t.Fatalf("DurationSecs = %d, want 3", resp.DurationSecs)
	}
	var out struct {
		Task     string  `json:"task"`
		Text     string  `json:"text"`
		Language string  `json:"language"`
		Duration float64 `json:"duration"`
		Segments []struct {
			Start   float64 `json:"start"`
			End     float64 `json:"end"`
			Text    string  `json:"text"`
			Speaker int     `json:"speaker"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("解析响应失败: %v body=%s", err, string(resp.Body))
	}
	if out.Text != "你好世界" || out.Task != "transcribe" || out.Language != "zh" || len(out.Segments) != 2 {
		t.Fatalf("归一响应错误: %+v", out)
	}
	if out.Segments[1].Start != 1.5 || out.Segments[1].Speaker != 1 {
		t.Fatalf("分句时间/说话人错误: %+v", out.Segments[1])
	}
	// 校验上游请求体：官方协议要求上下文用 input_text，音频用 input_audio 且必须最后。
	input, _ := gotBody["input"].(map[string]any)
	msgs, _ := input["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages 应有上下文 + 音频两条，实际 %+v", msgs)
	}
	ctxMsg, _ := msgs[0].(map[string]any)
	ctxContent, _ := ctxMsg["content"].([]any)
	ctxPart, _ := ctxContent[0].(map[string]any)
	if ctxPart["type"] != "input_text" || ctxPart["text"] != "上下文" {
		t.Fatalf("上下文消息错误: %+v", ctxPart)
	}
	user, _ := msgs[1].(map[string]any)
	content, _ := user["content"].([]any)
	part, _ := content[0].(map[string]any)
	if part["type"] != "input_audio" {
		t.Fatalf("音频消息类型应为 input_audio，实际 %+v", part)
	}
	audioObj, _ := part["input_audio"].(map[string]any)
	audioRef, _ := audioObj["data"].(string)
	if !strings.HasPrefix(audioRef, "data:audio/wav;base64,") {
		t.Fatalf("文件应编码为 Data URI，实际 %q", audioRef)
	}
	params, _ := gotBody["parameters"].(map[string]any)
	if params["keep_dialect"] != true || params["sample_rate"] != "16000" || params["format"] != "wav" {
		t.Fatalf("parameters 错误: %+v", params)
	}
	if params["speaker_diarization_enabled"] != true {
		t.Fatalf("speaker_diarization_enabled 错误: %+v", params["speaker_diarization_enabled"])
	}
	if vocab, _ := params["vocabulary"].(map[string]any); vocab["启源"] != float64(5) {
		t.Fatalf("vocabulary 错误: %+v", params["vocabulary"])
	}
	if hints, _ := params["language_hints"].([]any); len(hints) != 1 || hints[0] != "zh" {
		t.Fatalf("language_hints 错误: %+v", params["language_hints"])
	}
}

func TestQwenAudioForwardASRAudioURLText(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"output":{"text":"hello world"},"usage":{"duration":1.2}}`))
	}))
	defer srv.Close()
	body, ct := buildASRMultipart(t, map[string]string{
		"model":           "qwen-audio-3.1-asr-flash",
		"audio":           "https://example.com/a.mp3",
		"response_format": "text",
	}, nil, "")
	req := &relay.RelayRequest{Model: "qwen-audio-3.1-asr-flash", Body: body, ContentType: ct}
	resp, err := (QwenAudio{}).Forward(context.Background(), qwenTestConfig(srv.URL), req, relay.PathAudioTranscriptions)
	if err != nil {
		t.Fatalf("Forward ASR error: %v", err)
	}
	if string(resp.Body) != "hello world" {
		t.Fatalf("text 响应 = %q", string(resp.Body))
	}
	if resp.DurationSecs != 1 {
		t.Fatalf("DurationSecs = %d, want 1", resp.DurationSecs)
	}
	if !strings.HasPrefix(resp.ContentType, "text/plain") {
		t.Fatalf("ContentType = %q", resp.ContentType)
	}
}

func TestQwenAudioVoiceLifecycle(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	var actions []string
	var lastInput map[string]any
	var lastParams map[string]any
	var cloneInput map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != qwenAudioCustomPath {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Model      string         `json:"model"`
			Input      map[string]any `json:"input"`
			Parameters map[string]any `json:"parameters"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Model != "voice-enrollment" {
			t.Errorf("model = %q", body.Model)
		}
		action, _ := body.Input["action"].(string)
		actions = append(actions, action)
		lastInput = body.Input
		lastParams = body.Parameters
		switch action {
		case "create_voice":
			if body.Input["voice_prompt"] != nil {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"output": map[string]any{
						"voice_id": "qwen-audio-3.1-tts-flash-vd-vabc-1",
						"preview_audio": map[string]any{
							"data":            base64.StdEncoding.EncodeToString([]byte("wav-data")),
							"response_format": "wav",
						},
					},
				})
				return
			}
			cloneInput = body.Input
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{"voice_id": "qwen-audio-3.1-tts-flash-vabc-2", "status": "DEPLOYING"},
			})
		case "query_voice":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{"voice_id": body.Input["voice_id"], "status": "OK"},
			})
		case "update_voice":
			_ = json.NewEncoder(w).Encode(map[string]any{"request_id": "upd"})
		case "delete_voice":
			_ = json.NewEncoder(w).Encode(map[string]any{"request_id": "del"})
		default:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message":"unknown action"}`))
		}
	}))
	defer srv.Close()
	q := QwenAudio{}
	cfg := qwenTestConfig(srv.URL)

	design, err := q.CreateVoice(context.Background(), cfg, &relay.VoiceCreateRequest{
		Kind: "design", UpstreamModel: "qwen-audio-3.1-tts-flash", Prefix: "vabc", Prompt: "沉稳男声",
		PreviewFormat: "mp3", SampleRate: 24000,
	})
	if err != nil {
		t.Fatalf("CreateVoice design error: %v", err)
	}
	if design.VoiceID == "" || design.Status != "OK" || len(design.PreviewAudio) == 0 {
		t.Fatalf("design 结果错误: %+v", design)
	}
	if design.PreviewContentType != "audio/wav" {
		t.Fatalf("preview content type = %q", design.PreviewContentType)
	}
	if lastInput["preview_text"] == "" || lastParams["response_format"] != "mp3" || lastParams["sample_rate"] != float64(24000) {
		t.Fatalf("design 参数错误: input=%+v params=%+v", lastInput, lastParams)
	}

	enableNorm := true
	clone, err := q.CreateVoice(context.Background(), cfg, &relay.VoiceCreateRequest{
		Kind: "clone", UpstreamModel: "qwen-audio-3.1-tts-flash", Prefix: "vabc",
		AudioURL: "https://example.com/a.wav", EnableVolumeNormalization: &enableNorm,
	})
	if err != nil {
		t.Fatalf("CreateVoice clone error: %v", err)
	}
	if clone.Status != "DEPLOYING" {
		t.Fatalf("clone status = %q", clone.Status)
	}
	// 官方 enable_volume_normalization 类型是字符串 "true"/"false"。
	if cloneInput["enable_volume_normalization"] != "true" {
		t.Fatalf("enable_volume_normalization = %#v", cloneInput["enable_volume_normalization"])
	}

	query, err := q.QueryVoice(context.Background(), cfg, "vid", "qwen-audio-3.1-tts-flash")
	if err != nil || query.Status != "OK" {
		t.Fatalf("QueryVoice = %+v, err=%v", query, err)
	}
	if _, has := lastInput["target_model"]; has {
		t.Fatalf("query_voice 不应带 target_model: %+v", lastInput)
	}
	if _, err := q.UpdateVoice(context.Background(), cfg, "vid", "m", &relay.VoiceCreateRequest{AudioURL: "https://example.com/b.wav"}); err != nil {
		t.Fatalf("UpdateVoice error: %v", err)
	}
	if _, has := lastInput["target_model"]; has {
		t.Fatalf("update_voice 不应带 target_model: %+v", lastInput)
	}
	if err := q.DeleteVoice(context.Background(), cfg, "vid", "m"); err != nil {
		t.Fatalf("DeleteVoice error: %v", err)
	}
	if _, has := lastInput["target_model"]; has {
		t.Fatalf("delete_voice 不应带 target_model: %+v", lastInput)
	}
	want := []string{"create_voice", "create_voice", "query_voice", "update_voice", "delete_voice"}
	if fmt.Sprint(actions) != fmt.Sprint(want) {
		t.Fatalf("actions = %v, want %v", actions, want)
	}
}

func TestQwenAudioTestProbe(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"output":{"voices":[]}}`))
	}))
	defer srv.Close()
	if err := (QwenAudio{}).Test(context.Background(), qwenTestConfig(srv.URL)); err != nil {
		t.Fatalf("Test probe error: %v", err)
	}
	unsupported := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer unsupported.Close()
	err := (QwenAudio{}).Test(context.Background(), qwenTestConfig(unsupported.URL))
	if _, ok := err.(*relay.ProbeUnsupportedError); !ok {
		t.Fatalf("400 应返回 ProbeUnsupportedError，实际 %T %v", err, err)
	}
}
