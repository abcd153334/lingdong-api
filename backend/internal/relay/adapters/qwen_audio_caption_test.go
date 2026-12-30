package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"lingdong-api/internal/relay"
)

func TestQwenAudioCaptionSubmitAndPoll(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	var gotPath, gotAsync, gotModel, gotFileURL string
	var gotParams map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == qwenAudioCaptionPath:
			gotPath = r.URL.Path
			gotAsync = r.Header.Get("X-DashScope-Async")
			if got := r.Header.Get("Authorization"); got != "Bearer sk-test" {
				t.Errorf("Authorization = %q", got)
			}
			var body struct {
				Model      string         `json:"model"`
				Input      map[string]any `json:"input"`
				Parameters map[string]any `json:"parameters"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotModel = body.Model
			gotFileURL, _ = body.Input["file_url"].(string)
			gotParams = body.Parameters
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id": "req-caption",
				"output":     map[string]any{"task_id": "task-123", "task_status": "PENDING"},
			})
		case r.Method == http.MethodGet && r.URL.Path == qwenAudioTaskPathPrefix+"task-123":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id": "req-caption",
				"output": map[string]any{
					"task_status":       "SUCCEEDED",
					"transcription_url": "https://example.com/result.json",
				},
				"usage": map[string]any{"total_tokens": 42},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := qwenTestConfig(srv.URL)
	body, _ := json.Marshal(map[string]any{
		"file_url": "https://example.com/a.wav",
		"parameters": map[string]any{
			"channel_id":               []any{0},
			"captioner_enabled":        true,
			"audio_separation_enabled": true,
			"audio_separation_max_spk": 4,
		},
	})
	id, err := (QwenAudio{}).SubmitTask(context.Background(), cfg, &relay.TaskSubmitRequest{
		UpstreamModel: "qwen-audio-3.1-captioner",
		Body:          body,
		EndpointKey:   "audio/captions",
	})
	if err != nil {
		t.Fatalf("SubmitTask error: %v", err)
	}
	if id != "task-123" {
		t.Fatalf("task id = %q", id)
	}
	if gotPath != qwenAudioCaptionPath || gotAsync != "enable" {
		t.Fatalf("路径/异步头错误：path=%q async=%q", gotPath, gotAsync)
	}
	if gotModel != "qwen-audio-3.1-captioner" || gotFileURL != "https://example.com/a.wav" {
		t.Fatalf("model/file_url 错误：%q %q", gotModel, gotFileURL)
	}
	if gotParams["captioner_enabled"] != true || gotParams["audio_separation_enabled"] != true {
		t.Fatalf("parameters 错误：%+v", gotParams)
	}
	if int64(looseInt(gotParams["audio_separation_max_spk"])) != 4 {
		t.Fatalf("audio_separation_max_spk = %+v", gotParams["audio_separation_max_spk"])
	}
	if list, _ := gotParams["channel_id"].([]any); len(list) != 1 || int64(looseInt(list[0])) != 0 {
		t.Fatalf("channel_id = %+v", gotParams["channel_id"])
	}

	st, err := (QwenAudio{}).PollTask(context.Background(), cfg, "task-123")
	if err != nil {
		t.Fatalf("PollTask error: %v", err)
	}
	if st.Status != "succeeded" || st.ResultURL != "https://example.com/result.json" || !st.StatusMatched {
		t.Fatalf("PollTask 状态错误：%+v", st)
	}
	if st.ResultText != "" {
		t.Fatalf("音频标注不得写 ResultText：%+v", st)
	}
}

func TestQwenAudioCaptionPollFailureAndInvalid(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	cases := []struct {
		name       string
		status     int
		resp       string
		wantStatus string
		wantErr    bool
	}{
		{name: "pending", status: 200, resp: `{"output":{"task_id":"t","task_status":"PENDING"}}`, wantStatus: "queued"},
		{name: "running", status: 200, resp: `{"output":{"task_id":"t","task_status":"RUNNING"}}`, wantStatus: "running"},
		{name: "failed", status: 200, resp: `{"output":{"task_id":"t","task_status":"FAILED","code":"InvalidParameter","message":"bad audio"}}`, wantStatus: "failed"},
		{name: "canceled", status: 200, resp: `{"output":{"task_id":"t","task_status":"CANCELED"}}`, wantStatus: "failed"},
		{name: "success without url", status: 200, resp: `{"output":{"task_status":"SUCCEEDED"}}`, wantStatus: "failed"},
		{name: "upstream error", status: 400, resp: `{"code":"InvalidParameter","message":"bad file_url"}`, wantErr: true},
		{name: "bad json", status: 200, resp: `not-json`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.resp))
			}))
			defer srv.Close()
			st, err := (QwenAudio{}).PollTask(context.Background(), qwenTestConfig(srv.URL), "t")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("应返回错误，实际 %+v", st)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if st.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q", st.Status, tc.wantStatus)
			}
		})
	}
}

func TestQwenAudioCaptionSubmitMissingTaskID(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"output":{"task_status":"PENDING"}}`))
	}))
	defer srv.Close()
	body, _ := json.Marshal(map[string]any{"input": map[string]any{"file_url": "https://example.com/a.wav"}})
	_, err := (QwenAudio{}).SubmitTask(context.Background(), qwenTestConfig(srv.URL), &relay.TaskSubmitRequest{
		ModelID: "qwen-audio-3.1-captioner", Body: body,
	})
	if err == nil || !strings.Contains(err.Error(), "任务号") {
		t.Fatalf("缺少 task_id 应报错，实际 %v", err)
	}
	// 缺少 file_url 是调用方参数错误，且零出站。
	if _, err := (QwenAudio{}).SubmitTask(context.Background(), qwenTestConfig(srv.URL), &relay.TaskSubmitRequest{}); err == nil {
		t.Fatal("缺少 file_url 应报错")
	}
}
