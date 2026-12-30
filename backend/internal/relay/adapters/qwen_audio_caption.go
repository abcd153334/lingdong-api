package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"lingdong-api/internal/pkg/taskstate"
	"lingdong-api/internal/relay"
)

// 阿里千问音频标注（Qwen-Audio-3.1-Captioner）异步任务适配器。
//
// 官方协议：
//   - 提交 POST /api/v1/services/audio/asr/transcription，Header X-DashScope-Async: enable；
//   - 查询 GET /api/v1/tasks/{task_id}；
//   - 成功后 output.transcription_url 为结果 JSON 下载地址（有效期 24 小时）。
const (
	qwenAudioCaptionPath       = "/api/v1/services/audio/asr/transcription"
	qwenAudioTaskPathPrefix    = "/api/v1/tasks/"
	qwenAudioCaptionModel      = "qwen-audio-3.1-captioner"
	qwenAudioCaptionMinTimeout = 60 * time.Second
)

// SubmitTask 提交音频标注任务，返回上游 task_id。
func (q QwenAudio) SubmitTask(ctx context.Context, cfg *relay.ChannelConfig, req *relay.TaskSubmitRequest) (string, error) {
	if req == nil {
		return "", &relay.CallerParamError{Msg: "音频标注请求为空"}
	}
	payload, err := buildQwenCaptionPayload(req)
	if err != nil {
		return "", err
	}
	raw, err := qwenCaptionDo(ctx, cfg, http.MethodPost, qwenAudioCaptionPath, payload, true)
	if err != nil {
		return "", err
	}
	var resp struct {
		Output struct {
			TaskID     string `json:"task_id"`
			TaskStatus string `json:"task_status"`
			Code       string `json:"code"`
			Message    string `json:"message"`
		} `json:"output"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("qwen-audio：音频标注提交响应不是合法 JSON")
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
		return "", fmt.Errorf("音频标注提交失败：%s", msg)
	}
	return taskID, nil
}

func buildQwenCaptionPayload(req *relay.TaskSubmitRequest) (map[string]any, error) {
	var root map[string]any
	if len(bytes.TrimSpace(req.Body)) > 0 {
		if err := json.Unmarshal(req.Body, &root); err != nil {
			return nil, &relay.CallerParamError{Msg: "音频标注请求体不是合法 JSON"}
		}
	}
	if root == nil {
		root = map[string]any{}
	}
	input, _ := root["input"].(map[string]any)
	params, _ := root["parameters"].(map[string]any)
	fileURL := ""
	if s, ok := root["file_url"].(string); ok {
		fileURL = strings.TrimSpace(s)
	}
	if fileURL == "" && input != nil {
		if s, ok := input["file_url"].(string); ok {
			fileURL = strings.TrimSpace(s)
		}
	}
	if fileURL == "" {
		return nil, &relay.CallerParamError{Msg: "缺少音频地址 file_url"}
	}
	model := strings.TrimSpace(req.UpstreamModel)
	if model == "" {
		model = strings.TrimSpace(req.ModelID)
	}
	if model == "" {
		if s, ok := root["model"].(string); ok {
			model = strings.TrimSpace(s)
		}
	}
	if model == "" {
		model = qwenAudioCaptionModel
	}
	outParams := map[string]any{
		"channel_id":        []any{0},
		"captioner_enabled": true,
	}
	// 参数既支持平台传入 parameters 对象，也兼容平铺字段。
	pick := func(key string) (any, bool) {
		if params != nil {
			if v, ok := params[key]; ok {
				return v, true
			}
		}
		if v, ok := root[key]; ok {
			return v, true
		}
		return nil, false
	}
	if v, ok := pick("channel_id"); ok {
		if list, ok := normalizeQwenChannelID(v); ok {
			outParams["channel_id"] = list
		}
	}
	if v, ok := pick("captioner_enabled"); ok {
		outParams["captioner_enabled"] = looseBool(v)
	}
	if v, ok := pick("audio_separation_enabled"); ok {
		outParams["audio_separation_enabled"] = looseBool(v)
	}
	if v, ok := pick("audio_separation_max_spk"); ok {
		if n := looseInt(v); n > 0 {
			outParams["audio_separation_max_spk"] = n
		}
	}
	return map[string]any{
		"model":      model,
		"input":      map[string]any{"file_url": fileURL},
		"parameters": outParams,
	}, nil
}

func normalizeQwenChannelID(v any) ([]any, bool) {
	switch t := v.(type) {
	case []any:
		out := make([]any, 0, len(t))
		for _, item := range t {
			n := looseInt(item)
			if n >= 0 {
				out = append(out, n)
			}
		}
		if len(out) == 0 {
			return nil, false
		}
		return out, true
	case float64, int, int64, string:
		n := looseInt(t)
		if n >= 0 {
			return []any{n}, true
		}
	}
	return nil, false
}

func looseBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(strings.TrimSpace(t), "true") || strings.TrimSpace(t) == "1"
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	}
	return false
}

func looseInt(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int:
		return int64(t)
	case int64:
		return t
	case json.Number:
		n, _ := t.Int64()
		return n
	case string:
		s := strings.TrimSpace(t)
		var n int64
		if _, err := fmt.Sscanf(s, "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

// PollTask 查询音频标注任务状态。
//
// 成功时把 output.transcription_url 放进 TaskStatus.ResultURL，由专用 caption worker
// 在后台下载、校验并归一化，不写 ResultText（避免 8192 字符截断）。
func (QwenAudio) PollTask(ctx context.Context, cfg *relay.ChannelConfig, upstreamTaskID string) (*relay.TaskStatus, error) {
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
			TaskStatus       string `json:"task_status"`
			TranscriptionURL string `json:"transcription_url"`
			Code             string `json:"code"`
			Message          string `json:"message"`
		} `json:"output"`
		Usage   json.RawMessage `json:"usage"`
		Code    string          `json:"code"`
		Message string          `json:"message"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("qwen-audio：音频标注查询响应不是合法 JSON")
	}
	st := &relay.TaskStatus{StatusMatched: true, RawStatus: strings.TrimSpace(resp.Output.TaskStatus)}
	if len(resp.Usage) > 0 {
		st.Usage.SetRaw(resp.Usage)
	}
	switch strings.ToUpper(strings.TrimSpace(resp.Output.TaskStatus)) {
	case "PENDING":
		st.Status = taskstate.Queued
	case "RUNNING":
		st.Status = taskstate.Running
	case "SUCCEEDED":
		link := strings.TrimSpace(resp.Output.TranscriptionURL)
		if link == "" {
			st.Status = taskstate.Failed
			st.Error = "音频标注任务成功但缺少结果地址"
			return st, nil
		}
		if !strings.HasPrefix(link, "http://") && !strings.HasPrefix(link, "https://") {
			st.Status = taskstate.Failed
			st.Error = "音频标注结果地址不合法"
			return st, nil
		}
		st.Status = taskstate.Succeeded
		st.ResultURL = link
	case "FAILED", "CANCELED":
		st.Status = taskstate.Failed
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
			msg = "音频标注任务失败"
		}
		st.Error = msg
	default:
		st.Status = taskstate.Running
		st.StatusMatched = false
	}
	return st, nil
}

// qwenCaptionDo 向千问标注端点发起请求；非 2xx 统一返回 relay.StatusError。
func qwenCaptionDo(ctx context.Context, cfg *relay.ChannelConfig, method, path string, payload any, async bool) ([]byte, error) {
	if cfg == nil {
		return nil, &relay.ConfigError{Field: "channel", Msg: "渠道配置为空"}
	}
	if cfg.OptionsErr != nil {
		return nil, cfg.OptionsErr
	}
	target, err := relay.BuildRawURL(cfg, path)
	if err != nil {
		return nil, err
	}
	var bodyReader io.Reader
	if payload != nil {
		raw, merr := json.Marshal(payload)
		if merr != nil {
			return nil, fmt.Errorf("qwen-audio：音频标注请求体序列化失败: %w", merr)
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("qwen-audio：构造音频标注请求失败: %w", err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if async {
		req.Header.Set("X-DashScope-Async", "enable")
	}
	applyQwenHeaders(req, cfg)
	resp, err := qwenClient(cfg, qwenAudioCaptionMinTimeout).Do(req)
	if err != nil {
		return nil, fmt.Errorf("上游请求失败：%w", err)
	}
	defer resp.Body.Close()
	buf, rerr := relay.ReadUpstreamBody(resp.Body, relay.MaxBinaryBodyBytes)
	if rerr != nil {
		return nil, fmt.Errorf("读取上游响应失败：%w", rerr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, relay.StatusError(resp.StatusCode, snippet(buf))
	}
	return buf, nil
}
