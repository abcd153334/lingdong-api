package adapters

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"lingdong-api/internal/relay"
)

type qwenTTSResult struct {
	AudioURL  string
	AudioData []byte
	Format    string
	RequestID string
}

func (q QwenAudio) forwardTTS(ctx context.Context, cfg *relay.ChannelConfig, r *relay.RelayRequest) (*relay.RawResponse, error) {
	if r == nil || len(r.Body) == 0 {
		return nil, fmt.Errorf("qwen-audio：请求体为空")
	}
	var body map[string]any
	if err := json.Unmarshal(r.Body, &body); err != nil || body == nil {
		return nil, &relay.CallerParamError{Msg: "语音合成请求体不是合法 JSON 对象"}
	}
	text, _ := body["input"].(string)
	if strings.TrimSpace(text) == "" {
		return nil, &relay.CallerParamError{Msg: "input 不能为空"}
	}
	format := strings.ToLower(strings.TrimSpace(strOf(body, "response_format")))
	if format == "" {
		format = "mp3"
	}
	input := map[string]any{
		"text":   text,
		"format": format,
	}
	if v := strings.TrimSpace(strOf(body, "voice")); v != "" {
		input["voice"] = v
	}
	if v, ok := numOf(body, "sample_rate"); ok && v > 0 {
		input["sample_rate"] = int(v)
	}
	if v, ok := numOf(body, "speed"); ok && v > 0 {
		input["rate"] = v
	}
	if v, ok := numOf(body, "pitch"); ok && v > 0 {
		input["pitch"] = v
	}
	if v, ok := numOf(body, "volume"); ok {
		input["volume"] = int(v)
	}
	if v := strings.TrimSpace(strOf(body, "instruction")); v != "" {
		input["instruction"] = v
	}
	if v := strings.TrimSpace(strOf(body, "language")); v != "" {
		input["language_hints"] = []string{v}
	}
	if v, ok := boolOf(body, "ssml"); ok && v {
		input["enable_ssml"] = true
	}
	// extra_params 声明的扩展字段原样放入 input（平台保留键除外）。
	for k, v := range body {
		switch k {
		case "model", "input", "voice", "response_format", "speed", "pitch", "volume",
			"sample_rate", "instruction", "language", "ssml", "emotion", "emo_control_method",
			"reference_audio", "extra_params":
			continue
		}
		if _, exists := input[k]; !exists {
			input[k] = v
		}
	}
	payload := map[string]any{"model": r.Model, "input": input}
	raw, err := qwenDoJSON(ctx, cfg, qwenAudioTTSPath, payload, relay.AudioEndpointTimeout)
	if err != nil {
		return nil, err
	}
	parsed, perr := parseQwenTTSResponse(raw)
	if perr != nil {
		return nil, perr
	}
	sampleRate := 22050
	if v, ok := numOf(body, "sample_rate"); ok && v > 0 {
		sampleRate = int(v)
	}
	if parsed.AudioURL != "" {
		return downloadQwenAudio(ctx, parsed.AudioURL, format, sampleRate)
	}
	if len(parsed.AudioData) > 0 {
		duration := relay.AudioDurationSecsSized(parsed.AudioData, int64(len(parsed.AudioData)))
		if format == "pcm" {
			duration = pcmDurationSecs(int64(len(parsed.AudioData)), sampleRate)
		}
		return &relay.RawResponse{
			StatusCode:   http.StatusOK,
			ContentType:  audioContentType(format),
			Body:         parsed.AudioData,
			DurationSecs: duration,
		}, nil
	}
	return nil, fmt.Errorf("qwen-audio：上游未返回音频地址或音频数据")
}

// parseQwenTTSResponse 是 TTS 响应的唯一解析入口（容错多套字段路径）。
func parseQwenTTSResponse(raw []byte) (*qwenTTSResult, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("qwen-audio：TTS 响应不是合法 JSON")
	}
	out := &qwenTTSResult{RequestID: qwenString(root, "request_id", "requestId")}
	output := qwenMap(root, "output")
	if output == nil {
		output = root
	}
	audioObj := qwenMap(output, "audio")
	if audioObj == nil {
		audioObj = qwenMap(qwenMap(root, "data"), "audio")
	}
	// 1) 音频 URL
	candidates := []string{
		qwenString(audioObj, "url", "audio_url"),
		qwenString(output, "audio_url", "url"),
		qwenString(root, "audio_url"),
	}
	if audioObj != nil {
		if s := qwenString(audioObj, "audio_url"); s != "" {
			candidates = append(candidates, s)
		}
	}
	for _, c := range candidates {
		if strings.HasPrefix(c, "http://") || strings.HasPrefix(c, "https://") {
			out.AudioURL = c
			break
		}
	}
	// 2) 内联 base64
	if out.AudioURL == "" {
		b64 := ""
		if audioObj != nil {
			b64 = qwenString(audioObj, "data", "base64")
		}
		if b64 == "" {
			b64 = qwenString(output, "audio_data", "audio_base64")
		}
		if b64 == "" {
			if s := qwenString(output, "audio"); strings.HasPrefix(s, "http") {
				out.AudioURL = s
			} else if s != "" {
				b64 = s
			}
		}
		if b64 != "" {
			if data, err := decodeBase64Loose(b64); err == nil {
				out.AudioData = data
			}
		}
	}
	if out.AudioURL == "" && len(out.AudioData) == 0 {
		// 3) output.audio 直接是 URL 字符串
		if s := qwenString(output, "audio"); strings.HasPrefix(s, "http") {
			out.AudioURL = s
		}
	}
	out.Format = qwenString(audioObj, "format", "audio_format")
	return out, nil
}

func downloadQwenAudio(ctx context.Context, audioURL, format string, sampleRate int) (*relay.RawResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, audioURL, nil)
	if err != nil {
		return nil, fmt.Errorf("qwen-audio：构造音频下载请求失败: %w", err)
	}
	resp, err := relay.UpstreamClient(relay.AudioEndpointTimeout).Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载上游音频失败：%w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		buf, _ := qwenReadAllLimit(resp.Body, 4096)
		_ = resp.Body.Close()
		return nil, fmt.Errorf("下载上游音频失败（HTTP %d）：%s", resp.StatusCode, snippet(buf))
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" || strings.HasPrefix(strings.ToLower(ct), "application/octet-stream") {
		ct = audioContentType(format)
	}
	// 时长探测需要完整字节：Content-Length 缺失（chunked）或 opus（需读尾页 granule）。
	if resp.ContentLength <= 0 || format == "opus" {
		body, rerr := relay.ReadUpstreamBody(resp.Body, maxTTSBodyBytes)
		_ = resp.Body.Close()
		if rerr != nil {
			return nil, fmt.Errorf("读取上游音频失败：%w", rerr)
		}
		duration := relay.AudioDurationSecsSized(body, int64(len(body)))
		if format == "pcm" {
			duration = pcmDurationSecs(int64(len(body)), sampleRate)
		}
		return &relay.RawResponse{
			StatusCode:   http.StatusOK,
			ContentType:  ct,
			Body:         body,
			DurationSecs: duration,
		}, nil
	}
	head, herr := readHead(resp.Body, ttsProbeBytes)
	if herr != nil {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("读取上游音频头失败：%w", herr)
	}
	duration := relay.AudioDurationSecsSized(head, resp.ContentLength)
	if format == "pcm" {
		duration = pcmDurationSecs(resp.ContentLength, sampleRate)
	}
	return &relay.RawResponse{
		StatusCode:   http.StatusOK,
		ContentType:  ct,
		DurationSecs: duration,
		Stream:       &cappedBody{rc: &peekedBody{head: head, rc: resp.Body}, limit: maxTTSBodyBytes},
	}, nil
}

// pcmDurationSecs 按「16-bit 单声道 PCM 字节数 / (采样率×2)」估算秒数，四舍五入且至少 1 秒。
func pcmDurationSecs(n int64, sampleRate int) int64 {
	if n <= 0 {
		return 0
	}
	if sampleRate <= 0 {
		sampleRate = 22050
	}
	secs := float64(n) / float64(sampleRate*2)
	d := int64(secs + 0.5)
	if d < 1 {
		d = 1
	}
	return d
}

func decodeBase64Loose(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "base64,"); idx >= 0 {
		s = s[idx+len("base64,"):]
	}
	return base64.StdEncoding.DecodeString(s)
}

func strOf(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return s
}

func numOf(m map[string]any, key string) (float64, bool) {
	v, ok := m[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func boolOf(m map[string]any, key string) (bool, bool) {
	v, ok := m[key]
	if !ok {
		return false, false
	}
	switch b := v.(type) {
	case bool:
		return b, true
	case string:
		return strings.EqualFold(strings.TrimSpace(b), "true") || b == "1", true
	}
	return false, false
}
