package worker

import (
	"context"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// 画布执行面维护节拍：清理过期的同步调用（canvas_calls）与离线执行节点。
const (
	canvasJobReaperInterval = 30 * time.Second
	canvasWorkerOfflineTTL  = 30 * time.Second
)

// CanvasJobReaperJob 回收过期同步调用与离线执行节点。
type CanvasJobReaperJob struct{}

func NewCanvasJobReaperJob() *CanvasJobReaperJob { return &CanvasJobReaperJob{} }

func (*CanvasJobReaperJob) Name() string { return "canvas_job_reaper" }

func (*CanvasJobReaperJob) Interval() time.Duration { return canvasJobReaperInterval }

func (*CanvasJobReaperJob) Run(ctx context.Context) error {
	gdb := db.DB
	if gdb == nil {
		return nil
	}
	if err := gdb.WithContext(ctx).Model(&model.CanvasCall{}).
		Where("status = ? AND expires_at < now()", model.CanvasCallPending).
		Updates(map[string]any{"status": model.CanvasCallFailed, "error_code": "call_expired"}).Error; err != nil {
		logger.L().Warn("画布同步调用过期清理失败（下次重试）", zap.Error(err))
	}
	cutoff := time.Now().Add(-canvasWorkerOfflineTTL)
	// 目标实例离线后清空定向，让其余 agent 实例可以接走只读/会话操作。
	if err := gdb.WithContext(ctx).Model(&model.CanvasCall{}).
		Where("status = ? AND target_worker <> '' AND target_worker NOT IN (SELECT id FROM canvas_worker_instances WHERE last_seen > ?)",
			model.CanvasCallPending, cutoff).
		Update("target_worker", "").Error; err != nil {
		logger.L().Warn("画布调用定向清理失败（下次重试）", zap.Error(err))
	}
	if err := gdb.WithContext(ctx).Where("last_seen < ?", cutoff).Delete(&model.CanvasWorkerInstance{}).Error; err != nil {
		logger.L().Warn("画布执行节点离线清理失败（下次重试）", zap.Error(err))
	}
	return nil
}
