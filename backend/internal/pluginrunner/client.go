// Package pluginrunner 是服务端工具 runner 的 HTTP 客户端。
//
// runner 是独立容器（Node 22）；backend 只通过内网 HTTP 调用，
// 入口路径由服务端按安装记录（sha256 + entry_rel）计算，客户端不传任意路径。
package pluginrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// ContainerPluginsRoot 是 runner 容器内插件对象目录（storagedata 卷根下的 canvas-plugins）。
	ContainerPluginsRoot = "/plugins/canvas-plugins"
	healthCacheTTL       = 30 * time.Second
)

var shaRE = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Config 来自环境变量；缺 URL 或 token 视为未启用（能力位 false）。
type Config struct {
	BaseURL string
	Token   string
	Timeout time.Duration
}

// FromEnv 读取 `PLUGIN_RUNNER_URL` / `PLUGIN_RUNNER_TOKEN` / `PLUGIN_RUNNER_TIMEOUT_MS`。
func FromEnv() Config {
	timeout := 125 * time.Second
	if raw := strings.TrimSpace(os.Getenv("PLUGIN_RUNNER_TIMEOUT_MS")); raw != "" {
		if ms, err := time.ParseDuration(raw + "ms"); err == nil && ms > 0 {
			timeout = ms + 5*time.Second
		}
	}
	return Config{
		BaseURL: strings.TrimRight(strings.TrimSpace(os.Getenv("PLUGIN_RUNNER_URL")), "/"),
		Token:   strings.TrimSpace(os.Getenv("PLUGIN_RUNNER_TOKEN")),
		Timeout: timeout,
	}
}

// Enabled 报告是否配置了 runner（未配置时工具执行能力保持 false）。
func (c Config) Enabled() bool {
	return c.BaseURL != "" && c.Token != ""
}

// ToolExecutionAvailable 报告当前部署是否具备工具执行基质（runner 已配置且健康）。
//
// 只代表“runner 能执行插件”，不包含 agent 在线判断：助手能否真正调用由
// `canvasapi` 的 host-capabilities 组合（本函数 ∧ agent 在线）。两处共用这一个原始判据，
// 避免再写一套 URL/token 检查。
func ToolExecutionAvailable() bool {
	return FromEnv().Enabled() && HealthyCached()
}

// Client 是 runner 的最小客户端（健康检查 / 加载 / 调用 / 卸载）。
type Client struct {
	cfg  Config
	http *http.Client
}

// New 构造客户端；BaseURL 为空时所有方法返回明确错误。
func New(cfg Config) *Client {
	return &Client{cfg: cfg, http: &http.Client{Timeout: cfg.Timeout}}
}

// ToolInfo 是加载结果里的工具描述。
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// CallResult 是工具调用结果（content/details 由工具决定，原样透传）。
type CallResult struct {
	Content json.RawMessage `json:"content"`
	Details json.RawMessage `json:"details"`
}

// ContainerEntryPath 把安装记录映射成 runner 容器内路径。
func ContainerEntryPath(sha, entryRel string) (string, error) {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if !shaRE.MatchString(sha) {
		return "", fmt.Errorf("插件摘要非法")
	}
	rel := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(entryRel), "\\", "/"), "/")
	clean := path.Clean(rel)
	if clean == "." || clean == "" || strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("插件入口路径非法")
	}
	return ContainerPluginsRoot + "/" + sha + "/" + clean, nil
}

func (c *Client) do(ctx context.Context, method, endpoint string, body any, out any) error {
	if !c.cfg.Enabled() {
		return fmt.Errorf("工具 runner 未配置")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.BaseURL+endpoint, reader)
	if err != nil {
		return err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("x-runner-token", c.cfg.Token)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var failure struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(payload, &failure) == nil && failure.Error != "" {
			return fmt.Errorf("工具 runner 返回 %d：%s", resp.StatusCode, failure.Error)
		}
		return fmt.Errorf("工具 runner 返回 %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(payload, out)
}

// Health 探活。
func (c *Client) Health(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/health", nil, nil)
}

// Load 让 runner 载入插件入口并返回工具列表。
func (c *Client) Load(ctx context.Context, pluginID, entryPath string) ([]ToolInfo, error) {
	var out struct {
		Tools []ToolInfo `json:"tools"`
	}
	err := c.do(ctx, http.MethodPost, "/tools/load", map[string]any{
		"pluginId": pluginID, "entryPath": entryPath,
	}, &out)
	return out.Tools, err
}

// Call 执行一次工具调用。
func (c *Client) Call(ctx context.Context, pluginID, entryPath, tool string, args json.RawMessage, timeoutMs int) (CallResult, error) {
	var out CallResult
	body := map[string]any{"pluginId": pluginID, "entryPath": entryPath, "tool": tool}
	if len(args) > 0 {
		body["args"] = args
	}
	if timeoutMs > 0 {
		body["timeoutMs"] = timeoutMs
	}
	err := c.do(ctx, http.MethodPost, "/tools/call", body, &out)
	return out, err
}

// Dispose 卸载插件 Worker（安装覆盖/删除时调用，避免旧代码常驻）。
func (c *Client) Dispose(ctx context.Context, pluginID string) error {
	return c.do(ctx, http.MethodPost, "/tools/dispose", map[string]any{"pluginId": pluginID}, nil)
}

var (
	healthMu      sync.Mutex
	healthAt      time.Time
	healthCached  bool
	healthProbing bool
)

// Healthy 同步探活（管理诊断/测试用）；失败不抛错。
func Healthy(ctx context.Context) bool {
	cfg := FromEnv()
	if !cfg.Enabled() {
		return false
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ok := New(cfg).Health(probe) == nil
	healthMu.Lock()
	healthCached = ok
	healthAt = time.Now()
	healthMu.Unlock()
	return ok
}

// HealthyCached 只读缓存（30s），过期时后台刷新并返回上一次结果。
//
// 能力位不能等探活：runner 未部署时 2s 超时会把 host-capabilities 拖慢，
// 而它决定首屏入口是否显示。
func HealthyCached() bool {
	cfg := FromEnv()
	if !cfg.Enabled() {
		return false
	}
	healthMu.Lock()
	fresh := time.Since(healthAt) < healthCacheTTL
	cached := healthCached
	needProbe := !fresh && !healthProbing
	if needProbe {
		healthProbing = true
	}
	healthMu.Unlock()
	if !needProbe {
		return cached
	}
	go func() {
		_ = Healthy(context.Background())
		healthMu.Lock()
		healthProbing = false
		healthMu.Unlock()
	}()
	return cached
}

// DisposeAsync 用短超时后台卸载；失败只记日志，不影响安装/删除结果。
func DisposeAsync(pluginID string) {
	cfg := FromEnv()
	if !cfg.Enabled() || strings.TrimSpace(pluginID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = New(cfg).Dispose(ctx, pluginID)
	}()
}
