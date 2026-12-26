package service

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/internal/model"
)

const worksPendingTestSchema = "ld_test_service_works_pending"

func TestHardDeleteWorkQueuesPendingDelete(t *testing.T) {
	dsn := os.Getenv("LD_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("DROP SCHEMA IF EXISTS " + worksPendingTestSchema + " CASCADE").Error; err != nil {
		t.Fatalf("清理 schema 失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA " + worksPendingTestSchema).Error; err != nil {
		t.Fatalf("建 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+worksPendingTestSchema), silent)
	if err != nil {
		t.Fatalf("打开测试 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + worksPendingTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := gdb.AutoMigrate(&dm.Work{}, &dm.WorkAsset{}, &dm.WorkUploadSession{}, &dm.WorkUploadChunk{}, &model.StoragePendingDelete{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	now := time.Now().UTC()
	work := &dm.Work{ID: "01TESTWORK0000000000000001", AppID: 1, UserID: 2, Title: "t", Status: dm.WorkStatusDraft, CreatedAt: now, UpdatedAt: now}
	if err := gdb.Create(work).Error; err != nil {
		t.Fatalf("建作品失败: %v", err)
	}
	asset := &dm.WorkAsset{ID: "01TESTASSET000000000000001", WorkID: work.ID, Kind: dm.WorkAssetCover, StorageBackend: "no-such-backend", StorageBucket: "b", StorageKey: "works/01TESTWORK0000000000000001/cover/01TESTASSET000000000000001.png", SizeBytes: 1, CreatedAt: now}
	if err := gdb.Create(asset).Error; err != nil {
		t.Fatalf("建资产失败: %v", err)
	}
	if err := hardDeleteWork(context.Background(), gdb, work); err != nil {
		t.Fatalf("hardDeleteWork 失败: %v", err)
	}
	var works, assets, pending int64
	_ = gdb.Model(&dm.Work{}).Where("id = ?", work.ID).Count(&works).Error
	_ = gdb.Model(&dm.WorkAsset{}).Where("work_id = ?", work.ID).Count(&assets).Error
	_ = gdb.Model(&model.StoragePendingDelete{}).Where("storage_key = ?", asset.StorageKey).Count(&pending).Error
	if works != 0 || assets != 0 {
		t.Fatalf("业务行应已删除: works=%d assets=%d", works, assets)
	}
	if pending != 1 {
		t.Fatalf("对象删除失败应留下持久待删登记: pending=%d", pending)
	}
	var row model.StoragePendingDelete
	if err := gdb.Where("storage_key = ?", asset.StorageKey).First(&row).Error; err != nil {
		t.Fatalf("读取登记失败: %v", err)
	}
	if row.Reason != "works_delete" || row.Attempts != 1 || row.LastError == "" {
		t.Fatalf("待删登记字段异常: %+v", row)
	}
}
