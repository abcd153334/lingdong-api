package adapters

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"lingdong-api/internal/relay"
)

// qwenTTSDefaultSampleRate 是千问 TTS 不传 sample_rate 时的实测输出采样率（24kHz）。
// 仅用于 PCM 时长估算；WAV/FLAC/MP3 从音频头读取。
const qwenTTSDefaultSampleRate = 24000

// qwenTTSInputExtraKeys 是千问 TTS 官方支持、但平台没有具名映射的 input 扩展字段。
// 只透传白名单，避免 stream 等平台控制字段或未知键被塞进上游 input。
var qwenTTSInputExtraKeys = map[string]bool{
	"bit_rate":               true,
	"word_timestamp_enabled": true,
	"enable_markdown_filter": true,
	"seed":                   true,
	"hot_fix":                true,
	"language_hints":         true,
	"enable_llm_tn":          true,
	"enable_aigc_tag":        true,
	"aigc_propagator":        true,
	"aigc_propagate_id":      true,
}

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
		format = strings.ToLower(strings.TrimSpace(strOf(body, "format")))
	}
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
	// 只透传千问官方 input 扩展字段，避免 stream 等平台控制字段或未知键污染上游 input。
	for k, v := range body {
		if v == nil {
			continue
		}
		if _, exists := input[k]; exists {
			continue
		}
		if qwenTTSInputExtraKeys[k] {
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
	sampleRate := qwenTTSDefaultSampleRate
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
		if format == "wav" {
			normalizeWavHeaderSizes(body, int64(len(body)))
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
	if format == "wav" {
		normalizeWavHeaderSizes(head, resp.ContentLength)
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

// normalizeWavHeaderSizes 修正上游流式写出的 WAV 占位长度（实测 0x7FFFFFxx）：
// data 块声明长度超过实际可用字节时按实际长度改写，并同步 RIFF 总长度。
// 仅改写头部切片，不触碰音频数据。
func normalizeWavHeaderSizes(head []byte, total int64) {
	if len(head) < 44 || total < 44 || total > int64(^uint32(0)) {
		return
	}
	if string(head[0:4]) != "RIFF" || string(head[8:12]) != "WAVE" {
		return
	}
	binary.LittleEndian.PutUint32(head[4:8], uint32(total-8))
	for off := 12; off+8 <= len(head); {
		id := string(head[off : off+4])
		size := binary.LittleEndian.Uint32(head[off+4 : off+8])
		bodyOff := off + 8
		if id == "data" {
			avail := total - int64(bodyOff)
			if avail <= 0 {
				return
			}
			if size == 0 || size == 0xFFFFFFFF || int64(size) > avail || size > 0x7F000000 {
				binary.LittleEndian.PutUint32(head[off+4:off+8], uint32(avail))
			}
			return
		}
		if size == 0 || size == 0xFFFFFFFF {
			return
		}
		next := int64(bodyOff) + int64(size) + int64(size&1)
		if next <= int64(off) || next >= int64(len(head)) {
			return
		}
		off = int(next)
	}
}

// pcmDurationSecs 按「16-bit 单声道 PCM 字节数 / (采样率×2)」估算秒数，四舍五入且至少 1 秒。
func pcmDurationSecs(n int64, sampleRate int) int64 {
	if n <= 0 {
		return 0
	}
	if sampleRate <= 0 {
		sampleRate = qwenTTSDefaultSampleRate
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
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case float32:
		f := float64(n)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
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
