package worker

import (
	"context"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/storage"
)

const (
	storagePendingDeleteInterval = 10 * time.Minute
	storagePendingDeleteBatch    = 500
)

// StoragePendingDeleteJob 反复重试 storage_pending_deletes 中的对象删除登记。
//
// 幂等：对象删除经 DeleteRefVerified 复核；确认 Gone 后才删登记行，
// 失败保留并累加 attempts/last_error，不放弃。
type StoragePendingDeleteJob struct{ last atomic.Int64 }

// NewStoragePendingDeleteJob 构造待删登记清理任务。
func NewStoragePendingDeleteJob() *StoragePendingDeleteJob { return &StoragePendingDeleteJob{} }

// Name 返回任务标识。
func (*StoragePendingDeleteJob) Name() string { return "storage_pending_delete" }

// Interval 返回清理节拍。
func (*StoragePendingDeleteJob) Interval() time.Duration { return storagePendingDeleteInterval }

// LastCount 返回上一轮清除的登记数。
func (j *StoragePendingDeleteJob) LastCount() int { return int(j.last.Load()) }

// Run 执行一轮待删登记清理。
func (j *StoragePendingDeleteJob) Run(ctx context.Context) error {
	gdb := db.DB
	if gdb == nil {
		return nil
	}
	var rows []model.StoragePendingDelete
	if err := gdb.WithContext(ctx).
		Order("created_at ASC, id ASC").
		Limit(storagePendingDeleteBatch).
		Find(&rows).Error; err != nil {
		return err
	}
	refs := make([]storage.Ref, len(rows))
	remoteIdx := make([]int, 0, len(rows))
	remoteRefs := make([]storage.Ref, 0, len(rows))
	for i, row := range rows {
		refs[i] = storage.Ref{Backend: row.Backend, Bucket: row.Bucket, Key: row.StorageKey}
		if row.StorageKey != "" {
			remoteIdx = append(remoteIdx, i)
			remoteRefs = append(remoteRefs, refs[i])
		}
	}
	results := storage.DeleteRefsVerified(ctx, remoteRefs)
	byIdx := make(map[int]storage.VerifiedDeleteResult, len(results))
	for k, idx := range remoteIdx {
		byIdx[idx] = results[k]
	}
	var cleared, failed int
	now := time.Now().UTC()
	for i, row := range rows {
		var outcome storage.DeleteOutcome
		var derr error
		if row.StorageKey == "" {
			outcome = storage.DeleteGone
		} else {
			res := byIdx[i]
			outcome, derr = res.Outcome, res.Err
		}
		if outcome == storage.DeleteGone && derr == nil {
			if err := gdb.WithContext(ctx).Where("id = ?", row.ID).Delete(&model.StoragePendingDelete{}).Error; err != nil {
				failed++
				logger.L().Warn("存储待删登记删除失败", zap.String("id", row.ID), zap.Error(err))
				continue
			}
			cleared++
			continue
		}
		failed++
		errText := "unverified"
		if derr != nil {
			errText = derr.Error()
		}
		if uerr := gdb.WithContext(ctx).Model(&model.StoragePendingDelete{}).
			Where("id = ?", row.ID).
			Updates(map[string]any{
				"attempts":   gorm.Expr("attempts + 1"),
				"last_error": truncateRunes(errText, pendingDeleteMaxRunes),
				"updated_at": now,
			}).Error; uerr != nil {
			logger.L().Warn("存储待删登记更新失败", zap.String("id", row.ID), zap.Error(uerr))
		}
	}
	j.last.Store(int64(cleared))
	if failed > 0 {
		logger.L().Warn("存储待清理存在失败，下轮重试",
			zap.Int("cleared", cleared), zap.Int("failed", failed))
	} else if cleared > 0 {
		logger.L().Info("存储待清理完成", zap.Int("cleared", cleared))
	}
	return nil
}
