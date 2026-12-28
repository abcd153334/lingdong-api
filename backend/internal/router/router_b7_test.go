package router

import (
	"testing"

	"github.com/gin-gonic/gin"
)

// TestB7RoutesRegistered 守住 B7 新增的两条路由（物理删除 + 容量体检）。
//
// 与 TestPackageRoutesRegistered 同理：价值主要在「路由树能否构建」——
// `/tasks/:id` 上同时挂 GET/DELETE，还要与 `/tasks/:id/contents/:index` 共存，
// 一旦 Gin 判成冲突就会 panic，这类问题只在启动瞬间暴露。
func TestB7RoutesRegistered(t *testing.T) {
	got := routeSet(New())
	for _, want := range []string{
		"DELETE /api/admin/tasks/:id",
		"GET /api/admin/data/capacity",
	} {
		if !got[want] {
			t.Fatalf("路由缺失: %s", want)
		}
	}
}

// routeSet 把路由表摊平成 "METHOD PATH" 集合。
func routeSet(r *gin.Engine) map[string]bool {
	out := map[string]bool{}
	for _, ri := range r.Routes() {
		out[ri.Method+" "+ri.Path] = true
	}
	return out
}
