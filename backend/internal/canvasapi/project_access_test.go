package canvasapi

import (
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

// 本文件守「旧链路项目入口统一走成员 ACL」：
//  1. 成员按角色读/写：editor 可读可写，viewer 只读；
//  2. 旧生成链路能力（owner_only）只对 owner 开放；
//  3. 非成员统一 project_not_found，停用项目统一 project_disabled。

const projectAccessSchema = "ld_test_canvas_project_access"

func projectAccessDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("LD_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + projectAccessSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if containsQuery(dsn) {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+projectAccessSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(
		&model.CanvasProject{},
		&model.ProjectMember{},
		&model.CollabRoom{},
		&model.DocUpdate{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + projectAccessSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func TestLoadProjectMemberCapabilities(t *testing.T) {
	gdb := projectAccessDB(t)
	now := time.Now()
	const pid = "PACCESS"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "团队项目", Status: model.CanvasProjectStatusEnabled,
		CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	members := []model.ProjectMember{
		{ProjectID: pid, UserID: 1, Role: model.ProjectRoleOwner},
		{ProjectID: pid, UserID: 2, Role: model.ProjectRoleEditor},
		{ProjectID: pid, UserID: 3, Role: model.ProjectRoleViewer},
	}
	for i := range members {
		members[i].JoinedAt = now
		members[i].UpdatedAt = now
		if err := gdb.Create(&members[i]).Error; err != nil {
			t.Fatalf("建成员失败: %v", err)
		}
	}

	cases := []struct {
		name string
		uid  uint64
		cap  string
		want error
	}{
		{"owner 可读", 1, "read", nil},
		{"owner 可写", 1, "edit", nil},
		{"owner 可用旧生成链路", 1, "owner_only", nil},
		{"editor 可读", 2, "read", nil},
		{"editor 可写", 2, "edit", nil},
		{"editor 不可用旧生成链路", 2, "owner_only", errs.Forbidden},
		{"viewer 可读", 3, "read", nil},
		{"viewer 不可写", 3, "edit", errs.Forbidden},
		{"非成员不可读", 4, "read", errs.CanvasProjectNotFound},
	}
	for _, tc := range cases {
		if _, err := loadProject(tc.uid, pid, tc.cap); err != tc.want {
			t.Fatalf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}

	if err := gdb.Model(&model.CanvasProject{}).Where("id = ?", pid).
		Update("status", model.CanvasProjectStatusDisabled).Error; err != nil {
		t.Fatalf("停用项目失败: %v", err)
	}
	if _, err := loadProject(1, pid, "read"); err != errs.CanvasProjectDisabled {
		t.Fatalf("停用项目应返回 project_disabled: got %v", err)
	}
}
