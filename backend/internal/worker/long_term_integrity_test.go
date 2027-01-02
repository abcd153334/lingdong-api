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

const mediaOrphanTestSchema = "ld_test_worker_media"

// mediaOrphanTestDB 建独立 schema 并迁移长期文件/素材/对话附件相关表（未设置 LD_TEST_DSN 则跳过）。
func mediaOrphanTestDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + mediaOrphanTestSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+mediaOrphanTestSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.LongTermFile{}, &model.CanvasMediaItem{},
		&model.CanvasMediaPendingDelete{}, &model.LlmChatAttachment{}, &model.TaskOutbox{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + mediaOrphanTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func TestLongTermIntegrityJobMeta(t *testing.T) {
	job := NewLongTermIntegrityJob()
	if job.Name() != "long_term_integrity" {
		t.Fatalf("Name=%q", job.Name())
	}
	if job.Interval() != time.Hour {
		t.Fatalf("Interval=%v", job.Interval())
	}
	if job.LastCount() != 0 {
		t.Fatalf("初始 LastCount=%d", job.LastCount())
	}
}

func TestLongTermIntegrityJobCleansOrphansAndRegistersPending(t *testing.T) {
	gdb := mediaOrphanTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	old := now.Add(-2 * time.Hour)

	lt := func(id, origin string, created time.Time, exp time.Time) *model.LongTermFile {
		return &model.LongTermFile{
			ID: id, UserID: 1, Filename: id + ".png", SafeName: id + ".png",
			SizeBytes: 1, ContentType: "image/png", StorageBackend: "none",
			Origin: origin, CreatedAt: created, ExpiresAt: exp,
		}
	}
	for _, row := range []*model.LongTermFile{
		lt("lt_ml_owner", model.LongTermOriginMediaLibrary, old, now.Add(time.Hour)),
		lt("lt_ml_orphan", model.LongTermOriginMediaLibrary, old, now.Add(time.Hour)),
		lt("lt_ml_recent", model.LongTermOriginMediaLibrary, now.Add(-10*time.Minute), now.Add(time.Hour)),
		lt("lt_chat_orphan", model.LongTermOriginChatAttachment, old, now.Add(time.Hour)),
		lt("lt_chat_alive", model.LongTermOriginChatAttachment, old, now.Add(time.Hour)),
		lt("lt_chat_expired", model.LongTermOriginChatAttachment, now.Add(-10*time.Minute), now.Add(-time.Hour)),
		lt("lt_openapi_old", model.LongTermOriginOpenAPI, old, now.Add(time.Hour)),
	} {
		if err := gdb.Create(row).Error; err != nil {
			t.Fatalf("造长期文件失败: %v", err)
		}
	}

	items := []*model.CanvasMediaItem{
		// owner 无文件 → 清理。
		{ID: "mi_orphan", UserID: 1, Type: "image", Name: "孤儿", LongTermFileID: "lt_missing", Origin: "upload", CreatedAt: old, UpdatedAt: old},
		// 文件在 → 保留。
		{ID: "mi_keep", UserID: 1, Type: "image", Name: "在存", LongTermFileID: "lt_ml_owner", Origin: "upload", CreatedAt: old, UpdatedAt: old},
	}
	for _, row := range items {
		if err := gdb.Create(row).Error; err != nil {
			t.Fatalf("造素材行失败: %v", err)
		}
	}

	atts := []*model.LlmChatAttachment{
		{ID: "lca_keep", UserID: 1, Name: "keep", Kind: "image", Mime: "image/png", Size: 1,
			LongtermFileID: "lt_chat_alive", CreatedAt: old},
		{ID: "lca_expired", UserID: 1, Name: "exp", Kind: "image", Mime: "image/png", Size: 1,
			LongtermFileID: "lt_chat_expired", CreatedAt: old},
		{ID: "lca_missing", UserID: 1, Name: "miss", Kind: "image", Mime: "image/png", Size: 1,
			LongtermFileID: "lt_gone", CreatedAt: old},
	}
	for _, row := range atts {
		if err := gdb.Create(row).Error; err != nil {
			t.Fatalf("造聊天附件失败: %v", err)
		}
	}

	job := NewLongTermIntegrityJob()
	if err := job.Run(ctx); err != nil {
		t.Fatalf("完整性对账失败: %v", err)
	}

	// 1) owner 无文件的行被清理。
	var n int64
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", "mi_orphan").Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("孤儿素材行应被删除：n=%d err=%v", n, err)
	}
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", "mi_keep").Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("在存素材行不应被删：n=%d err=%v", n, err)
	}
	var left []string
	if err := gdb.Model(&model.LlmChatAttachment{}).Order("id").Pluck("id", &left).Error; err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || left[0] != "lca_keep" {
		t.Fatalf("到期/缺文件的附件应被清理，实际保留 %v", left)
	}

	// 2) 宽限期外无 owner 的素材库/对话附件长期文件登记待清理；宽限期内/开放接口不登记。
	var pending []string
	if err := gdb.Model(&model.CanvasMediaPendingDelete{}).Order("longterm_file_id").
		Pluck("longterm_file_id", &pending).Error; err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("应仅登记 2 条宽限期外孤儿，实际 %v", pending)
	}
	got := map[string]bool{pending[0]: true, pending[1]: true}
	if !got["lt_ml_orphan"] || !got["lt_chat_orphan"] {
		t.Fatalf("登记集合不正确: %v", pending)
	}
	if got["lt_ml_recent"] || got["lt_openapi_old"] {
		t.Fatalf("宽限期内/开放接口文件不应登记: %v", pending)
	}

	// 幂等：再跑一轮无新增无删除。
	if err := job.Run(ctx); err != nil {
		t.Fatalf("二次完整性对账失败: %v", err)
	}
	if job.LastCount() != 0 {
		t.Fatalf("二次对账应无变更，实际 LastCount=%d", job.LastCount())
	}
}
