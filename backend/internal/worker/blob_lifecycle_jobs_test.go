package worker

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

const blobJobTestSchema = "ld_test_worker_blob_jobs"

func blobJobTestDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("DROP SCHEMA IF EXISTS " + blobJobTestSchema + " CASCADE").Error; err != nil {
		t.Fatalf("清理 schema 失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA " + blobJobTestSchema).Error; err != nil {
		t.Fatalf("建 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+blobJobTestSchema), silent)
	if err != nil {
		t.Fatalf("打开测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(
		&model.CanvasProject{}, &model.Blob{}, &model.WorkspacePath{},
		&model.ProjectOutput{}, &model.ProjectChatMessage{}, &model.ProjectBlob{}, &model.ProjectUploadPending{},
		&model.LongTermFile{}, &model.LlmChatAttachment{},
		&model.CanvasMediaItem{}, &model.CanvasMediaPendingDelete{}, &model.StoragePendingDelete{}, &model.Icon{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + blobJobTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func TestCanvasBlobGCJobMeta(t *testing.T) {
	job := NewCanvasBlobGCJob()
	if job.Name() != "canvas_blob_gc" {
		t.Fatalf("Name=%q", job.Name())
	}
	if job.Interval() != 10*time.Minute {
		t.Fatalf("Interval=%v", job.Interval())
	}
	if job.LastCount() != 0 {
		t.Fatalf("LastCount=%d", job.LastCount())
	}
}

func TestStorageGCTableOfKeyIncludesAppDefaultMedia(t *testing.T) {
	cases := map[string]string{
		"app-default/packages/20261222/01j8zq7w6y5x4v3t2s1r0q9p8n.zip": "app_default_media",
		"app-default/icons/20261222/01j8zq7w6y5x4v3t2s1r0q9p8n.png":    "app_default_media",
		"blobs/" + strings.Repeat("a", 64):                             "blobs",
	}
	for key, want := range cases {
		if got := tableOfKey(key); got != want {
			t.Fatalf("tableOfKey(%q)=%q，期望 %q", key, got, want)
		}
	}
}

func TestLlmChatAttachmentCleanupJob(t *testing.T) {
	gdb := blobJobTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	aliveFile := &model.LongTermFile{
		ID: "lt_alive", UserID: 1, Filename: "a.png", SafeName: "a.png", SizeBytes: 1,
		ContentType: "image/png", StorageBackend: "none", CreatedAt: now.Add(-time.Hour),
		ExpiresAt: now.Add(24 * time.Hour),
	}
	expiredFile := &model.LongTermFile{
		ID: "lt_expired", UserID: 1, Filename: "b.png", SafeName: "b.png", SizeBytes: 1,
		ContentType: "image/png", StorageBackend: "none", CreatedAt: now.Add(-48 * time.Hour),
		ExpiresAt: now.Add(-time.Hour),
	}
	if err := gdb.Create(aliveFile).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(expiredFile).Error; err != nil {
		t.Fatal(err)
	}
	rows := []model.LlmChatAttachment{
		// 长期文件行存在且未到期：保留。
		{ID: "lca_keep", UserID: 1, Name: "a", Kind: "image", Mime: "image/png", Size: 1,
			LongtermFileID: aliveFile.ID, CreatedAt: now.Add(-time.Hour)},
		// 长期文件已到期：清理元数据行。
		{ID: "lca_expired", UserID: 1, Name: "b", Kind: "audio", Mime: "audio/mpeg", Size: 1,
			LongtermFileID: expiredFile.ID, CreatedAt: now.Add(-48 * time.Hour)},
		// 长期文件行已不存在：清理悬空元数据行。
		{ID: "lca_missing", UserID: 1, Name: "c", Kind: "image", Mime: "image/png", Size: 1,
			LongtermFileID: "lt_gone", CreatedAt: now.Add(-time.Hour)},
	}
	for i := range rows {
		if err := gdb.Create(&rows[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	job := NewLongTermIntegrityJob()
	if err := job.Run(ctx); err != nil {
		t.Fatalf("附件元数据清理失败: %v", err)
	}
	if job.LastCount() != 2 {
		t.Fatalf("应清理 2 行，实际 %d", job.LastCount())
	}
	var left []string
	if err := gdb.Model(&model.LlmChatAttachment{}).Order("id").Pluck("id", &left).Error; err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0] != "lca_keep" {
		t.Fatalf("应只保留 lca_keep，实际 %v", left)
	}
	// 运行任务基本冒烟：无待回收对象时返回 nil 且计数 0。
	gcJob := NewCanvasBlobGCJob()
	if err := gcJob.Run(ctx); err != nil {
		t.Fatalf("blob GC 空表运行失败: %v", err)
	}
	if gcJob.LastCount() != 0 {
		t.Fatalf("空表 LastCount=%d", gcJob.LastCount())
	}
}

func TestTableKeysExistIconsDerivesObjectKey(t *testing.T) {
	gdb := blobJobTestDB(t)
	icon := model.Icon{
		ID: "01ARZ3NDEKTSV4RRFFQ69G5FAV", Ext: "png", MIME: "image/png", Size: 1,
		SHA256: strings.Repeat("a", 64), StorageBackend: "cos", StorageBucket: "b",
		Purpose: "icon", CreatedAt: time.Now().UTC(),
	}
	if err := gdb.Create(&icon).Error; err != nil {
		t.Fatal(err)
	}
	got, err := tableKeysExist(context.Background(), "cos", "b", []string{
		"icons/" + icon.ID + ".png",
		"icons/" + icon.ID + ".jpg",
	})
	if err != nil {
		t.Fatalf("icons 表查询不应因缺少 storage_key 列报错: %v", err)
	}
	if !got["icons/"+icon.ID+".png"] || got["icons/"+icon.ID+".jpg"] {
		t.Fatalf("icons key 匹配结果不符: %+v", got)
	}
}
