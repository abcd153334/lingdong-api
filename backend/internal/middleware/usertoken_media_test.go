package middleware

import "testing"

// TestMediaTicketRouteAllowlist 媒体票据只允许精确的媒体内容路由，不能靠路径子串放行。
func TestMediaTicketRouteAllowlist(t *testing.T) {
	allowed := []string{
		"/api/canvas-desktop/media-library/:id/content",
		"/api/canvas-desktop/media-library/archive",
		"/api/canvas-desktop/projects/:pid/paths/content",
		"/api/canvas-desktop/projects/:pid/blobs/:sha",
		"/api/user/tasks/:id/contents/:index",
	}
	for _, p := range allowed {
		if !mediaTicketPathAllowed(p) {
			t.Errorf("媒体路由应允许媒体票据: %s", p)
		}
	}
	// 旧实现会误放行的非媒体路由（含 /files/ 片段）与新路由必须拒绝。
	denied := []string{
		"/api/user/files/config",
		"/api/user/self",
		"/api/user/storage/files",
		"/api/user/sessions",
		"/api/canvas-desktop/projects",
		"/api/canvas-desktop/projects/:pid/paths",
		"/api/canvas-desktop/projects/:pid/works/package",
		"/api/user/chat/session",
	}
	for _, p := range denied {
		if mediaTicketPathAllowed(p) {
			t.Errorf("非媒体路由不得接受媒体票据: %s", p)
		}
	}
}
