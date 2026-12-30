package adapters

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"lingdong-api/internal/relay"
)

const (
	// qwenASRDataURIMaxBytes 是平台适配器把上传文件转 Data URI 的上限（10MiB），
	// 与预设 qwenAsrRules.MaxFileBytes 对齐；官方 API 单文件上限为 2GB、单次时长 300s，
	// 更大文件需走公网 URL（画布上传不提供该入口）。
	qwenASRDataURIMaxBytes = 10 << 20
	qwenASRMaxUploadBytes  = 64 << 20
	qwenASRTextFieldLimit  = 1 << 20
)

type qwenASRInput struct {
	AudioRef               string
	AudioBytes             []byte
	AudioMIME              string
	Format                 string
	LanguageHints          []string
	Prompt                 string
	ResponseFormat         string
	SampleRate             int
	Vocabulary             map[string]int
	VocabularyID           string
	KeepDialect            bool
	SpeakerDiarization     bool
	TimestampGranularities []string
}

func (q QwenAudio) forwardASR(ctx context.Context, cfg *relay.ChannelConfig, r *relay.RelayRequest) (*relay.RawResponse, error) {
	if r == nil || len(r.Body) == 0 {
		return nil, &relay.CallerParamError{Msg: "请求体为空"}
	}
	in, err := parseQwenASRRequest(r.Body, r.ContentType)
	if err != nil {
		return nil, err
	}
	audioRef := in.AudioRef
	if len(in.AudioBytes) > 0 {
		if len(in.AudioBytes) > qwenASRDataURIMaxBytes {
			return nil, &relay.CallerParamError{Msg: "音频文件超过 10MB 上限，请压缩或分段后重试（或使用公网音频地址）"}
		}
		mimeType := in.AudioMIME
		if mimeType == "" {
			mimeType = audioContentType(in.Format)
		}
		audioRef = "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(in.AudioBytes)
	}
	if audioRef == "" {
		return nil, &relay.CallerParamError{Msg: "缺少音频：请上传 file 或提供 audio 公网地址"}
	}
	if in.Format == "" {
		return nil, &relay.CallerParamError{Msg: "无法判断音频格式：请使用带扩展名的文件名或音频地址（如 .wav/.mp3）"}
	}
	// 官方协议：上下文用 input_text 的 user 消息，待识别音频用 input_audio 的 user 消息且必须放在最后。
	messages := make([]any, 0, 2)
	if strings.TrimSpace(in.Prompt) != "" {
		messages = append(messages, map[string]any{
			"role": "user",
			"content": []any{map[string]any{
				"type": "input_text", "text": in.Prompt,
			}},
		})
	}
	messages = append(messages, map[string]any{
		"role": "user",
		"content": []any{map[string]any{
			"type": "input_audio",
			"input_audio": map[string]any{
				"data": audioRef,
			},
		}},
	})
	params := map[string]any{
		// format 是官方必填项，必须与音频实际格式一致。
		"format": in.Format,
	}
	if in.SampleRate > 0 {
		// 官方类型是 string（如 "16000"）。
		params["sample_rate"] = strconv.Itoa(in.SampleRate)
	}
	if len(in.LanguageHints) > 0 {
		params["language_hints"] = in.LanguageHints
	}
	if len(in.Vocabulary) > 0 {
		params["vocabulary"] = in.Vocabulary
	}
	if in.VocabularyID != "" {
		params["vocabulary_id"] = in.VocabularyID
	}
	if in.KeepDialect {
		params["keep_dialect"] = true
	}
	if in.SpeakerDiarization {
		params["speaker_diarization_enabled"] = true
	}
	payload := map[string]any{
		"model":      r.Model,
		"input":      map[string]any{"messages": messages},
		"parameters": params,
	}
	raw, err := qwenDoJSON(ctx, cfg, qwenAudioASRPath, payload, relay.AudioEndpointTimeout)
	if err != nil {
		return nil, err
	}
	res, perr := parseQwenASRResponse(raw, in.LanguageHints)
	if perr != nil {
		return nil, perr
	}
	body, contentType, nerr := normalizeQwenASRResult(res, in.ResponseFormat, in.TimestampGranularities)
	if nerr != nil {
		return nil, nerr
	}
	duration := int64(res.Duration + 0.5)
	if res.Duration > 0 && duration == 0 {
		duration = 1
	}
	return &relay.RawResponse{
		StatusCode:   http.StatusOK,
		ContentType:  contentType,
		Body:         body,
		DurationSecs: duration,
	}, nil
}

func parseQwenASRRequest(body []byte, contentType string) (*qwenASRInput, error) {
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil || mt != "multipart/form-data" || strings.TrimSpace(params["boundary"]) == "" {
		return nil, &relay.CallerParamError{Msg: "语音识别只接受 multipart/form-data 表单"}
	}
	fields := map[string][]string{}
	var fileBytes []byte
	var fileName, fileMime string
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		p, rerr := mr.NextPart()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, &relay.CallerParamError{Msg: "multipart 请求体解析失败"}
		}
		name := p.FormName()
		filename := p.FileName()
		if filename != "" {
			if name == "file" || name == "audio" {
				data, derr := io.ReadAll(io.LimitReader(p, qwenASRMaxUploadBytes+1))
				if derr != nil {
					return nil, &relay.CallerParamError{Msg: "读取音频文件失败"}
				}
				if len(data) > qwenASRMaxUploadBytes {
					return nil, &relay.CallerParamError{Msg: "音频文件过大"}
				}
				fileBytes = data
				fileName = filename
				fileMime = strings.TrimSpace(strings.Split(p.Header.Get("Content-Type"), ";")[0])
				continue
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(p, qwenASRTextFieldLimit))
			continue
		}
		if name == "" {
			continue
		}
		buf, berr := io.ReadAll(io.LimitReader(p, qwenASRTextFieldLimit+1))
		if berr != nil {
			return nil, &relay.CallerParamError{Msg: fmt.Sprintf("读取字段 %s 失败", name)}
		}
		if len(buf) > qwenASRTextFieldLimit {
			return nil, &relay.CallerParamError{Msg: fmt.Sprintf("字段 %s 过长", name)}
		}
		fields[name] = append(fields[name], strings.TrimSpace(string(buf)))
	}
	first := func(name string) string {
		if v := fields[name]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	in := &qwenASRInput{
		AudioRef:       first("audio"),
		AudioBytes:     fileBytes,
		AudioMIME:      fileMime,
		Prompt:         first("prompt"),
		ResponseFormat: strings.ToLower(first("response_format")),
		VocabularyID:   first("vocabulary_id"),
	}
	if in.ResponseFormat == "" {
		in.ResponseFormat = "json"
	}
	switch in.ResponseFormat {
	case "json", "text", "verbose_json", "srt", "vtt":
	default:
		return nil, &relay.CallerParamError{Msg: "response_format 不被支持（可选 json/text/verbose_json/srt/vtt）"}
	}
	if fileName != "" {
		in.Format = strings.ToLower(strings.TrimPrefix(filepath.Ext(fileName), "."))
		if in.AudioMIME == "" || strings.HasPrefix(strings.ToLower(in.AudioMIME), "application/octet-stream") {
			in.AudioMIME = audioContentType(in.Format)
		}
	}
	if in.AudioRef != "" {
		if !strings.HasPrefix(in.AudioRef, "http://") && !strings.HasPrefix(in.AudioRef, "https://") {
			return nil, &relay.CallerParamError{Msg: "audio 必须是公网 http(s) 地址"}
		}
		if in.Format == "" {
			clean := in.AudioRef
			if idx := strings.IndexByte(clean, '?'); idx >= 0 {
				clean = clean[:idx]
			}
			in.Format = strings.ToLower(strings.TrimPrefix(filepath.Ext(clean), "."))
		}
	}
	if v := first("sample_rate"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			in.SampleRate = n
		}
	}
	hints := append([]string{}, fields["language_hints[]"]...)
	if raw := first("language_hints"); raw != "" {
		var arr []string
		if json.Unmarshal([]byte(raw), &arr) == nil {
			hints = append(hints, arr...)
		} else {
			hints = append(hints, strings.Split(raw, ",")...)
		}
	}
	cleanHints := make([]string, 0, len(hints))
	for _, h := range hints {
		if s := strings.TrimSpace(h); s != "" {
			cleanHints = append(cleanHints, s)
		}
	}
	if len(cleanHints) == 0 {
		if lang := first("language"); lang != "" {
			cleanHints = []string{lang}
		}
	}
	if len(cleanHints) > 4 {
		return nil, &relay.CallerParamError{Msg: "language_hints 最多 4 个"}
	}
	in.LanguageHints = cleanHints
	if raw := first("hotwords"); raw != "" {
		var vocab map[string]int
		if err := json.Unmarshal([]byte(raw), &vocab); err != nil {
			return nil, &relay.CallerParamError{Msg: "hotwords 必须是 {\"词\": 权重} 形式的 JSON 对象"}
		}
		in.Vocabulary = vocab
	}
	in.KeepDialect, _ = parseBoolText(first("keep_dialect"))
	in.SpeakerDiarization, _ = parseBoolText(first("speaker_diarization"))
	gran := append([]string{}, fields["timestamp_granularities[]"]...)
	if raw := first("timestamp_granularities"); raw != "" {
		var arr []string
		if json.Unmarshal([]byte(raw), &arr) == nil {
			gran = append(gran, arr...)
		} else {
			gran = append(gran, strings.Split(raw, ",")...)
		}
	}
	for _, g := range gran {
		if s := strings.TrimSpace(g); s != "" {
			in.TimestampGranularities = append(in.TimestampGranularities, s)
		}
	}
	return in, nil
}

func parseBoolText(raw string) (bool, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false, false
	}
	return strings.EqualFold(raw, "true") || raw == "1", true
}

type qwenASRSentence struct {
	Begin      float64
	End        float64
	Text       string
	Speaker    int
	HasSpeaker bool
}

type qwenASRResult struct {
	Text      string
	Language  string
	Duration  float64
	Sentences []qwenASRSentence
}

func parseQwenASRResponse(raw []byte, hints []string) (*qwenASRResult, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("qwen-audio：ASR 响应不是合法 JSON")
	}
	out := &qwenASRResult{}
	output := qwenMap(root, "output")
	if output == nil {
		output = root
	}
	// 文本：优先 choices[0].message.content[].text
	out.Text = qwenString(output, "text", "transcription", "transcript")
	if out.Text == "" {
		if choices, ok := output["choices"].([]any); ok && len(choices) > 0 {
			if first, ok := choices[0].(map[string]any); ok {
				if msg := qwenMap(first, "message"); msg != nil {
					if s, ok := msg["content"].(string); ok {
						out.Text = strings.TrimSpace(s)
					} else if arr, ok := msg["content"].([]any); ok {
						parts := make([]string, 0, len(arr))
						for _, item := range arr {
							if m, ok := item.(map[string]any); ok {
								if t := qwenString(m, "text"); t != "" {
									parts = append(parts, t)
								}
							} else if s, ok := item.(string); ok {
								parts = append(parts, s)
							}
						}
						out.Text = strings.Join(parts, "")
					}
				}
			}
		}
	}
	// 分句：非说话人分离时官方返回 output.sentence（单句），开启分离返回 output.sentences。
	appendSentence := func(m map[string]any) {
		if m == nil {
			return
		}
		s := qwenASRSentence{Text: qwenString(m, "text")}
		// 官方单位为毫秒。
		if v, ok := qwenNumber(m, "begin_time", "start", "begin"); ok {
			s.Begin = v / 1000.0
		}
		if v, ok := qwenNumber(m, "end_time", "end"); ok {
			s.End = v / 1000.0
		}
		if v, ok := qwenNumber(m, "speaker_id", "speaker"); ok {
			s.Speaker = int(v)
			s.HasSpeaker = true
		}
		if s.Text != "" || s.End > s.Begin {
			out.Sentences = append(out.Sentences, s)
		}
	}
	if arr, ok := output["sentences"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				appendSentence(m)
			}
		}
	}
	if len(out.Sentences) == 0 {
		if one, ok := output["sentence"].(map[string]any); ok {
			appendSentence(one)
		}
	}
	if out.Text == "" && len(out.Sentences) > 0 {
		parts := make([]string, 0, len(out.Sentences))
		for _, s := range out.Sentences {
			if s.Text != "" {
				parts = append(parts, s.Text)
			}
		}
		out.Text = strings.Join(parts, "")
	}
	usage := qwenMap(root, "usage")
	if v, ok := qwenNumber(usage, "duration", "audio_duration"); ok && v > 0 {
		out.Duration = v
	} else if v, ok := qwenNumber(root, "duration"); ok && v > 0 {
		out.Duration = v
	}
	out.Language = qwenString(output, "language")
	if out.Language == "" && len(hints) > 0 {
		out.Language = hints[0]
	}
	return out, nil
}

func normalizeQwenASRResult(res *qwenASRResult, format string, granularities []string) ([]byte, string, error) {
	switch format {
	case "", "json":
		body, _ := json.Marshal(map[string]any{"text": res.Text})
		return body, "application/json", nil
	case "text":
		return []byte(res.Text), "text/plain; charset=utf-8", nil
	case "verbose_json":
		segments := make([]map[string]any, 0, len(res.Sentences))
		for i, s := range res.Sentences {
			item := map[string]any{"id": i, "start": s.Begin, "end": s.End, "text": s.Text}
			if s.HasSpeaker {
				item["speaker"] = s.Speaker
			}
			segments = append(segments, item)
		}
		payload := map[string]any{
			"task":     "transcribe",
			"language": res.Language,
			"duration": res.Duration,
			"text":     res.Text,
			"segments": segments,
		}
		if containsStr(granularities, "word") {
			payload["words"] = []any{}
		}
		body, _ := json.Marshal(payload)
		return body, "application/json", nil
	case "srt", "vtt":
		if len(res.Sentences) == 0 {
			return nil, "", &relay.CallerParamError{Msg: "该模型未返回分句时间戳，无法生成 srt/vtt 字幕，请改用 json 或 verbose_json"}
		}
		if format == "srt" {
			return []byte(buildSRT(res.Sentences)), "text/plain; charset=utf-8", nil
		}
		return []byte(buildVTT(res.Sentences)), "text/vtt; charset=utf-8", nil
	default:
		return nil, "", &relay.CallerParamError{Msg: "response_format 不被支持"}
	}
}

func containsStr(list []string, target string) bool {
	for _, v := range list {
		if strings.EqualFold(v, target) {
			return true
		}
	}
	return false
}

func formatTimestamp(sec float64, comma bool) string {
	if sec < 0 {
		sec = 0
	}
	total := int64(sec*1000 + 0.5)
	ms := total % 1000
	total /= 1000
	s := total % 60
	total /= 60
	m := total % 60
	h := total / 60
	sep := "."
	if comma {
		sep = ","
	}
	return fmt.Sprintf("%02d:%02d:%02d%s%03d", h, m, s, sep, ms)
}

func buildSRT(sentences []qwenASRSentence) string {
	var b strings.Builder
	for i, s := range sentences {
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", i+1, formatTimestamp(s.Begin, true), formatTimestamp(s.End, true), s.Text)
	}
	return b.String()
}

func buildVTT(sentences []qwenASRSentence) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	for i, s := range sentences {
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", i+1, formatTimestamp(s.Begin, false), formatTimestamp(s.End, false), s.Text)
	}
	return b.String()
}
