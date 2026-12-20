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
	"lingdong-api/internal/pkg/ulid"
)

const mediaOrphanTestSchema = "ld_test_worker_media"

// mediaOrphanTestDB 建独立 schema 并迁移素材库相关表（未设置 LD_TEST_DSN 则跳过）。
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
		&model.CanvasMediaPendingDelete{}); err != nil {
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

func TestCanvasMediaOrphanJobMeta(t *testing.T) {
	job := NewCanvasMediaOrphanJob()
	if job.Name() != "canvas_media_orphan" {
		t.Fatalf("Name=%q", job.Name())
	}
	if job.Interval() != time.Hour {
		t.Fatalf("Interval=%v", job.Interval())
	}
	if job.LastCount() != 0 {
		t.Fatalf("初始 LastCount=%d", job.LastCount())
	}
}

// 只回收「长期文件已不存在」的素材行；长期文件仍在但已到期的行必须留着等 LongTermPurgeJob。
func TestCanvasMediaOrphanJob(t *testing.T) {
	gdb := mediaOrphanTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()

	alive := &model.LongTermFile{ID: ulid.New(), UserID: 1, Filename: "a.png", SafeName: "a.png",
		SizeBytes: 1, ContentType: "image/png", StorageBackend: "none", CreatedAt: now,
		ExpiresAt: now.Add(time.Hour)}
	expired := &model.LongTermFile{ID: ulid.New(), UserID: 1, Filename: "b.png", SafeName: "b.png",
		SizeBytes: 1, ContentType: "image/png", StorageBackend: "none", CreatedAt: now,
		ExpiresAt: now.Add(-time.Hour)}
	if err := gdb.Create(alive).Error; err != nil {
		t.Fatalf("造长期文件失败: %v", err)
	}
	if err := gdb.Create(expired).Error; err != nil {
		t.Fatalf("造长期文件失败: %v", err)
	}

	keep := &model.CanvasMediaItem{ID: ulid.New(), UserID: 1, Type: "image", Name: "在存",
		LongTermFileID: alive.ID, Origin: "upload", CreatedAt: now, UpdatedAt: now}
	keepExpired := &model.CanvasMediaItem{ID: ulid.New(), UserID: 1, Type: "image", Name: "已到期",
		LongTermFileID: expired.ID, Origin: "upload", CreatedAt: now, UpdatedAt: now}
	orphan := &model.CanvasMediaItem{ID: ulid.New(), UserID: 1, Type: "image", Name: "孤儿",
		LongTermFileID: ulid.New(), Origin: "upload", CreatedAt: now, UpdatedAt: now}
	for _, row := range []*model.CanvasMediaItem{keep, keepExpired, orphan} {
		if err := gdb.Create(row).Error; err != nil {
			t.Fatalf("造素材行失败: %v", err)
		}
	}
	job := NewCanvasMediaOrphanJob()
	if err := job.Run(ctx); err != nil {
		t.Fatalf("清理执行失败: %v", err)
	}
	if job.LastCount() != 1 {
		t.Fatalf("应只删 1 条孤儿，实际 %d", job.LastCount())
	}

	var n int64
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", orphan.ID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("孤儿素材行应被删除：n=%d err=%v", n, err)
	}
	for _, row := range []*model.CanvasMediaItem{keep, keepExpired} {
		if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", row.ID).Count(&n).Error; err != nil || n != 1 {
			t.Fatalf("素材 %s 不应被删：n=%d err=%v", row.Name, n, err)
		}
	}

	// 幂等：再跑一轮什么都不删。
	if err := job.Run(ctx); err != nil {
		t.Fatalf("二次清理执行失败: %v", err)
	}
	if job.LastCount() != 0 {
		t.Fatalf("二次清理应删 0 条，实际 %d", job.LastCount())
	}
}
