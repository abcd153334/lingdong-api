package router

import (
	"strings"
	"testing"
)

// TestCanvasPluginRoutes 锁定 Web/桌面插件分发入口与路径命名。
//
// 两个目标：
//  1. `/plugin-catalog` 与 `/plugin-packages/**` 必须在两个凭证面上都注册；
//  2. 不得出现含 `/plugins` 的路由（声明式插件系统已下线，守卫是路径级的）。
func TestCanvasPluginRoutes(t *testing.T) {
	r := New()
	live := map[string]bool{}
	for _, route := range r.Routes() {
		live[route.Method+" "+route.Path] = true
		if strings.Contains(route.Path, "/plugins") {
			t.Fatalf("插件路由不得使用 /plugins 前缀：%s", route.Path)
		}
	}
	want := []string{
		"GET /api/canvas/plugin-catalog",
		"POST /api/canvas/plugin-packages/resolve",
		"POST /api/canvas/plugin-packages/commit",
		"POST /api/canvas/plugin-packages/discard",
		"GET /api/canvas/plugin-packages/:kind/:id/entry",
		"DELETE /api/canvas/plugin-packages/:kind/:id",
		"GET /api/canvas-desktop/plugin-catalog",
		"POST /api/canvas-desktop/plugin-packages/commit",
		"GET /api/canvas/host-capabilities",
		"GET /api/canvas/skills",
		"GET /api/canvas/skills/:slug/files",
		"GET /api/canvas/skills/:slug/file",
		// 作品导入云端：Web/桌面共用同一实现（Web 走 canvas-desktop Bearer 面）。
		"POST /api/canvas/works/:workId/import",
		"POST /api/canvas-desktop/works/:workId/import",
	}
	for _, path := range want {
		if !live[path] {
			t.Fatalf("缺少路由 %s", path)
		}
	}
	if live["GET /api/canvas/node-plugins"] {
		t.Fatal("旧的 /node-plugins 占位必须删除")
	}
}
