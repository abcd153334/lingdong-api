package canvasapi

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

// 本文件守的是「从画布工作区发布作品」的打包契约：
//  1. 排除规则与桌面一致（凭证/会话/临时物不进公开包）；
//  2. project.json 元信息判据：非画布项目与缺 project.json 一律拒绝；
//  3. 封面/视频必须是工作区内已存在的相对路径。

const worksPackageSchema = "ld_test_canvas_works_package"

func worksPackageDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + worksPackageSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+worksPackageSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.WorkspacePath{}, &model.Blob{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + worksPackageSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

// TestPackageExcludedRules 断言排除规则与桌面 `works-package.ts` 逐条一致。
func TestPackageExcludedRules(t *testing.T) {
	excluded := []string{"Thumbs.db", ".DS_Store", "auth.json", "auth-token.json", "user.session", "run.log", "a.bak", "a.orig", "a.rej", "a.tmp"}
	for _, name := range excluded {
		if !packageExcludedFile(name) {
			t.Errorf("%s 必须排除（凭证/会话/临时物不得进公开包）", name)
		}
	}
	kept := []string{"project.json", "画布1.json", "auth.md", "session.json", "note.txt"}
	for _, name := range kept {
		if packageExcludedFile(name) {
			t.Errorf("%s 不应被排除", name)
		}
	}
	if !packageExcludedRel(".agent/session.json") {
		t.Error(".agent 目录下的文件必须排除")
	}
	if !packageExcludedRel("sub/logs/run.json") {
		t.Error("任意层级的 logs 目录必须排除")
	}
	if packageExcludedRel("sub/keep.json") {
		t.Error("普通子目录文件不应被排除")
	}
}

// TestParsePackagedProjectMeta 断言元信息判据：非画布项目与坏 JSON 一律拒绝。
func TestParsePackagedProjectMeta(t *testing.T) {
	if _, _, err := parsePackagedProjectMeta([]byte("not json")); err == nil {
		t.Fatal("坏 JSON 必须失败")
	}
	if _, _, err := parsePackagedProjectMeta([]byte(`{"name":"作品A","mode":"story"}`)); err == nil {
		t.Fatal("非画布项目必须失败")
	}
	name, version, err := parsePackagedProjectMeta([]byte(`{"name":"  ","mode":"canvas"}`))
	if err != nil {
		t.Fatalf("画布项目应通过: %v", err)
	}
	if name != "未命名项目" {
		t.Errorf("空项目名应回落为「未命名项目」，实际 %q", name)
	}
	if version != canvasProjectSchemaVersion {
		t.Errorf("缺 schema_version 应回落为 %d，实际 %d", canvasProjectSchemaVersion, version)
	}
	if _, version, err = parsePackagedProjectMeta([]byte(`{"name":"作品A","mode":"canvas","schema_version":3}`)); err != nil || version != 3 {
		t.Fatalf("应读取 project.json 里的 schema_version：version=%d err=%v", version, err)
	}
}

// TestPutWorkspaceAssetRejectsBadPath 断言封面/视频路径必须是工作区内的相对路径。
func TestPutWorkspaceAssetRejectsBadPath(t *testing.T) {
	for _, rel := range []string{"", "/etc/passwd", "../secret.png", "a/../../b.png"} {
		err := putWorkspaceAsset(context.Background(), 1, 1, "P", "W", "cover", rel)
		var def errs.Def
		if !errors.As(err, &def) || def.Code != errs.CodeInvalidParam {
			t.Errorf("rel=%q 应映射为 invalid_param，实际 %v", rel, err)
		}
	}
}

// TestPutWorkspaceAssetMissingFile 断言工作区里没有该文件时显式 404（不静默写空资产）。
func TestPutWorkspaceAssetMissingFile(t *testing.T) {
	worksPackageDB(t)
	t.Setenv("STORAGE_DIR", t.TempDir())
	conf.Load()

	const uid = 4444
	const pid = "01TESTPROJECT3"
	err := putWorkspaceAsset(context.Background(), 1, uid, pid, "W", "cover", "media/missing.png")
	var def errs.Def
	if !errors.As(err, &def) || def.Code != errs.CodeNotFound {
		t.Fatalf("应映射为 not_found，实际 %v", err)
	}
}
