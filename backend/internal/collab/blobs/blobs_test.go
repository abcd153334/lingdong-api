package blobs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

func TestNormalizeProjectPath(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"assets/n1/a.png", "assets/n1/a.png", true},
		{"/assets/n1/a.png", "assets/n1/a.png", true},
		{"assets\\n1\\a.png", "assets/n1/a.png", true},
		{"assets/n1/../a.png", "assets/a.png", true},
		{"../secret.txt", "", false},
		{"", "", false},
		{"assets/../../secret", "", false},
		{"a\x00b", "", false},
	}
	for _, c := range cases {
		got, err := NormalizeProjectPath(c.raw)
		if c.ok && (err != nil || got != c.want) {
			t.Fatalf("%q 期望 %q，实际 %q err=%v", c.raw, c.want, got, err)
		}
		if !c.ok && err == nil {
			t.Fatalf("%q 应被拒绝，实际 %q", c.raw, got)
		}
	}
}

func TestReservedDocumentPaths(t *testing.T) {
	reserved := []string{
		"project.json", ".agent/sessions/a.jsonl", ".preview/x.png",
		"画布1.json", "dir/画布.json", "assets/n1/content.md",
	}
	for _, p := range reserved {
		if !IsReservedDocumentPath(p) {
			t.Fatalf("客户端保留路径应拒绝: %s", p)
		}
	}
	allowed := []string{"assets/n1/a.png", "assets/previz/kiln/session/a.json", "assets/n1/scene.json", "notes.md"}
	for _, p := range allowed {
		if IsReservedDocumentPath(p) {
			t.Fatalf("普通素材路径不应拒绝: %s", p)
		}
	}
	// worker internal：允许 .agent/** 与 assets/** 会话/场景 JSON；仍禁止画布 JSON/正文/project.json。
	for _, p := range []string{".agent/sessions/a.jsonl", "assets/previz/kiln/session/a.json", "assets/n1/out.mp4"} {
		if !IsWorkerWritablePath(p) {
			t.Fatalf("worker 合法写入被拒: %s", p)
		}
	}
	for _, p := range []string{"project.json", "画布1.json", "assets/n1/content.md", ".preview/x.png"} {
		if IsWorkerWritablePath(p) {
			t.Fatalf("worker 保留路径应拒绝: %s", p)
		}
	}
}

func TestPathCategoryAndInternal(t *testing.T) {
	cases := map[string]string{
		".agent/sessions/a.jsonl": "agent-session",
		".preview/x.png":          "internal",
		"assets/n1/a.png":         "asset",
		"画布1.json":                "canvas",
		"project.json":            "project",
		"notes.md":                "file",
	}
	for p, want := range cases {
		if got := PathCategoryOf(p); got != want {
			t.Fatalf("PathCategoryOf(%q)=%q，期望 %q", p, got, want)
		}
	}
	if !IsInternalPath(".agent/sessions/a.jsonl") || !IsInternalPath(".preview/x.png") {
		t.Fatal("内部路径识别失败")
	}
	if IsInternalPath("assets/n1/a.png") {
		t.Fatal("普通素材不应识别为内部路径")
	}
}

const blobTestSchema = "ld_test_collab_blobs"

func blobTestDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + blobTestSchema).Error; err != nil {
		t.Fatalf("创建 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+blobTestSchema), silent)
	if err != nil {
		t.Fatalf("打开测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.CanvasProject{}, &model.Blob{}, &model.WorkspacePath{},
		&model.ProjectBlob{}, &model.ProjectUploadPending{}, &model.ProjectOutput{}, &model.ProjectChatMessage{}, &model.TaskOutbox{},
		&model.User{}, &model.ProjectMember{}, &model.LongTermFile{},
		&model.DocSnapshot{}, &model.DocUpdate{}, &model.Upload{}, &model.File{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	// 配额校验需要分组存储策略：默认分组给出足够容量，避免无关用例被 disabled 拦截。
	conf.Load()
	prevConf := conf.System().All()
	conf.System().Set("group_discount", json.RawMessage(
		`{"default":{"discount":1000000,"storage_mb":5120,"retention_days":180}}`))
	t.Cleanup(func() { conf.System().Reload(prevConf) })
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + blobTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return gdb
}

// TestPutPathCASNoopAndInternal 守：
// - 同 kind + 同 blob 写入短路（不递增 version、不新增 outbox、不 bump revision）；
// - expectedHash 不匹配返回冲突，匹配才更新；
// - 内部运行时路径（.agent/.preview）不递增 revision、不发通用投影事件；
// - 普通路径写事件带 category。
func TestPutPathCASNoopAndInternal(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	svc := NewService(gdb)
	now := time.Now()
	const pid = "PBLOB1"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "blob-test", Status: model.CanvasProjectStatusEnabled, Revision: 5, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	blobA := strings.Repeat("a", 64)
	blobB := strings.Repeat("b", 64)
	for _, sha := range []string{blobA, blobB} {
		if err := gdb.Create(&model.Blob{Sha256: sha, Size: 1, Mime: "text/plain", CreatedAt: now}).Error; err != nil {
			t.Fatalf("建 blob 失败: %v", err)
		}
	}
	revision := func() int64 {
		var p model.CanvasProject
		if err := gdb.Where("id = ?", pid).First(&p).Error; err != nil {
			t.Fatal(err)
		}
		return p.Revision
	}
	outboxCount := func() int64 {
		var n int64
		if err := gdb.Model(&model.TaskOutbox{}).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}

	const internalPath = ".agent/sessions/a.jsonl"
	view, err := svc.PutPathWithExpectedHash(ctx, pid, internalPath, "file", blobA, 1, "")
	if err != nil {
		t.Fatalf("内部路径首次写入失败: %v", err)
	}
	if view.Version != 1 || revision() != 5 || outboxCount() != 0 {
		t.Fatalf("内部路径不应 bump revision/发事件: version=%d rev=%d outbox=%d", view.Version, revision(), outboxCount())
	}
	// 相同 blob 重复写：短路，版本不变。
	if v, err := svc.PutPathWithExpectedHash(ctx, pid, internalPath, "file", blobA, 1, blobHashOf(blobA)); err != nil || v.Version != 1 {
		t.Fatalf("相同 blob 应短路: v=%+v err=%v", v, err)
	}
	// hash 不匹配：冲突。
	if _, err := svc.PutPathWithExpectedHash(ctx, pid, internalPath, "file", blobB, 1, blobHashOf(blobA)+"x"); !errors.Is(err, errs.CanvasRevisionConflict) && err != errs.CanvasRevisionConflict {
		t.Fatalf("hash 不匹配应返回冲突，实际 %v", err)
	}
	// 正确 hash 更新到新 blob：版本 +1，仍不发事件。
	if v, err := svc.PutPathWithExpectedHash(ctx, pid, internalPath, "file", blobB, 1, blobHashOf(blobA)); err != nil || v.Version != 2 {
		t.Fatalf("正确 hash 应更新: v=%+v err=%v", v, err)
	}
	if revision() != 5 || outboxCount() != 0 {
		t.Fatalf("内部路径更新后仍不应 bump/发事件: rev=%d outbox=%d", revision(), outboxCount())
	}
	// 删除 hash 不匹配冲突；匹配后删除成功且不发事件。
	if err := svc.DeletePathWithExpectedHash(ctx, pid, internalPath, blobHashOf(blobA)); err != errs.CanvasRevisionConflict {
		t.Fatalf("删除 hash 不匹配应冲突，实际 %v", err)
	}
	if err := svc.DeletePathWithExpectedHash(ctx, pid, internalPath, blobHashOf(blobB)); err != nil {
		t.Fatal(err)
	}
	if revision() != 5 || outboxCount() != 0 {
		t.Fatalf("内部路径删除不应 bump/发事件: rev=%d outbox=%d", revision(), outboxCount())
	}

	// 普通路径：写递增 revision 且发带 category 的事件；同 blob 重复写短路。
	const assetPath = "assets/n1/a.png"
	v1, err := svc.PutPath(ctx, pid, assetPath, "file", blobA, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if v1.Version != 1 || revision() != 6 || outboxCount() != 1 {
		t.Fatalf("普通路径应 bump/发事件: version=%d rev=%d outbox=%d", v1.Version, revision(), outboxCount())
	}
	var outbox model.TaskOutbox
	if err := gdb.Where("event_type = ?", "projection.changed").First(&outbox).Error; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(outbox.Payload), `"category": "asset"`) || !strings.Contains(string(outbox.Payload), `"path_updated"`) {
		t.Fatalf("投影事件应带 category/path_updated: %s", string(outbox.Payload))
	}
	if v2, err := svc.PutPath(ctx, pid, assetPath, "file", blobA, 1, 0); err != nil || v2.Version != 1 {
		t.Fatalf("同 blob 重复写应短路: v=%+v err=%v", v2, err)
	}
	if revision() != 6 || outboxCount() != 1 {
		t.Fatalf("短路不应 bump/发事件: rev=%d outbox=%d", revision(), outboxCount())
	}
}

// TestPutPathCreateOnly 守：expectedVersion < 0 只在路径不存在时创建；已存在必须冲突，不能覆盖。
func TestPutPathCreateOnly(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	svc := NewService(gdb)
	now := time.Now()
	const pid = "PBLOBCREATE1"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "blob-create-test", Status: model.CanvasProjectStatusEnabled, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	blobA := strings.Repeat("c", 64)
	blobB := strings.Repeat("d", 64)
	for _, sha := range []string{blobA, blobB} {
		if err := gdb.Create(&model.Blob{Sha256: sha, Size: 1, Mime: "text/plain", CreatedAt: now}).Error; err != nil {
			t.Fatalf("建 blob 失败: %v", err)
		}
	}
	const path = "assets/n1/scene.json"
	v1, err := svc.PutPath(ctx, pid, path, "file", blobA, 1, -1)
	if err != nil || v1.Version != 1 {
		t.Fatalf("首次创建应成功: v=%+v err=%v", v1, err)
	}
	if _, err := svc.PutPath(ctx, pid, path, "file", blobB, 1, -1); !errors.Is(err, errs.CanvasRevisionConflict) && err != errs.CanvasRevisionConflict {
		t.Fatalf("已存在路径 create-only 必须冲突，实际 %v", err)
	}
	if _, err := svc.PutPath(ctx, pid, path, "file", blobA, 1, 1); err != nil {
		t.Fatalf("普通 CAS 版本匹配应可更新: %v", err)
	}
}
