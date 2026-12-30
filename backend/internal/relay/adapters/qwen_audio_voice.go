package adapters

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"lingdong-api/internal/relay"
)

const (
	qwenVoiceEnrollmentModel = "voice-enrollment"
	qwenDefaultPreviewText   = "你好，欢迎使用灵动语音合成服务，祝你生活愉快。"
)

// CreateVoice 实现音色设计与音色复刻创建。
func (q QwenAudio) CreateVoice(ctx context.Context, cfg *relay.ChannelConfig, req *relay.VoiceCreateRequest) (*relay.VoiceResult, error) {
	if req == nil {
		return nil, fmt.Errorf("qwen-audio：音色请求为空")
	}
	input := map[string]any{
		"action":       "create_voice",
		"target_model": req.UpstreamModel,
		"prefix":       req.Prefix,
	}
	if len(req.LanguageHints) > 0 {
		input["language_hints"] = req.LanguageHints
	}
	if req.Kind == "design" {
		input["voice_prompt"] = req.Prompt
		preview := strings.TrimSpace(req.PreviewText)
		if preview == "" {
			preview = qwenDefaultPreviewText
		}
		input["preview_text"] = preview
	} else {
		audioRef := strings.TrimSpace(req.AudioURL)
		if audioRef == "" {
			if len(req.AudioBytes) == 0 {
				return nil, &relay.CallerParamError{Msg: "缺少参考音频"}
			}
			mimeType := strings.TrimSpace(req.AudioMime)
			if mimeType == "" || !strings.HasPrefix(mimeType, "audio/") {
				mimeType = audioContentType(req.AudioFormat)
			}
			audioRef = "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(req.AudioBytes)
		}
		input["audio"] = audioRef
		if req.MaxPromptAudioLength > 0 {
			input["max_prompt_audio_length"] = req.MaxPromptAudioLength
		}
		if req.EnablePreprocess != nil {
			input["enable_preprocess"] = *req.EnablePreprocess
		}
		if req.EnableVolumeNormalization != nil {
			// 官方字段类型为字符串 "true"/"false"（不是 boolean）。
			if *req.EnableVolumeNormalization {
				input["enable_volume_normalization"] = "true"
			} else {
				input["enable_volume_normalization"] = "false"
			}
		}
	}
	payload := map[string]any{
		"model": qwenVoiceEnrollmentModel,
		"input": input,
	}
	if req.Kind == "design" {
		params := map[string]any{}
		if req.SampleRate > 0 {
			params["sample_rate"] = req.SampleRate
		}
		if strings.TrimSpace(req.PreviewFormat) != "" {
			params["response_format"] = strings.TrimSpace(req.PreviewFormat)
		}
		if len(params) > 0 {
			payload["parameters"] = params
		}
	}
	raw, err := qwenDoJSON(ctx, cfg, qwenAudioCustomPath, payload, qwenAudioMinTimeout)
	if err != nil {
		return nil, err
	}
	return parseQwenVoiceResponse(raw, req.Kind == "design")
}

// QueryVoice 查询上游音色状态。
func (q QwenAudio) QueryVoice(ctx context.Context, cfg *relay.ChannelConfig, upstreamVoiceID, upstreamModel string) (*relay.VoiceResult, error) {
	payload := map[string]any{
		"model": qwenVoiceEnrollmentModel,
		"input": map[string]any{
			"action":   "query_voice",
			"voice_id": upstreamVoiceID,
		},
	}
	raw, err := qwenDoJSON(ctx, cfg, qwenAudioCustomPath, payload, qwenAudioMinTimeout)
	if err != nil {
		return nil, err
	}
	return parseQwenVoiceResponse(raw, false)
}

// UpdateVoice 更新复刻音色的参考音频（仅公网 URL）。
func (q QwenAudio) UpdateVoice(ctx context.Context, cfg *relay.ChannelConfig, upstreamVoiceID, upstreamModel string, req *relay.VoiceCreateRequest) (*relay.VoiceResult, error) {
	if req == nil || strings.TrimSpace(req.AudioURL) == "" {
		return nil, &relay.CallerParamError{Msg: "更新音色必须提供公网音频地址"}
	}
	payload := map[string]any{
		"model": qwenVoiceEnrollmentModel,
		"input": map[string]any{
			"action":   "update_voice",
			"voice_id": upstreamVoiceID,
			"audio":    req.AudioURL,
		},
	}
	raw, err := qwenDoJSON(ctx, cfg, qwenAudioCustomPath, payload, qwenAudioMinTimeout)
	if err != nil {
		return nil, err
	}
	return parseQwenVoiceResponse(raw, false)
}

// DeleteVoice 删除上游音色。
func (q QwenAudio) DeleteVoice(ctx context.Context, cfg *relay.ChannelConfig, upstreamVoiceID, upstreamModel string) error {
	payload := map[string]any{
		"model": qwenVoiceEnrollmentModel,
		"input": map[string]any{
			"action":   "delete_voice",
			"voice_id": upstreamVoiceID,
		},
	}
	_, err := qwenDoJSON(ctx, cfg, qwenAudioCustomPath, payload, qwenAudioMinTimeout)
	return err
}

// parseQwenVoiceResponse 是 customization 响应的唯一解析入口（容错多套字段路径）。
func parseQwenVoiceResponse(raw []byte, isDesign bool) (*relay.VoiceResult, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("qwen-audio：音色响应不是合法 JSON")
	}
	output := qwenMap(root, "output")
	if output == nil {
		output = qwenMap(root, "data")
	}
	if output == nil {
		output = root
	}
	res := &relay.VoiceResult{
		VoiceID:   qwenString(output, "voice_id", "voice", "id"),
		Status:    qwenString(output, "status", "voice_status", "state"),
		ErrorCode: qwenString(output, "error_code"),
		RawStatus: qwenString(output, "status", "voice_status", "state"),
	}
	if res.VoiceID == "" {
		res.VoiceID = qwenString(root, "voice_id")
	}
	// 预览音频：对象或字符串两种形态
	var previewData, previewFormat string
	switch v := output["preview_audio"].(type) {
	case map[string]any:
		previewData = qwenString(v, "data", "base64")
		// 官方字段名为 response_format（兼容旧写法 format）。
		previewFormat = qwenString(v, "response_format", "format")
	case string:
		previewData = strings.TrimSpace(v)
	}
	if previewData == "" {
		previewData = qwenString(output, "preview_audio_data")
	}
	if previewData != "" {
		if data, err := decodeBase64Loose(previewData); err == nil && len(data) > 0 {
			res.PreviewAudio = data
			ct := audioContentType(previewFormat)
			if previewFormat == "" {
				ct = sniffAudioContentType(data)
			}
			res.PreviewContentType = ct
		}
	}
	if res.Status == "" {
		if isDesign && len(res.PreviewAudio) > 0 {
			res.Status = "OK"
		} else {
			res.Status = "DEPLOYING"
		}
	}
	if strings.EqualFold(res.Status, "UNDEPLOYED") && res.ErrorCode == "" {
		res.ErrorCode = "voice_create_failed"
	}
	return res, nil
}

// sniffAudioContentType 按字节魔数识别音频 MIME；上游未回传格式时避免臆造 audio/wav。
func sniffAudioContentType(data []byte) string {
	switch {
	case len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE":
		return "audio/wav"
	case len(data) >= 3 && string(data[0:3]) == "ID3":
		return "audio/mpeg"
	case len(data) >= 2 && data[0] == 0xFF && data[1]&0xE0 == 0xE0:
		return "audio/mpeg"
	case len(data) >= 4 && string(data[0:4]) == "OggS":
		return "audio/ogg"
	case len(data) >= 4 && string(data[0:4]) == "fLaC":
		return "audio/flac"
	case len(data) >= 8 && string(data[4:8]) == "ftyp":
		return "audio/mp4"
	}
	return ""
}
