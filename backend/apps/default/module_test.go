package defaultapp

import (
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRegisterAdminContentPackageRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	New().RegisterAdmin(engine.Group("/api/admin"))

	live := map[string]bool{}
	for _, route := range engine.Routes() {
		live[route.Method+" "+route.Path] = true
		if strings.Contains(route.Path, "/plugins") {
			t.Fatalf("插件管理路由不得含 /plugins：%s", route.Path)
		}
	}

	for _, want := range []string{
		"GET /api/admin/apps/:id/content-packages",
		"POST /api/admin/apps/:id/content-packages",
		"POST /api/admin/apps/:id/content-packages/groups/:kind/:slug/versions",
		"PUT /api/admin/apps/:id/content-packages/groups/:kind/:slug",
		"DELETE /api/admin/apps/:id/content-packages/groups/:kind/:slug",
		"PATCH /api/admin/apps/:id/content-packages/versions/:pid/status",
		"DELETE /api/admin/apps/:id/content-packages/versions/:pid",
	} {
		if !live[want] {
			t.Fatalf("缺少路由 %s", want)
		}
	}
}

// TestRegisterWorkRoutes 锁住作品分享的路由形状。
//
// 重点不是"有没有注册"，而是：
//   - meta/mine 静态段必须与 :wid 参数段共存且能命中（gin 静态优先）；
//   - 资产路径按段固定（cover/video/project），不引入 :kind 参数；
//   - 管理端只有一条状态流转 PATCH，不再拆 review/offline 两个 POST。
func TestRegisterWorkRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	mod := New()
	mod.RegisterPublic(engine.Group("/api/apps"))
	mod.RegisterUserRead(engine.Group("/api/apps"))
	mod.RegisterUserWrite(engine.Group("/api/apps"))
	upload, ok := mod.(interface{ RegisterUserUpload(*gin.RouterGroup) })
	if !ok {
		t.Fatal("默认应用未实现 RegisterUserUpload")
	}
	upload.RegisterUserUpload(engine.Group("/api/apps"))
	mod.RegisterAdmin(engine.Group("/api/admin"))

	live := map[string]bool{}
	for _, route := range engine.Routes() {
		live[route.Method+" "+route.Path] = true
	}
	for _, want := range []string{
		"GET /api/apps/:slug/works/meta",
		"GET /api/apps/:slug/works",
		"GET /api/apps/:slug/works/mine",
		"GET /api/apps/:slug/works/:wid",
		"GET /api/apps/:slug/works/:wid/assets/cover",
		"GET /api/apps/:slug/works/:wid/assets/video",
		"GET /api/apps/:slug/works/:wid/download",
		"POST /api/apps/:slug/works",
		"PUT /api/apps/:slug/works/:wid/assets/cover",
		"PUT /api/apps/:slug/works/:wid/assets/video",
		"PUT /api/apps/:slug/works/:wid/assets/project",
		"POST /api/apps/:slug/works/:wid/assets/:kind/upload-sessions",
		"GET /api/apps/:slug/works/:wid/assets/:kind/upload-sessions/:sid",
		"PUT /api/apps/:slug/works/:wid/assets/:kind/upload-sessions/:sid/chunks/:index",
		"POST /api/apps/:slug/works/:wid/assets/:kind/upload-sessions/:sid/complete",
		"POST /api/apps/:slug/works/:wid/submit",
		"DELETE /api/apps/:slug/works/:wid",
		"GET /api/admin/apps/:id/works",
		"GET /api/admin/apps/:id/works/:wid",
		"GET /api/admin/apps/:id/works/:wid/assets/cover",
		"GET /api/admin/apps/:id/works/:wid/assets/video",
		"PATCH /api/admin/apps/:id/works/:wid/status",
		"DELETE /api/admin/apps/:id/works/:wid",
	} {
		if !live[want] {
			t.Fatalf("缺少路由 %s", want)
		}
	}
}
