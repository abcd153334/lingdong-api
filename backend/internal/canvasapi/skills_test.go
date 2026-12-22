package canvasapi

import (
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/internal/model"
)

const skillListTestSchema = "ld_test_canvas_skills"

func skillListTestDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + skillListTestSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if containsQuery(dsn) {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+skillListTestSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(
		&model.App{},
		&model.CanvasPluginInstall{},
		&dm.ContentPlugin{},
		&dm.ContentPluginVersion{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + skillListTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return gdb
}

func TestLoadInstalledSkillsDisplayNameFallback(t *testing.T) {
	gdb := skillListTestDB(t)
	now := time.Now()
	app := model.App{Slug: "default", Name: "默认应用", Status: model.AppStatusEnabled, AllowSelfIssue: true, CreatedAt: now, UpdatedAt: now}
	if err := gdb.Create(&app).Error; err != nil {
		t.Fatalf("建应用失败: %v", err)
	}
	market := dm.ContentPlugin{
		ID: "plg_market", AppID: app.ID, Kind: "skill", Slug: "market-skill",
		DisplayName: "市场展示名", Description: "市场描述", Author: "市场作者",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := gdb.Create(&market).Error; err != nil {
		t.Fatalf("建市场插件失败: %v", err)
	}
	version := dm.ContentPluginVersion{
		ID: "ver_market", PackageID: market.ID, Version: "1.2.0", Platform: "all", Status: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := gdb.Create(&version).Error; err != nil {
		t.Fatalf("建市场版本失败: %v", err)
	}
	install := model.CanvasPluginInstall{
		UserID: 1, AppID: 0, PluginKey: "skill:market-skill", VersionID: version.ID,
		Sha256: "abcdef", EntryRel: "SKILL.md", CreatedAt: now,
	}
	if err := gdb.Create(&install).Error; err != nil {
		t.Fatalf("建市场安装失败: %v", err)
	}
	upload := model.CanvasPluginInstall{
		UserID: 1, AppID: 0, PluginKey: "skill:upload-skill", VersionID: "",
		Sha256: "123456", EntryRel: "SKILL.md", DisplayName: "上传展示名",
		Description: "上传描述", Author: "上传作者", Version: "3.0.0", CreatedAt: now,
	}
	if err := gdb.Create(&upload).Error; err != nil {
		t.Fatalf("建上传安装失败: %v", err)
	}

	rows, err := loadInstalledSkills(gdb, 1)
	if err != nil {
		t.Fatalf("读取已安装技能失败: %v", err)
	}
	byKey := make(map[string]installedSkillRow, len(rows))
	for _, row := range rows {
		byKey[row.PluginKey] = row
	}
	marketRow := byKey["skill:market-skill"]
	if marketRow.DisplayName != "市场展示名" || marketRow.Description != "市场描述" || marketRow.Author != "市场作者" || marketRow.Version != "1.2.0" {
		t.Fatalf("市场安装空串应回退市场元数据，实际 %+v", marketRow)
	}
	uploadRow := byKey["skill:upload-skill"]
	if uploadRow.DisplayName != "上传展示名" || uploadRow.Version != "3.0.0" {
		t.Fatalf("上传元数据应优先于市场回退，实际 %+v", uploadRow)
	}
}

func TestParseInstalledSkillFrontmatterDisplayName(t *testing.T) {
	meta := parseSkillFrontmatter("---\nname: demo-skill\ndisplay_name: 顶层展示名\ndescription: 说明\n---\n")
	if meta.DisplayName != "顶层展示名" {
		t.Fatalf("display_name=%q want 顶层展示名", meta.DisplayName)
	}
}
