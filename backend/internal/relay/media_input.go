package relay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"lingdong-api/internal/model"
)

const (
	AudioWireBase64  = "base64"
	AudioWireDataURL = "data_url"
)

var audioDataURLHosts = []string{"aliyuncs.com", "qianwenaiapi.com"}

var audioDataURLIdentityKeywords = []string{
	"aliyun", "dashscope", "bailian", "qwen", "百炼", "通义", "千问", "阿里",
}

// EffectiveMediaInput 解析渠道音频输入方言：显式 adapter_config.media_input.audio 优先，
// 否则按渠道端点/身份事实推导（阿里百炼/DashScope 端点必须 Data URL）。
// 客户端直连的 packages/shared/src/llm-chat/audio-dialect.ts 使用同一谓词集。
func EffectiveMediaInput(decl AdapterConfig, ch *model.Channel) MediaInputConfig {
	if decl.MediaInput != nil {
		if audio := strings.TrimSpace(decl.MediaInput.Audio); audio != "" {
			return MediaInputConfig{Audio: audio}
		}
	}
	if channelNeedsAudioDataURL(ch) {
		return MediaInputConfig{Audio: AudioWireDataURL}
	}
	return MediaInputConfig{Audio: AudioWireBase64}
}

func channelNeedsAudioDataURL(ch *model.Channel) bool {
	if ch == nil {
		return false
	}
	if isAudioDataURLHost(hostOfURL(ch.BaseURL)) {
		return true
	}
	identity := strings.ToLower(strings.TrimSpace(ch.Name + " " + ch.PresetGroup))
	for _, keyword := range audioDataURLIdentityKeywords {
		if strings.Contains(identity, keyword) {
			return true
		}
	}
	return false
}

func hostOfURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

func isAudioDataURLHost(host string) bool {
	if host == "" {
		return false
	}
	for _, domain := range audioDataURLHosts {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

// compileMediaInputBody 把平台规范媒体块按当前候选渠道声明的方言编译成上游可接受形状。
// 只处理 chat/completions 的 messages[].content[]；没有媒体块时原样返回 body。
func compileMediaInputBody(body []byte, contentType string, decl AdapterConfig) ([]byte, error) {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if ct != "" && !strings.Contains(ct, "json") {
		return body, nil
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return body, nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return body, nil
	}
	rawMessages, ok := top["messages"]
	if !ok {
		return body, nil
	}
	var messages []json.RawMessage
	if err := json.Unmarshal(rawMessages, &messages); err != nil {
		return body, nil
	}
	changed := false
	var media MediaInputConfig
	if decl.MediaInput != nil {
		media = *decl.MediaInput
	}
	for mi, rawMsg := range messages {
		var msg map[string]json.RawMessage
		if err := json.Unmarshal(rawMsg, &msg); err != nil {
			continue
		}
		rawContent, ok := msg["content"]
		if !ok {
			continue
		}
		var parts []json.RawMessage
		if err := json.Unmarshal(rawContent, &parts); err != nil {
			continue // content 是纯字符串，无媒体块
		}
		msgChanged := false
		for pi, rawPart := range parts {
			newPart, partChanged, err := compileMediaPart(rawPart, media)
			if err != nil {
				return nil, err
			}
			if partChanged {
				parts[pi] = newPart
				msgChanged = true
			}
		}
		if !msgChanged {
			continue
		}
		newContent, err := json.Marshal(parts)
		if err != nil {
			return nil, err
		}
		msg["content"] = newContent
		newMsg, err := json.Marshal(msg)
		if err != nil {
			return nil, err
		}
		messages[mi] = newMsg
		changed = true
	}
	if !changed {
		return body, nil
	}
	newMessages, err := json.Marshal(messages)
	if err != nil {
		return nil, err
	}
	top["messages"] = newMessages
	out, err := json.Marshal(top)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func compileMediaPart(raw json.RawMessage, media MediaInputConfig) (json.RawMessage, bool, error) {
	var part map[string]json.RawMessage
	if err := json.Unmarshal(raw, &part); err != nil {
		return raw, false, nil
	}
	var typ string
	if rawType, ok := part["type"]; ok {
		_ = json.Unmarshal(rawType, &typ)
	}
	switch typ {
	case "input_audio":
		return compileAudioPart(part, media.Audio)
	case "video_url":
		return compileVideoPart(part)
	default:
		return raw, false, nil
	}
}

func compileAudioPart(part map[string]json.RawMessage, mode string) (json.RawMessage, bool, error) {
	if mode == "" {
		mode = "base64"
	}
	var audio map[string]any
	if err := json.Unmarshal(part["input_audio"], &audio); err != nil {
		return nil, false, &CallerParamError{Msg: "音频内容块格式不合法"}
	}
	data, _ := audio["data"].(string)
	format, _ := audio["format"].(string)
	data = strings.TrimSpace(data)
	if data == "" {
		return nil, false, &CallerParamError{Msg: "音频内容块缺少 data"}
	}
	format = strings.ToLower(strings.TrimSpace(format))
	var next string
	switch mode {
	case "data_url":
		if strings.HasPrefix(data, "data:") || strings.HasPrefix(data, "http://") || strings.HasPrefix(data, "https://") {
			next = data
		} else {
			mime, err := audioMimeForFormat(format, data)
			if err != nil {
				return nil, false, err
			}
			next = "data:" + mime + ";base64," + data
		}
	case "base64":
		if strings.HasPrefix(data, "data:") {
			comma := strings.IndexByte(data, ',')
			if comma < 0 || comma == len(data)-1 {
				return nil, false, &CallerParamError{Msg: "音频 Data URL 缺少 base64 内容"}
			}
			next = data[comma+1:]
		} else if strings.HasPrefix(data, "http://") || strings.HasPrefix(data, "https://") {
			return nil, false, &CallerParamError{Msg: "本模型音频输入只接受 base64，请更换支持音频 URL 的模型"}
		} else {
			next = data
		}
	default:
		return nil, false, &CallerParamError{Msg: "本模型未声明可用的音频输入编码"}
	}
	if next == data {
		return nil, false, nil
	}
	audio["data"] = next
	rawAudio, err := json.Marshal(audio)
	if err != nil {
		return nil, false, err
	}
	part["input_audio"] = rawAudio
	out, err := json.Marshal(part)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

func audioMimeForFormat(format, data string) (string, error) {
	switch format {
	case "wav":
		return "audio/wav", nil
	case "mp3":
		return "audio/mpeg", nil
	case "":
		// 兼容已带 data URL 前缀但被上层当 raw base64 的情况：只从载荷判断不了格式，明确报错。
		return "", &CallerParamError{Msg: "音频内容块缺少 format（仅支持 wav / mp3）"}
	default:
		return "", &CallerParamError{Msg: fmt.Sprintf("不支持的音频格式 %q（仅支持 wav / mp3）", format)}
	}
}

// 视频块目前不改写：URL 与 data URL 在各兼容渠道的可接受性由模型能力闸控制，
// 云服务端路径会优先发布 URL；这里保留调用方内容，避免破坏已在运行的视频输入。
func compileVideoPart(part map[string]json.RawMessage) (json.RawMessage, bool, error) {
	var video map[string]any
	if err := json.Unmarshal(part["video_url"], &video); err != nil {
		return nil, false, &CallerParamError{Msg: "视频内容块格式不合法"}
	}
	u, _ := video["url"].(string)
	if strings.TrimSpace(u) == "" {
		return nil, false, &CallerParamError{Msg: "视频内容块缺少 url"}
	}
	return nil, false, nil
}
