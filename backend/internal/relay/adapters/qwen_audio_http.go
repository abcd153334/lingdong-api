package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"lingdong-api/internal/relay"
)

// qwenClient 构造带最小超时的上游客户端（SSRF 防护与报文留痕复用 relay 设施）。
func qwenClient(cfg *relay.ChannelConfig, min time.Duration) *http.Client {
	timeout := relay.DefaultAdapterTimeout
	if cfg != nil && cfg.Timeout > 0 {
		timeout = cfg.Timeout
	}
	if min > timeout {
		timeout = min
	}
	return relay.UpstreamClient(timeout)
}

func applyQwenHeaders(req *http.Request, cfg *relay.ChannelConfig) {
	relay.SetAuthHeader(req, cfg)
	if cfg == nil || len(cfg.Options) == 0 {
		return
	}
	var opt qwenAudioOptions
	if json.Unmarshal(cfg.Options, &opt) == nil {
		if ws := strings.TrimSpace(opt.WorkspaceID); ws != "" {
			req.Header.Set("X-DashScope-WorkSpace", ws)
		}
	}
}

// qwenDoJSON 向千问自定义路径发 JSON POST；非 2xx 统一返回 relay.StatusError。
func qwenDoJSON(ctx context.Context, cfg *relay.ChannelConfig, path string, payload any, minTimeout time.Duration) ([]byte, error) {
	if cfg == nil {
		return nil, &relay.ConfigError{Field: "channel", Msg: "渠道配置为空"}
	}
	if cfg.OptionsErr != nil {
		return nil, cfg.OptionsErr
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("qwen-audio：请求体序列化失败: %w", err)
	}
	target, err := relay.BuildRawURL(cfg, path)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("qwen-audio：构造请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	applyQwenHeaders(req, cfg)
	resp, err := qwenClient(cfg, minTimeout).Do(req)
	if err != nil {
		return nil, fmt.Errorf("上游请求失败：%w", err)
	}
	defer resp.Body.Close()
	// 千问音色设计会返回 base64 预览音频（200 字 48kHz WAV 可逼近/超过 8MiB），
	// 响应上限与二进制音频对齐（32MiB），避免长预览被误判为上游体过大。
	buf, rerr := relay.ReadUpstreamBody(resp.Body, relay.MaxBinaryBodyBytes)
	if rerr != nil {
		return nil, fmt.Errorf("读取上游响应失败：%w", rerr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, relay.StatusError(resp.StatusCode, snippet(buf))
	}
	return buf, nil
}

// 下面是容错解析辅助：参考文档为 SDK 视角，底层字段名可能有多套写法，
// 统一收敛在这里解析，真机确认后只改这一处。

func qwenMap(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	v, ok := m[key]
	if !ok {
		return nil
	}
	out, _ := v.(map[string]any)
	return out
}

func qwenString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, key := range keys {
		if v, ok := m[key]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func qwenNumber(m map[string]any, keys ...string) (float64, bool) {
	if m == nil {
		return 0, false
	}
	for _, key := range keys {
		v, ok := m[key]
		if !ok {
			continue
		}
		switch n := v.(type) {
		case float64:
			return n, true
		case int:
			return float64(n), true
		case int64:
			return float64(n), true
		case json.Number:
			if f, err := n.Float64(); err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

func audioContentType(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "mp3":
		return "audio/mpeg"
	case "wav":
		return "audio/wav"
	case "pcm":
		return "audio/pcm"
	case "opus":
		return "audio/opus"
	case "m4a":
		return "audio/mp4"
	case "ogg":
		return "audio/ogg"
	}
	return "application/octet-stream"
}

// qwenReadAllLimit 读取响应体并限制上限。
func qwenReadAllLimit(r io.Reader, limit int64) ([]byte, error) {
	return relay.ReadUpstreamBody(r, limit)
}
