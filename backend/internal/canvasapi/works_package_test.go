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

// TestPackageExcludedRules 断言统一包规范的工作区排除规则（与桌面 package-format.ts 对齐）。
func TestPackageExcludedRules(t *testing.T) {
	excluded := []string{"Thumbs.db", ".DS_Store", "auth.json", "auth-token.json", "user.session", "run.log", "a.bak", "a.orig", "a.rej", "a.tmp"}
	for _, name := range excluded {
		if !isExcludedWorkspaceRelPath(name) {
			t.Errorf("%s 必须排除（凭证/会话/临时物不得进公开包）", name)
		}
	}
	kept := []string{"画布1.json", "assets/n1/a.png", "assets/n1/auth.md", "note.txt"}
	for _, name := range kept {
		if isExcludedWorkspaceRelPath(name) {
			t.Errorf("%s 不应被排除", name)
		}
	}
	if !isExcludedWorkspaceRelPath(".agent/session.json") {
		t.Error(".agent 目录下的文件必须排除")
	}
	if !isExcludedWorkspaceRelPath(".preview/x.json") {
		t.Error(".preview 目录下的文件必须排除")
	}
	if !isExcludedWorkspaceRelPath("sub/logs/run.json") {
		t.Error("任意层级的 logs 目录必须排除")
	}
	if isExcludedWorkspaceRelPath("sub/keep.json") {
		t.Error("普通子目录文件不应被排除")
	}
	if !isProjectRootArtifactName("thumbs") || !isProjectRootArtifactName("llm-chat") || !isProjectRootArtifactName("media-queue") {
		t.Error("项目根运行期目录必须视为非公开产物")
	}
	if isProjectRootArtifactName("canvas") {
		t.Error("canvas 不是私有产物")
	}
}

func TestWorkPackageLayout(t *testing.T) {
	cases := []struct {
		entries []string
		want    string
	}{
		{[]string{"works-package.json", "project.json", "canvas/a.json"}, "v2"},
		{[]string{"project.json", "画布1.json", "assets/a.png"}, "flat"},
		{[]string{"project.json", "画布1.json", "canvas/readme.md"}, "flat"},
		{[]string{"project.json", "canvas/画布1.json", "canvas/assets/a.png", "thumbs/a.png", "llm-chat/s.json"}, "prefixed"},
		{[]string{"project.json"}, "unknown"},
	}
	for _, c := range cases {
		if got := workPackageLayout(c.entries); got != c.want {
			t.Errorf("layout(%v)=%s want %s", c.entries, got, c.want)
		}
	}
	if _, ok := normalizeWorkPackagePath("../a.json"); ok {
		t.Error("穿越路径必须拒绝")
	}
	if _, ok := normalizeWorkPackagePath("canvas/CON.png"); ok {
		t.Error("Windows 保留名必须拒绝")
	}
	if got, _ := normalizeWorkPackagePath("canvas//assets\\a.png"); got != "canvas/assets/a.png" {
		t.Errorf("路径归一化错误：%q", got)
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
