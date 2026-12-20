package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/upload"
)

const (
	// canvasMediaPendingDeleteInterval：素材硬删后的存储清理兜底节拍。
	// 同步删除失败属于少数路径，小时级足够；残留期间用户已不可见该素材。
	canvasMediaPendingDeleteInterval = time.Hour
	// canvasMediaPendingDeleteBatch：单批上限，避免长事务与存储请求尖峰。
	canvasMediaPendingDeleteBatch = 200
	// pendingDeleteMaxRunes：失败原因落库长度上限（列宽 255）。
	pendingDeleteMaxRunes = 240
)

// CanvasMediaPendingDeleteJob 反复真删「素材已删、存储未清」的长期文件。
//
// 与 `CanvasMediaOrphanJob` 的分工：那个回收「长期文件已不在、素材行还在」的空壳行；
// 这个回收「素材行已删、长期文件还在」的对象与行。两者互不重叠。
//
// 幂等：对象删除本身有 Head 复核（`DeleteRefVerified`），重复执行不会误删他人对象；
// 长期文件行已不存在时按 `ErrNotFound` 视为已完成。
type CanvasMediaPendingDeleteJob struct{ last atomic.Int64 }

// NewCanvasMediaPendingDeleteJob 构造待清理回收任务。
func NewCanvasMediaPendingDeleteJob() *CanvasMediaPendingDeleteJob {
	return &CanvasMediaPendingDeleteJob{}
}

// Name 返回任务标识。
func (*CanvasMediaPendingDeleteJob) Name() string { return "canvas_media_pending_delete" }

// Interval 返回清理节拍。
func (*CanvasMediaPendingDeleteJob) Interval() time.Duration { return canvasMediaPendingDeleteInterval }

// LastCount 返回上一轮清掉的登记条数（worker.Counted 接口）。
func (j *CanvasMediaPendingDeleteJob) LastCount() int { return int(j.last.Load()) }

// Run 执行一轮清理：按登记时间从老到新，逐条真删。
func (j *CanvasMediaPendingDeleteJob) Run(ctx context.Context) error {
	gdb := db.DB
	if gdb == nil {
		return nil
	}
	var rows []model.CanvasMediaPendingDelete
	if err := gdb.WithContext(ctx).
		Order("created_at ASC, longterm_file_id ASC").
		Limit(canvasMediaPendingDeleteBatch).
		Find(&rows).Error; err != nil {
		return err
	}
	var cleared int64
	for _, row := range rows {
		err := upload.DeleteLongTermForce(ctx, row.LongTermFileID, upload.Scope{UserID: row.UserID})
		if err == nil || errors.Is(err, upload.ErrNotFound) {
			// 存储已确认删净：同事务里删掉仍指向它的素材行（用户上次删除失败留下的）与登记。
			if derr := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				if e := tx.Where("user_id = ? AND longterm_file_id = ?", row.UserID, row.LongTermFileID).
					Delete(&model.CanvasMediaItem{}).Error; e != nil {
					return e
				}
				return tx.Delete(&model.CanvasMediaPendingDelete{}, "longterm_file_id = ?", row.LongTermFileID).Error
			}); derr != nil {
				logger.L().Warn("素材库待清理收尾失败",
					zap.String("longterm_file_id", row.LongTermFileID), zap.Error(derr))
				continue
			}
			cleared++
			continue
		}
		// 保留登记，下轮重试；只更新观测字段，不放弃。
		if uerr := gdb.WithContext(ctx).Model(&model.CanvasMediaPendingDelete{}).
			Where("longterm_file_id = ?", row.LongTermFileID).
			Updates(map[string]any{
				"attempts":   gorm.Expr("attempts + 1"),
				"last_error": truncateRunes(err.Error(), pendingDeleteMaxRunes),
			}).Error; uerr != nil {
			logger.L().Warn("素材库待清理登记更新失败",
				zap.String("longterm_file_id", row.LongTermFileID), zap.Error(uerr))
		}
		logger.L().Warn("素材库待清理重试失败（保留登记）",
			zap.String("longterm_file_id", row.LongTermFileID),
			zap.Int("attempts", row.Attempts+1), zap.Error(err))
	}
	j.last.Store(cleared)
	if cleared > 0 {
		logger.L().Info("素材库待清理回收完成", zap.Int64("cleared", cleared), zap.Int("scanned", len(rows)))
	}
	return nil
}

// truncateRunes 按字符截断，避免多字节被切半。
func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}
