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
	"lingdong-api/internal/service/storageusage"
	"lingdong-api/internal/service/upload"
)

const (
	// canvasMediaPendingDeleteInterval：长期文件待清理登记的兜底节拍。
	// 同步删除失败属于少数路径，十分钟一轮即可在用户无感知的时间内收敛。
	canvasMediaPendingDeleteInterval = 10 * time.Minute
	// canvasMediaPendingDeleteBatch：单批上限，避免长事务与存储请求尖峰。
	canvasMediaPendingDeleteBatch = 500
	// pendingDeleteMaxRunes：失败原因落库长度上限（列宽 255）。
	pendingDeleteMaxRunes = 240
)

// CanvasMediaPendingDeleteJob 反复真删「owner 行已删、存储未清」的长期文件。
//
// 泛化为「长期文件待清理队列」：素材库、顶部对话附件与上传/释放失败补偿都登记到
// `canvas_media_pending_deletes`，本任务统一真删对象与长期文件行，并清掉仍指向它的
// 素材/附件元数据行（半删态或补偿失败留下的残留）。
//
// 幂等：对象删除本身有 Head 复核（`DeleteRefVerified`），重复执行不会误删他人对象；
// 长期文件行已不存在时按 `ErrNotFound` 视为已完成。
type CanvasMediaPendingDeleteJob struct{ last atomic.Int64 }

// NewCanvasMediaPendingDeleteJob 构造待清理回收任务。
func NewCanvasMediaPendingDeleteJob() *CanvasMediaPendingDeleteJob {
	return &CanvasMediaPendingDeleteJob{}
}

// Name 返回任务标识（保持既有任务名以兼容部署与监控）。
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
			// 存储已确认删净：同事务里删掉仍指向它的素材/附件行（半删态或补偿失败留下的）与登记，
			// 并入队用量失效事件（ErrNotFound 路径没有经过 DeleteLongTermForce 的事件入队）。
			if derr := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				if e := tx.Where("longterm_file_id = ?", row.LongTermFileID).
					Delete(&model.CanvasMediaItem{}).Error; e != nil {
					return e
				}
				if e := tx.Where("longterm_file_id = ?", row.LongTermFileID).
					Delete(&model.LlmChatAttachment{}).Error; e != nil {
					return e
				}
				if e := tx.Delete(&model.CanvasMediaPendingDelete{}, "longterm_file_id = ?", row.LongTermFileID).Error; e != nil {
					return e
				}
				return storageusage.EnqueueUsageChanged(tx, row.UserID)
			}); derr != nil {
				logger.L().Warn("长期文件待清理收尾失败",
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
			logger.L().Warn("长期文件待清理登记更新失败",
				zap.String("longterm_file_id", row.LongTermFileID), zap.Error(uerr))
		}
		logger.L().Warn("长期文件待清理重试失败（保留登记）",
			zap.String("longterm_file_id", row.LongTermFileID),
			zap.Int("attempts", row.Attempts+1), zap.Error(err))
	}
	j.last.Store(cleared)
	if cleared > 0 {
		logger.L().Info("长期文件待清理回收完成", zap.Int64("cleared", cleared), zap.Int("scanned", len(rows)))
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
