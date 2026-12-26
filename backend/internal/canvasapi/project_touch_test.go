package canvasapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/realtime"
	"lingdong-api/internal/model"
)

// TestTouchProjectUpdatesLastOpenedOnly 验证最近活跃时间接口的权限与字段边界：
// 1. 有效成员（含 viewer）可 touch；非成员/停用项目被拒绝；
// 2. 只更新 last_opened_at，不改变内容 updated_at、revision；
// 3. projectView 输出 lastOpenedAt。
func TestTouchProjectUpdatesLastOpenedOnly(t *testing.T) {
	gdb := projectAccessDB(t)
	gin.SetMode(gin.TestMode)
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	const pid = "PTOUCH0000000000000000001"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "触摸项目", Status: model.CanvasProjectStatusEnabled,
		Revision: 5, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	members := []model.ProjectMember{
		{ProjectID: pid, UserID: 1, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now},
		{ProjectID: pid, UserID: 3, Role: model.ProjectRoleViewer, JoinedAt: now, UpdatedAt: now},
	}
	for i := range members {
		if err := gdb.Create(&members[i]).Error; err != nil {
			t.Fatalf("建成员失败: %v", err)
		}
	}

	callTouch := func(uid uint64) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set("user_id", uid)
		})
		r.POST("/projects/:pid/touch", touchProject)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/projects/"+pid+"/touch", nil)
		r.ServeHTTP(w, req)
		return w
	}

	if w := callTouch(3); w.Code != http.StatusOK {
		t.Fatalf("viewer touch 应成功: status=%d body=%s", w.Code, w.Body.String())
	}
	var row model.CanvasProject
	if err := gdb.First(&row, "id = ?", pid).Error; err != nil {
		t.Fatalf("读取项目失败: %v", err)
	}
	if row.LastOpenedAt == nil {
		t.Fatal("touch 后 last_opened_at 不应为空")
	}
	if !row.UpdatedAt.Equal(now) {
		t.Fatalf("touch 不得修改 updated_at: got %s want %s", row.UpdatedAt, now)
	}
	if row.Revision != 5 {
		t.Fatalf("touch 不得修改 revision: got %d", row.Revision)
	}
	if v := toView(&row, ""); v.LastOpenedAt == "" {
		t.Fatal("projectView 应输出 lastOpenedAt")
	}

	lastOpened := *row.LastOpenedAt
	if w := callTouch(4); w.Code == http.StatusOK {
		t.Fatalf("非成员 touch 应被拒绝: %s", w.Body.String())
	}
	if err := gdb.First(&row, "id = ?", pid).Error; err != nil {
		t.Fatalf("读取项目失败: %v", err)
	}
	if row.LastOpenedAt == nil || !row.LastOpenedAt.Equal(lastOpened) {
		t.Fatal("非成员 touch 不得修改 last_opened_at")
	}

	if err := gdb.Model(&model.CanvasProject{}).Where("id = ?", pid).
		UpdateColumn("status", model.CanvasProjectStatusDisabled).Error; err != nil {
		t.Fatalf("停用项目失败: %v", err)
	}
	if w := callTouch(1); w.Code == http.StatusOK {
		t.Fatalf("停用项目 touch 应被拒绝: %s", w.Body.String())
	}
}

// TestCollabDocUpdateBumpsProjectUpdatedOnly 验证桌面/Web 云端项目编辑（Y.Doc 文档增量）
// 会刷新项目内容修改时间 updated_at；不触碰 revision 与 last_opened_at。
func TestCollabDocUpdateBumpsProjectUpdatedOnly(t *testing.T) {
	gdb := projectAccessDB(t)
	old := time.Now().Add(-10 * time.Second).UTC().Truncate(time.Microsecond)
	const pid = "PTOUCH0000000000000000002"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "编辑项目", Status: model.CanvasProjectStatusEnabled,
		Revision: 7, CreatedAt: old, UpdatedAt: old,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	store := realtime.NewPGRoomStore(gdb)
	const instance = "touch-test-instance"
	epoch, err := store.Claim(pid, instance, time.Minute)
	if err != nil {
		t.Fatalf("房间认领失败: %v", err)
	}
	if _, err := store.AppendUpdate(pid, instance, epoch, 1, []byte{1, 2, 3}, time.Minute); err != nil {
		t.Fatalf("追加文档增量失败: %v", err)
	}
	var row model.CanvasProject
	if err := gdb.First(&row, "id = ?", pid).Error; err != nil {
		t.Fatalf("读取项目失败: %v", err)
	}
	if !row.UpdatedAt.After(old) {
		t.Fatalf("文档增量后 updated_at 应刷新: old=%s now=%s", old, row.UpdatedAt)
	}
	if row.Revision != 7 {
		t.Fatalf("文档增量只更新内容修改时间，不应修改 revision: got %d", row.Revision)
	}
	if row.LastOpenedAt != nil {
		t.Fatalf("文档增量不应修改 last_opened_at: got %s", row.LastOpenedAt)
	}
}
