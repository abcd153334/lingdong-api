package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"lingdong-api/internal/pkg/taskstate"
	"lingdong-api/internal/relay"
)

// 阿里千问音频句级对齐（Qwen-Audio-ASR-Filetrans）异步任务适配器。
//
// 与 Qwen-Audio-3.1-Captioner 共用同一渠道/密钥/BaseURL：
//   - 提交 POST /api/v1/services/audio/asr/transcription，Header X-DashScope-Async: enable；
//   - 请求体 input.file_urls:[url]，不启用 speaker_diarization（立体声兼容）；
//   - 查询 GET /api/v1/tasks/{task_id}，结果为 output.results[].subtask_status/transcription_url。
const qwenAudioFiletransModel = "qwen-audio-3.1-asr-flash-filetrans"

var _ relay.SentenceAlignmentTaskAdapter = QwenAudio{}

// SubmitAlignmentTask 提交句级对齐任务，返回上游 task_id。
func (q QwenAudio) SubmitAlignmentTask(ctx context.Context, cfg *relay.ChannelConfig, req *relay.TaskSubmitRequest) (string, error) {
	if req == nil {
		return "", &relay.CallerParamError{Msg: "音频对齐请求为空"}
	}
	payload, err := buildQwenFiletransPayload(req)
	if err != nil {
		return "", err
	}
	raw, err := qwenCaptionDo(ctx, cfg, http.MethodPost, qwenAudioCaptionPath, payload, true)
	if err != nil {
		return "", err
	}
	return parseQwenSubmittedTaskID(raw, "音频对齐")
}

func buildQwenFiletransPayload(req *relay.TaskSubmitRequest) (map[string]any, error) {
	var root map[string]any
	if len(bytes.TrimSpace(req.Body)) > 0 {
		if err := json.Unmarshal(req.Body, &root); err != nil {
			return nil, &relay.CallerParamError{Msg: "音频对齐请求体不是合法 JSON"}
		}
	}
	if root == nil {
		root = map[string]any{}
	}
	input, _ := root["input"].(map[string]any)
	fileURL := ""
	if s, ok := root["file_url"].(string); ok {
		fileURL = strings.TrimSpace(s)
	}
	if fileURL == "" && input != nil {
		if s, ok := input["file_url"].(string); ok {
			fileURL = strings.TrimSpace(s)
		}
		if fileURL == "" {
			if list, ok := input["file_urls"].([]any); ok && len(list) > 0 {
				if s, ok := list[0].(string); ok {
					fileURL = strings.TrimSpace(s)
				}
			}
		}
	}
	if fileURL == "" {
		return nil, &relay.CallerParamError{Msg: "缺少音频地址 file_url"}
	}
	model := strings.TrimSpace(req.UpstreamModel)
	if model == "" {
		if s, ok := root["model"].(string); ok {
			model = strings.TrimSpace(s)
		}
	}
	if model == "" {
		model = qwenAudioFiletransModel
	}
	return map[string]any{
		"model":      model,
		"input":      map[string]any{"file_urls": []string{fileURL}},
		"parameters": map[string]any{},
	}, nil
}

func parseQwenSubmittedTaskID(raw []byte, label string) (string, error) {
	var resp struct {
		Output struct {
			TaskID  string `json:"task_id"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"output"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("qwen-audio：%s提交响应不是合法 JSON", label)
	}
	taskID := strings.TrimSpace(resp.Output.TaskID)
	if taskID == "" {
		msg := strings.TrimSpace(resp.Output.Message)
		if msg == "" {
			msg = strings.TrimSpace(resp.Message)
		}
		if msg == "" {
			msg = strings.TrimSpace(resp.Output.Code)
			if msg == "" {
				msg = strings.TrimSpace(resp.Code)
			}
		}
		if msg == "" {
			msg = "上游未返回任务号"
		}
		return "", fmt.Errorf("%s提交失败：%s", label, msg)
	}
	return taskID, nil
}

// PollAlignmentTask 查询句级对齐任务状态。
//
// Filetrans 成功时结果地址在 output.results[].transcription_url（不是 captioner 的
// output.transcription_url）；子任务失败/整体失败统一映射失败。
func (QwenAudio) PollAlignmentTask(ctx context.Context, cfg *relay.ChannelConfig, upstreamTaskID string) (*relay.TaskStatus, error) {
	id := strings.TrimSpace(upstreamTaskID)
	if id == "" {
		return nil, &relay.CallerParamError{Msg: "任务号不能为空"}
	}
	raw, err := qwenCaptionDo(ctx, cfg, http.MethodGet, qwenAudioTaskPathPrefix+url.PathEscape(id), nil, false)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Output struct {
			TaskStatus string `json:"task_status"`
			Code       string `json:"code"`
			Message    string `json:"message"`
			Results    []struct {
				SubtaskStatus    string `json:"subtask_status"`
				TranscriptionURL string `json:"transcription_url"`
				Code             string `json:"code"`
				Message          string `json:"message"`
			} `json:"results"`
		} `json:"output"`
		Usage   json.RawMessage `json:"usage"`
		Code    string          `json:"code"`
		Message string          `json:"message"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("qwen-audio：音频对齐查询响应不是合法 JSON")
	}
	st := &relay.TaskStatus{StatusMatched: true, RawStatus: strings.TrimSpace(resp.Output.TaskStatus)}
	if len(resp.Usage) > 0 {
		st.Usage.SetRaw(resp.Usage)
	}
	failMsg := func() string {
		msg := strings.TrimSpace(resp.Output.Message)
		if msg == "" {
			msg = strings.TrimSpace(resp.Output.Code)
		}
		if msg == "" {
			msg = strings.TrimSpace(resp.Message)
		}
		if msg == "" {
			msg = strings.TrimSpace(resp.Code)
		}
		if msg == "" {
			msg = "音频对齐任务失败"
		}
		return msg
	}
	switch strings.ToUpper(strings.TrimSpace(resp.Output.TaskStatus)) {
	case "PENDING":
		st.Status = taskstate.Queued
	case "RUNNING":
		st.Status = taskstate.Running
	case "SUCCEEDED":
		link := ""
		for _, item := range resp.Output.Results {
			sub := strings.ToUpper(strings.TrimSpace(item.SubtaskStatus))
			switch sub {
			case "FAILED", "CANCELED", "UNKNOWN":
				st.Status = taskstate.Failed
				msg := strings.TrimSpace(item.Message)
				if msg == "" {
					msg = strings.TrimSpace(item.Code)
				}
				if msg == "" {
					msg = "音频对齐子任务失败"
				}
				st.Error = msg
				return st, nil
			}
		}
		for _, item := range resp.Output.Results {
			sub := strings.ToUpper(strings.TrimSpace(item.SubtaskStatus))
			u := strings.TrimSpace(item.TranscriptionURL)
			if u == "" {
				continue
			}
			if sub == "" || sub == "SUCCEEDED" {
				link = u
				break
			}
		}
		if link == "" {
			st.Status = taskstate.Failed
			st.Error = "音频对齐任务成功但缺少结果地址"
			return st, nil
		}
		if !strings.HasPrefix(link, "http://") && !strings.HasPrefix(link, "https://") {
			st.Status = taskstate.Failed
			st.Error = "音频对齐结果地址不合法"
			return st, nil
		}
		st.Status = taskstate.Succeeded
		st.ResultURL = link
	case "FAILED", "CANCELED", "UNKNOWN":
		st.Status = taskstate.Failed
		st.Error = failMsg()
	default:
		st.Status = taskstate.Running
		st.StatusMatched = false
	}
	return st, nil
}
