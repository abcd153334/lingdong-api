package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"lingdong-api/internal/relay"
)

const (
	maxModelListBytes = 2 << 20
	maxModelListItems = 5000
)

// ListModels 拉取上游 /v1/models。
//
// 路径、鉴权头、Base URL 版本段全部复用 relay.BuildURL / SetAuthHeader：
// 声明式 path_overrides 与 x-api-key 渠道不需要第二套实现。
func (OpenAI) ListModels(ctx context.Context, cfg *relay.ChannelConfig) (relay.UpstreamModelList, error) {
	if cfg == nil {
		return relay.UpstreamModelList{}, &relay.ConfigError{Field: "channel", Msg: "适配器 openai：渠道配置为空"}
	}
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return relay.UpstreamModelList{}, &relay.ConfigError{Field: "base_url", Msg: "适配器 openai：Base URL 未配置"}
	}
	if strings.TrimSpace(cfg.APIKey) == "" {
		return relay.UpstreamModelList{}, fmt.Errorf("适配器 openai：密钥池为空")
	}
	target, err := relay.BuildURL(cfg, relay.PathModels, "")
	if err != nil {
		return relay.UpstreamModelList{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return relay.UpstreamModelList{}, fmt.Errorf("适配器 openai：构造请求失败: %w", err)
	}
	relay.SetAuthHeader(req, cfg)

	resp, err := client(cfg).Do(req)
	if err != nil {
		return relay.UpstreamModelList{}, fmt.Errorf("拉取模型列表失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusBadRequest ||
		resp.StatusCode == http.StatusNotFound ||
		resp.StatusCode == http.StatusMethodNotAllowed {
		return relay.UpstreamModelList{}, &relay.ProbeUnsupportedError{StatusCode: resp.StatusCode}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return relay.UpstreamModelList{}, fmt.Errorf("拉取模型列表失败：上游返回 %d（GET %s）", resp.StatusCode, target)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelListBytes+1))
	if err != nil {
		return relay.UpstreamModelList{}, fmt.Errorf("读取模型列表失败：%w", err)
	}
	if len(body) > maxModelListBytes {
		return relay.UpstreamModelList{}, fmt.Errorf("上游模型列表超过 %d 字节，已拒绝解析", maxModelListBytes)
	}
	models, err := parseUpstreamModels(body)
	if err != nil {
		return relay.UpstreamModelList{}, err
	}
	truncated := len(models) > maxModelListItems
	if truncated {
		models = models[:maxModelListItems]
	}
	return relay.UpstreamModelList{Models: models, Truncated: truncated}, nil
}

// parseUpstreamModels 接受三种常见形状：
//
//	{"data":[{"id":"gpt-4o",...}]}      OpenAI 标准
//	{"models":[{"name":"gpt-4o",...}]}  部分兼容实现
//	[{"id":"gpt-4o"}]                   顶层数组
//
// 每项可以是对象（id/name/owned_by/created），也可以是纯字符串。
func parseUpstreamModels(body []byte) ([]relay.UpstreamModel, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("上游返回空模型列表")
	}
	var raws []json.RawMessage
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &raws); err != nil {
			return nil, fmt.Errorf("解析模型列表失败：%w", err)
		}
	} else {
		var obj struct {
			Data   []json.RawMessage `json:"data"`
			Models []json.RawMessage `json:"models"`
		}
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, fmt.Errorf("解析模型列表失败：%w", err)
		}
		if len(obj.Data) > 0 {
			raws = obj.Data
		} else {
			raws = obj.Models
		}
	}
	if len(raws) == 0 {
		return []relay.UpstreamModel{}, nil
	}

	seen := make(map[string]relay.UpstreamModel, len(raws))
	for _, raw := range raws {
		m, ok := parseOneModel(raw)
		if !ok {
			continue
		}
		if _, dup := seen[m.ID]; !dup {
			seen[m.ID] = m
		}
	}
	out := make([]relay.UpstreamModel, 0, len(seen))
	for _, m := range seen {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].ID) < strings.ToLower(out[j].ID)
	})
	return out, nil
}

func parseOneModel(raw json.RawMessage) (relay.UpstreamModel, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return relay.UpstreamModel{}, false
		}
		return relay.UpstreamModel{ID: s, Name: s}, true
	}
	var obj struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		OwnedBy string `json:"owned_by"`
		Created int64  `json:"created"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return relay.UpstreamModel{}, false
	}
	obj.ID = strings.TrimSpace(obj.ID)
	obj.Name = strings.TrimSpace(obj.Name)
	if obj.ID == "" {
		obj.ID = obj.Name
	}
	if obj.ID == "" {
		return relay.UpstreamModel{}, false
	}
	if obj.Name == "" {
		obj.Name = obj.ID
	}
	return relay.UpstreamModel{
		ID: obj.ID, Name: obj.Name, OwnedBy: strings.TrimSpace(obj.OwnedBy), CreatedAt: obj.Created,
	}, true
}
