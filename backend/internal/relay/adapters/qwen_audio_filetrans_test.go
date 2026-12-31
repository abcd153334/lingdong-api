package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"lingdong-api/internal/relay"
)

func TestQwenAudioFiletransSubmitAndPoll(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	var gotPath, gotAsync, gotModel string
	var gotFiles []any
	var gotParams map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == qwenAudioCaptionPath:
			gotPath = r.URL.Path
			gotAsync = r.Header.Get("X-DashScope-Async")
			var body struct {
				Model      string         `json:"model"`
				Input      map[string]any `json:"input"`
				Parameters map[string]any `json:"parameters"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotModel = body.Model
			gotFiles, _ = body.Input["file_urls"].([]any)
			gotParams = body.Parameters
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{"task_id": "align-1", "task_status": "PENDING"},
			})
		case r.Method == http.MethodGet && r.URL.Path == qwenAudioTaskPathPrefix+"align-1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{
					"task_status": "SUCCEEDED",
					"results": []map[string]any{{
						"subtask_status":    "SUCCEEDED",
						"transcription_url": "https://example.com/align.json",
					}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := qwenTestConfig(srv.URL)
	body, _ := json.Marshal(map[string]any{"file_url": "https://example.com/a.wav"})
	// 不传 UpstreamModel：应使用默认常量 qwenAudioFiletransModel。
	id, err := (QwenAudio{}).SubmitAlignmentTask(context.Background(), cfg, &relay.TaskSubmitRequest{Body: body})
	if err != nil {
		t.Fatalf("SubmitAlignmentTask error: %v", err)
	}
	if id != "align-1" {
		t.Fatalf("task id = %q", id)
	}
	if gotPath != qwenAudioCaptionPath || gotAsync != "enable" {
		t.Fatalf("路径/异步头错误：path=%q async=%q", gotPath, gotAsync)
	}
	if gotModel != qwenAudioFiletransModel {
		t.Fatalf("model = %q, want %q", gotModel, qwenAudioFiletransModel)
	}
	if len(gotFiles) != 1 || gotFiles[0] != "https://example.com/a.wav" {
		t.Fatalf("input.file_urls = %+v", gotFiles)
	}
	if gotParams == nil {
		t.Fatal("parameters 应为空对象")
	}
	if _, ok := gotParams["speaker_diarization"]; ok {
		t.Fatalf("不应启用 speaker_diarization: %+v", gotParams)
	}

	st, err := (QwenAudio{}).PollAlignmentTask(context.Background(), cfg, "align-1")
	if err != nil {
		t.Fatalf("PollAlignmentTask error: %v", err)
	}
	if st.Status != "succeeded" || st.ResultURL != "https://example.com/align.json" || !st.StatusMatched {
		t.Fatalf("PollAlignmentTask 状态错误：%+v", st)
	}
}

func TestQwenAudioFiletransSubmitExplicitModel(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	var gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
			Input struct {
				FileURLs []string `json:"file_urls"`
			} `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModel = body.Model
		if len(body.Input.FileURLs) != 1 || body.Input.FileURLs[0] != "https://example.com/b.wav" {
			t.Errorf("file_urls = %+v", body.Input.FileURLs)
		}
		_, _ = w.Write([]byte(`{"output":{"task_id":"align-2"}}`))
	}))
	defer srv.Close()
	body, _ := json.Marshal(map[string]any{"input": map[string]any{"file_urls": []string{"https://example.com/b.wav"}}})
	id, err := (QwenAudio{}).SubmitAlignmentTask(context.Background(), qwenTestConfig(srv.URL), &relay.TaskSubmitRequest{
		UpstreamModel: "custom-align-model", Body: body,
	})
	if err != nil || id != "align-2" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if gotModel != "custom-align-model" {
		t.Fatalf("model = %q", gotModel)
	}
}

func TestQwenAudioFiletransSubmitInvalid(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	if _, err := (QwenAudio{}).SubmitAlignmentTask(context.Background(), qwenTestConfig(srv.URL), &relay.TaskSubmitRequest{}); err == nil {
		t.Fatal("缺少 file_url 应报错")
	}
	if calls.Load() != 0 {
		t.Fatalf("参数错误不应出站，实际请求 %d 次", calls.Load())
	}
	if _, err := (QwenAudio{}).SubmitAlignmentTask(context.Background(), qwenTestConfig(srv.URL), &relay.TaskSubmitRequest{Body: []byte("not-json")}); err == nil {
		t.Fatal("非法请求体应报错")
	}
	if calls.Load() != 0 {
		t.Fatalf("非法请求体不应出站，实际请求 %d 次", calls.Load())
	}
}

func TestQwenAudioFiletransPollStatuses(t *testing.T) {
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	cases := []struct {
		name       string
		status     int
		resp       string
		wantStatus string
		wantErr    string
		wantErrMsg string
	}{
		{name: "pending", status: 200, resp: `{"output":{"task_status":"PENDING"}}`, wantStatus: "queued"},
		{name: "running", status: 200, resp: `{"output":{"task_status":"RUNNING"}}`, wantStatus: "running"},
		{name: "task failed", status: 200, resp: `{"output":{"task_status":"FAILED","code":"InvalidParameter","message":"bad audio"}}`, wantStatus: "failed", wantErrMsg: "bad audio"},
		{name: "task unknown", status: 200, resp: `{"output":{"task_status":"UNKNOWN"}}`, wantStatus: "failed"},
		{name: "task canceled", status: 200, resp: `{"output":{"task_status":"CANCELED"}}`, wantStatus: "failed"},
		{name: "subtask failed", status: 200, resp: `{"output":{"task_status":"SUCCEEDED","results":[{"subtask_status":"FAILED","code":"SubErr","message":"decode error"}]}}`, wantStatus: "failed", wantErrMsg: "decode error"},
		{name: "subtask canceled", status: 200, resp: `{"output":{"task_status":"SUCCEEDED","results":[{"subtask_status":"CANCELED"}]}}`, wantStatus: "failed"},
		{name: "missing results", status: 200, resp: `{"output":{"task_status":"SUCCEEDED","transcription_url":"https://example.com/wrong.json"}}`, wantStatus: "failed"},
		{name: "subtask missing url", status: 200, resp: `{"output":{"task_status":"SUCCEEDED","results":[{"subtask_status":"SUCCEEDED"}]}}`, wantStatus: "failed"},
		{name: "invalid url", status: 200, resp: `{"output":{"task_status":"SUCCEEDED","results":[{"subtask_status":"SUCCEEDED","transcription_url":"ftp://x/y"}]}}`, wantStatus: "failed"},
		{name: "unknown status", status: 200, resp: `{"output":{"task_status":"SOMETHING"}}`, wantStatus: "running"},
		{name: "upstream error", status: 400, resp: `{"code":"InvalidParameter","message":"bad"}`, wantErr: "err"},
		{name: "bad json", status: 200, resp: `not-json`, wantErr: "err"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.resp))
			}))
			defer srv.Close()
			st, err := (QwenAudio{}).PollAlignmentTask(context.Background(), qwenTestConfig(srv.URL), "t")
			if tc.wantErr != "" {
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
			if tc.name == "unknown status" && st.StatusMatched {
				t.Fatal("未知状态 StatusMatched 应为 false")
			}
			if tc.wantErrMsg != "" && !strings.Contains(st.Error, tc.wantErrMsg) {
				t.Fatalf("error = %q, want contains %q", st.Error, tc.wantErrMsg)
			}
		})
	}
	if _, err := (QwenAudio{}).PollAlignmentTask(context.Background(), qwenTestConfig("http://127.0.0.1:1"), ""); err == nil {
		t.Fatal("空任务号应报错")
	}
}
