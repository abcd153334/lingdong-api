package pluginrunner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestContainerEntryPath(t *testing.T) {
	sha := strings.Repeat("a", 64)
	got, err := ContainerEntryPath(sha, "pkg/index.tool.js")
	if err != nil {
		t.Fatalf("合法入口不应报错: %v", err)
	}
	if got != ContainerPluginsRoot+"/"+sha+"/pkg/index.tool.js" {
		t.Fatalf("路径映射异常: %s", got)
	}
	for _, bad := range []struct{ sha, rel string }{
		{"not-a-sha", "index.js"},
		{sha, "../etc/passwd"},
		{sha, ""},
		{sha, "."},
	} {
		if _, err := ContainerEntryPath(bad.sha, bad.rel); err == nil {
			t.Fatalf("应拒绝非法入口: %+v", bad)
		}
	}
}

func TestClientCallsRunner(t *testing.T) {
	sha := strings.Repeat("b", 64)
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-runner-token") != "token-1" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"鉴权失败"}`))
			return
		}
		calls = append(calls, r.URL.Path)
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/tools/load":
			if !strings.Contains(readBody(r), "entryPath") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"缺少入口路径"}`))
				return
			}
			_, _ = w.Write([]byte(`{"tools":[{"name":"echo","description":"","parameters":{}}]}`))
		case "/tools/call":
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ok"}],"details":{"id":"x"}}`))
		case "/tools/dispose":
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"未知端点"}`))
		}
	}))
	defer srv.Close()

	client := New(Config{BaseURL: srv.URL, Token: "token-1", Timeout: 3 * time.Second})
	ctx := context.Background()
	if err := client.Health(ctx); err != nil {
		t.Fatalf("健康检查失败: %v", err)
	}
	entry, err := ContainerEntryPath(sha, "index.tool.js")
	if err != nil {
		t.Fatalf("入口映射失败: %v", err)
	}
	tools, err := client.Load(ctx, "tool:demo", entry)
	if err != nil || len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("加载异常: %v %+v", err, tools)
	}
	result, err := client.Call(ctx, "tool:demo", entry, "echo", json.RawMessage(`{"a":1}`), 1000)
	if err != nil {
		t.Fatalf("调用失败: %v", err)
	}
	if string(result.Content) == "" {
		t.Fatalf("调用结果为空")
	}
	if err := client.Dispose(ctx, "tool:demo"); err != nil {
		t.Fatalf("卸载失败: %v", err)
	}
	if len(calls) != 4 {
		t.Fatalf("端点调用次数异常: %v", calls)
	}
}

func TestClientRejectsBadToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"鉴权失败"}`))
	}))
	defer srv.Close()

	client := New(Config{BaseURL: srv.URL, Token: "bad", Timeout: time.Second})
	err := client.Health(context.Background())
	if err == nil || !strings.Contains(err.Error(), "鉴权失败") {
		t.Fatalf("应回传鉴权失败: %v", err)
	}
}

func TestClientDisabledWithoutConfig(t *testing.T) {
	client := New(Config{})
	if err := client.Health(context.Background()); err == nil {
		t.Fatalf("未配置时必须报错")
	}
}

func readBody(r *http.Request) string {
	raw, _ := io.ReadAll(r.Body)
	return string(raw)
}
