package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"lingdong-api/internal/relay"
)

// 阿里千问音频适配器（TTS / ASR / 音色设计 / 音色复刻）。
//
// 按仓库既有原则用原生 HTTP 实现（不引入第三方 SDK 依赖）：
// 出站 URL/鉴权/SSRF/错误分类全部复用 relay 的统一设施。
const (
	qwenAudioDefaultBase = "https://cn-beijing.maas.qianwenaiapi.com"
	qwenAudioTTSPath     = "/api/v1/services/audio/tts/SpeechSynthesizer"
	qwenAudioASRPath     = "/api/v1/services/aigc/multimodal-generation/generation"
	qwenAudioCustomPath  = "/api/v1/services/audio/tts/customization"
	qwenAudioMinTimeout  = 120 * time.Second
)

func init() {
	_ = relay.RegisterAdapter(QwenAudio{})
}

// QwenAudio 是阿里千问音频适配器。
type QwenAudio struct{}

var (
	_ relay.Adapter               = QwenAudio{}
	_ relay.EndpointSupporter     = QwenAudio{}
	_ relay.OptionsSupporter      = QwenAudio{}
	_ relay.VoiceAdapter          = QwenAudio{}
	_ relay.TaskAdapter           = QwenAudio{}
	_ relay.AsyncEndpointSupplier = QwenAudio{}
)

// Name 返回适配器标识。
func (QwenAudio) Name() string { return "qwen-audio" }

// Caps 返回能力子集。
func (QwenAudio) Caps() []string { return []string{"tts", "asr", "audioCaption", "passthrough"} }

// SupportsEndpoint 声明承接的端点（不支持语音翻译）。
func (QwenAudio) SupportsEndpoint(kind relay.EndpointKind) bool {
	switch kind {
	case relay.KindAudioSpeech, relay.KindAudioTranscriptions, relay.KindAudioCaptions:
		return true
	default:
		return false
	}
}

// AsyncEndpoints 声明承接的异步任务端点。
func (QwenAudio) AsyncEndpoints() []string { return []string{"audio/captions"} }

type qwenAudioOptions struct {
	WorkspaceID string `json:"workspace_id"`
}

// ValidateAdapterOptions 校验渠道私有配置（仅支持 workspace_id，严格拒绝未知字段）。
func (QwenAudio) ValidateAdapterOptions(raw []byte) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var opt qwenAudioOptions
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&opt); err != nil {
		return &relay.ConfigError{
			Scope: "渠道适配器配置错误", Field: "adapter_options",
			Msg: "阿里千问（语音）仅支持 workspace_id：" + err.Error(),
		}
	}
	return nil
}

// Test 通过只读的音色列表接口探测鉴权与可达性。
func (q QwenAudio) Test(ctx context.Context, cfg *relay.ChannelConfig) error {
	if cfg == nil {
		return &relay.ConfigError{Field: "channel", Msg: "适配器 qwen-audio：渠道配置为空"}
	}
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return &relay.ConfigError{Field: "base_url", Msg: "适配器 qwen-audio：Base URL 未配置"}
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		return fmt.Errorf("适配器 qwen-audio：密钥池为空")
	}
	payload := map[string]any{
		"model": "voice-enrollment",
		"input": map[string]any{"action": "list_voice", "page_index": 0, "page_size": 1},
	}
	_, err := qwenDoJSON(ctx, cfg, qwenAudioCustomPath, payload, qwenAudioMinTimeout)
	if err == nil {
		return nil
	}
	if code := relay.StatusOf(err); code != 0 {
		switch {
		case code == http.StatusUnauthorized || code == http.StatusForbidden:
			return fmt.Errorf("上游返回 %d（鉴权失败）", code)
		case code == http.StatusBadRequest || code == http.StatusNotFound || code == http.StatusMethodNotAllowed:
			return &relay.ProbeUnsupportedError{StatusCode: code, Target: qwenAudioCustomPath}
		default:
			return fmt.Errorf("上游返回 %d", code)
		}
	}
	return fmt.Errorf("连通失败：%w", err)
}

// Chat 不支持（本适配器只承接音频端点）。
func (QwenAudio) Chat(context.Context, *relay.ChannelConfig, *relay.RelayRequest) (*relay.RelayResponse, error) {
	return nil, fmt.Errorf("qwen-audio 不支持对话端点")
}

// Embeddings 不支持。
func (QwenAudio) Embeddings(context.Context, *relay.ChannelConfig, *relay.RelayRequest) (*relay.RelayResponse, error) {
	return nil, fmt.Errorf("qwen-audio 不支持向量端点")
}

// Completions 不支持。
func (QwenAudio) Completions(context.Context, *relay.ChannelConfig, *relay.RelayRequest) (*relay.RelayResponse, error) {
	return nil, fmt.Errorf("qwen-audio 不支持补全端点")
}

// StreamChat 不支持。
func (QwenAudio) StreamChat(context.Context, *relay.ChannelConfig, *relay.RelayRequest, func(relay.SSEFrame) error) (*relay.StreamResult, error) {
	return nil, fmt.Errorf("qwen-audio 不支持流式对话")
}

// Forward 按端点分派 TTS / ASR。
func (q QwenAudio) Forward(ctx context.Context, cfg *relay.ChannelConfig, r *relay.RelayRequest, path string) (*relay.RawResponse, error) {
	switch path {
	case relay.PathAudioSpeech:
		return q.forwardTTS(ctx, cfg, r)
	case relay.PathAudioTranscriptions:
		return q.forwardASR(ctx, cfg, r)
	case relay.PathAudioTranslations:
		return nil, &relay.CallerParamError{Msg: "该模型不支持语音翻译"}
	case relay.PathAudioCaptions:
		return nil, &relay.CallerParamError{Msg: "音频标注为异步任务，请通过画布音频标注接口或异步任务接口提交"}
	default:
		return nil, fmt.Errorf("qwen-audio 不支持路径 %s", path)
	}
}
