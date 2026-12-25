package worker

import (
	"context"
	"testing"
	"time"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/ulid"
)

func TestCanvasMediaPendingDeleteJobMeta(t *testing.T) {
	job := NewCanvasMediaPendingDeleteJob()
	if job.Name() != "canvas_media_pending_delete" {
		t.Fatalf("Name=%q", job.Name())
	}
	if job.Interval() != 10*time.Minute {
		t.Fatalf("Interval=%v", job.Interval())
	}
	if job.LastCount() != 0 {
		t.Fatalf("初始 LastCount=%d", job.LastCount())
	}
}

// 长期文件已不存在（到期清理已删）→ 登记清空，指向它的素材行一并回收；
// 长期文件还在但后端不可用 → 保留登记并累计尝试次数，下轮重试。
func TestCanvasMediaPendingDeleteJob(t *testing.T) {
	gdb := mediaOrphanTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// A：长期文件行已不在（对象与行都已被清理），只剩登记与素材行。
	goneID := ulid.New()
	goneItem := &model.CanvasMediaItem{ID: ulid.New(), UserID: 1, Type: "image", Name: "半删",
		LongTermFileID: goneID, Origin: "upload", CreatedAt: now, UpdatedAt: now}
	if err := gdb.Create(goneItem).Error; err != nil {
		t.Fatalf("造素材行失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasMediaPendingDelete{
		LongTermFileID: goneID, UserID: 1, CreatedAt: now,
	}).Error; err != nil {
		t.Fatalf("造登记失败: %v", err)
	}
	// 泛化队列：指向同一已删长期文件的对话附件行也必须一并回收。
	goneAtt := &model.LlmChatAttachment{
		ID: "lca_gone", UserID: 1, Name: "a", Kind: "image", Mime: "image/png", Size: 1,
		LongtermFileID: goneID, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	if err := gdb.Create(goneAtt).Error; err != nil {
		t.Fatalf("造聊天附件失败: %v", err)
	}

	// B：长期文件行还在，但后端已从配置里消失 → 删除必然失败，登记必须保留。
	stuckID := ulid.New()
	if err := gdb.Create(&model.LongTermFile{ID: stuckID, UserID: 1, Filename: "b.png", SafeName: "b.png",
		SizeBytes: 1, ContentType: "image/png", StorageBackend: "missing",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour)}).Error; err != nil {
		t.Fatalf("造长期文件失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasMediaPendingDelete{
		LongTermFileID: stuckID, UserID: 1, CreatedAt: now,
	}).Error; err != nil {
		t.Fatalf("造登记失败: %v", err)
	}

	job := NewCanvasMediaPendingDeleteJob()
	if err := job.Run(ctx); err != nil {
		t.Fatalf("清理执行失败: %v", err)
	}
	if job.LastCount() != 1 {
		t.Fatalf("应只清掉 1 条登记，实际 %d", job.LastCount())
	}

	var n int64
	if err := gdb.Model(&model.CanvasMediaPendingDelete{}).Where("longterm_file_id = ?", goneID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("已完成登记应被删除：n=%d err=%v", n, err)
	}
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", goneItem.ID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("指向已删长期文件的素材行应被回收：n=%d err=%v", n, err)
	}
	if err := gdb.Model(&model.LlmChatAttachment{}).Where("id = ?", goneAtt.ID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("指向已删长期文件的对话附件行应被回收：n=%d err=%v", n, err)
	}

	var stuck model.CanvasMediaPendingDelete
	if err := gdb.Where("longterm_file_id = ?", stuckID).Take(&stuck).Error; err != nil {
		t.Fatalf("失败登记必须保留：%v", err)
	}
	if stuck.Attempts != 1 || stuck.LastError == "" {
		t.Fatalf("失败登记应累计次数并记录原因：%+v", stuck)
	}

	// 幂等：再跑一轮仍只清 0 条（失败那条继续保留）。
	if err := job.Run(ctx); err != nil {
		t.Fatalf("二次清理执行失败: %v", err)
	}
	if job.LastCount() != 0 {
		t.Fatalf("二次清理应清 0 条，实际 %d", job.LastCount())
	}
}
