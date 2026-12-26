package worker

import (
	"context"
	"testing"
	"time"

	"lingdong-api/internal/model"
)

func TestStoragePendingDeleteJobMeta(t *testing.T) {
	job := NewStoragePendingDeleteJob()
	if job.Name() != "storage_pending_delete" {
		t.Fatalf("Name=%q", job.Name())
	}
	if job.Interval() != 10*time.Minute {
		t.Fatalf("Interval=%v", job.Interval())
	}
	if job.LastCount() != 0 {
		t.Fatalf("LastCount=%d", job.LastCount())
	}
}

func TestStoragePendingDeleteJobRetainsFailedRows(t *testing.T) {
	gdb := blobJobTestDB(t)
	now := time.Now().UTC()
	rows := []model.StoragePendingDelete{
		{ID: "01KEEP00000000000000000001", Backend: "no-such-backend", Bucket: "b", StorageKey: "works/x/cover/a.png", Reason: "works_delete", CreatedAt: now, UpdatedAt: now},
		{ID: "01CLEAR0000000000000000002", Backend: "s3", Bucket: "b", StorageKey: "", Reason: "empty", CreatedAt: now, UpdatedAt: now},
	}
	if err := gdb.Create(&rows).Error; err != nil {
		t.Fatalf("造数失败: %v", err)
	}
	job := NewStoragePendingDeleteJob()
	if err := job.Run(context.Background()); err != nil {
		t.Fatalf("Run 失败: %v", err)
	}
	var kept model.StoragePendingDelete
	if err := gdb.Where("id = ?", rows[0].ID).First(&kept).Error; err != nil {
		t.Fatalf("失败登记应保留: %v", err)
	}
	if kept.Attempts != 1 || kept.LastError == "" {
		t.Fatalf("失败登记应累计 attempts/last_error: %+v", kept)
	}
	var cleared int64
	if err := gdb.Model(&model.StoragePendingDelete{}).Where("id = ?", rows[1].ID).Count(&cleared).Error; err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if cleared != 0 {
		t.Fatalf("空 key 登记应直接清除，剩余 %d", cleared)
	}
	if job.LastCount() != 1 {
		t.Fatalf("LastCount 应为 1，实际 %d", job.LastCount())
	}
}
