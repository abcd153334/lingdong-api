package worker

import (
	"context"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

const (
	// canvasMediaOrphanInterval 与 LongTermPurgeJob 同节拍：它先删对象与长期文件行，
	// 本任务随后回收只剩空壳的素材行。
	canvasMediaOrphanInterval = time.Hour
	// canvasMediaOrphanBatch 是单批上限（分批删除，避免长事务）。
	canvasMediaOrphanBatch = 500
)

// CanvasMediaOrphanJob 删除 `longterm_file_id` 在 `longterm_files` 中已不存在的
// `canvas_media_items` 行。
//
// 判定只看「长期文件是否还在」，**不**看是否到期：长期文件仍在但已到期的素材行
// 由 `LongTermPurgeJob` 先删对象与行，本任务随后回收 —— 读路径在此之前已经按 410 处理。
type CanvasMediaOrphanJob struct{ last atomic.Int64 }

// NewCanvasMediaOrphanJob 构造素材库孤儿记录清理任务。
func NewCanvasMediaOrphanJob() *CanvasMediaOrphanJob { return &CanvasMediaOrphanJob{} }

// Name 返回任务标识。
func (*CanvasMediaOrphanJob) Name() string { return "canvas_media_orphan" }

// Interval 返回清理节拍。
func (*CanvasMediaOrphanJob) Interval() time.Duration { return canvasMediaOrphanInterval }

// LastCount 返回上一轮实际删除的记录数（worker.Counted 接口）。
func (j *CanvasMediaOrphanJob) LastCount() int { return int(j.last.Load()) }

// Run 执行一轮清理。
//
// 幂等：每批都重新按谓词取 id，重复执行不会多删。某批删除失败时跳过该批并继续
// （游标已推进，不会死循环），最后把首个错误返回给 Manager 记录。
func (j *CanvasMediaOrphanJob) Run(ctx context.Context) error {
	gdb := db.DB
	if gdb == nil {
		return nil
	}
	var (
		total    int64
		firstErr error
		lastID   string
	)
	for {
		var ids []string
		q := gdb.WithContext(ctx).Model(&model.CanvasMediaItem{}).
			Where("NOT EXISTS (SELECT 1 FROM longterm_files f WHERE f.id = canvas_media_items.longterm_file_id)")
		if lastID != "" {
			q = q.Where("id > ?", lastID)
		}
		if err := q.Order("id ASC").Limit(canvasMediaOrphanBatch).Pluck("id", &ids).Error; err != nil {
			j.last.Store(total)
			return err
		}
		if len(ids) == 0 {
			break
		}
		lastID = ids[len(ids)-1]
		if err := deleteCanvasMediaOrphans(gdb.WithContext(ctx), ids); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		} else {
			total += int64(len(ids))
		}
		if len(ids) < canvasMediaOrphanBatch {
			break
		}
	}
	j.last.Store(total)
	return firstErr
}

// deleteCanvasMediaOrphans 删除素材行（硬删，无墓碑）。
func deleteCanvasMediaOrphans(gdb *gorm.DB, ids []string) error {
	return gdb.Where("id IN ?", ids).Delete(&model.CanvasMediaItem{}).Error
}
