package canvasapi

import (
	"context"
	"testing"

	"lingdong-api/internal/model"
)

func TestProjectBrandName(t *testing.T) {
	gdb := adminCanvasTestDB(t)
	app := model.App{Slug: "brand-agent", Name: "后台名", DisplayName: "星辰创作", Status: model.AppStatusEnabled, AllowSelfIssue: true}
	if err := gdb.Create(&app).Error; err != nil {
		t.Fatalf("建应用失败: %v", err)
	}
	project := model.CanvasProject{ID: "01BRANDPROJECT000000000000", AppID: app.ID, Name: "项目", Status: 1}
	if err := gdb.Create(&project).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	if got := projectBrandName(context.Background(), project.ID); got != "星辰创作" {
		t.Fatalf("brand_name=%q want 星辰创作", got)
	}

	empty := model.App{Slug: "brand-fallback", Name: "回落名称", Status: model.AppStatusEnabled, AllowSelfIssue: true}
	if err := gdb.Create(&empty).Error; err != nil {
		t.Fatalf("建应用失败: %v", err)
	}
	fallbackProject := model.CanvasProject{ID: "01BRANDFALLBACK00000000000", AppID: empty.ID, Name: "项目2", Status: 1}
	if err := gdb.Create(&fallbackProject).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	if got := projectBrandName(context.Background(), fallbackProject.ID); got != "回落名称" {
		t.Fatalf("空展示名应回落应用名，得到 %q", got)
	}

	if got := projectBrandName(context.Background(), "missing-project"); got != "" {
		t.Fatalf("项目不存在应返回空串，得到 %q", got)
	}
}
