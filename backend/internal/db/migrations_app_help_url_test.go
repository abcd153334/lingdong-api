package db

import (
	"os"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/model"
)

const appHelpURLMigTestSchema = "ld_test_m71_app_help_url"

func withAppHelpURLMigDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("DROP SCHEMA IF EXISTS " + appHelpURLMigTestSchema + " CASCADE").Error; err != nil {
		t.Fatalf("清理 schema 失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA " + appHelpURLMigTestSchema).Error; err != nil {
		t.Fatalf("建 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+appHelpURLMigTestSchema), silent)
	if err != nil {
		t.Fatalf("连接 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.App{}, &model.DataMigration{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + appHelpURLMigTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return gdb
}

func TestMigrateAppHelpURL(t *testing.T) {
	gdb := withAppHelpURLMigDB(t)

	if err := gdb.Exec(`ALTER TABLE apps ADD COLUMN support_url varchar(512) NOT NULL DEFAULT ''`).Error; err != nil {
		t.Fatalf("补旧列失败: %v", err)
	}
	app := &model.App{Slug: "legacy-help", Name: "旧应用", Status: model.AppStatusEnabled, AllowSelfIssue: true}
	if err := gdb.Create(app).Error; err != nil {
		t.Fatalf("造应用失败: %v", err)
	}
	if err := gdb.Exec(`UPDATE apps SET support_url = ? WHERE id = ?`, "https://example.com/docs", app.ID).Error; err != nil {
		t.Fatalf("写旧列失败: %v", err)
	}

	rep, err := MigrateAppHelpURL(gdb, false)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if rep.Copied != 1 || !rep.DroppedColumn {
		t.Fatalf("迁移结果不符合预期: %+v", rep)
	}
	var got model.App
	if err := gdb.First(&got, app.ID).Error; err != nil {
		t.Fatalf("读取应用失败: %v", err)
	}
	if got.HelpURL != "https://example.com/docs" {
		t.Fatalf("help_url 回填错误: %q", got.HelpURL)
	}
	hasOld, err := columnExists(gdb, "apps", "support_url")
	if err != nil {
		t.Fatalf("检查旧列失败: %v", err)
	}
	if hasOld {
		t.Fatal("旧列 support_url 应已删除")
	}

	second, err := MigrateAppHelpURL(gdb, false)
	if err != nil {
		t.Fatalf("二次迁移失败: %v", err)
	}
	if !second.Skipped {
		t.Fatalf("二次迁移应跳过: %+v", second)
	}
}

func TestMigrateAppHelpURLFreshDB(t *testing.T) {
	gdb := withAppHelpURLMigDB(t)
	rep, err := MigrateAppHelpURL(gdb, false)
	if err != nil {
		t.Fatalf("全新库迁移失败: %v", err)
	}
	if rep.DroppedColumn || rep.Copied != 0 {
		t.Fatalf("全新库不应回填或删列: %+v", rep)
	}
	second, err := MigrateAppHelpURL(gdb, false)
	if err != nil {
		t.Fatalf("全新库二次迁移失败: %v", err)
	}
	if !second.Skipped {
		t.Fatalf("全新库二次迁移应跳过: %+v", second)
	}
}
