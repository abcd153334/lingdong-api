package canvasapi

import (
	"context"
	"errors"

	"gorm.io/gorm"

	"lingdong-api/internal/collab/tasks"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

// 非媒体任务 HTTP 入口（agent/previz/ffmpeg/local_model）共用的小工具：
// 按 runId 停止、按任务回调表回填、列出未决调用。

// taskStopByRun 按运行标识停止任务：立即把任务原子迁移到 canceled（排队/运行中一致），
// 再向执行节点投 stop 消息尽力加速中止；不存在/已终态幂等返回 nil。
//
// 不能在运行中只投 stop 消息：若执行节点离线/丢消息，任务仍停在 running，
// 租约过期后会被 ReapExpired 按 Retryable 重新入队，导致用户已取消的任务“复活”再执行。
func taskStopByRun(ctx context.Context, projectID, kind, runID string, actorID uint64) error {
	view, err := taskService().FindByRunID(ctx, projectID, kind, runID)
	if err != nil {
		if errors.Is(err, errs.CanvasTaskNotFound) {
			return nil
		}
		return err
	}
	if view.Status != model.CanvasTaskStatusQueued && view.Status != model.CanvasTaskStatusRunning {
		return nil
	}
	wasRunning := view.Status == model.CanvasTaskStatusRunning
	if _, err := taskService().Cancel(ctx, projectID, view.ID, actorID); err != nil &&
		!errors.Is(err, errs.CanvasTaskNotFound) {
		return err
	}
	// 取消后立刻补写取消终态事件（幂等）；执行节点迟到事件不会再改变终态。
	_ = ensureRunStreamTerminal(ctx, view.ID)
	if wasRunning {
		// best-effort：任务已 canceled，stop 消息只是让执行节点更快收尾；即使投递失败，
		// 执行节点下一次心跳/消息轮询也会收到 canceled 并中止。
		_ = tasks.EnqueueTaskMessage(ctx, db.DB, view.ID, runID, "stop", []byte(`{}`), 0)
	}
	return nil
}

type taskReplyOutcome int

const (
	taskReplyNotFound taskReplyOutcome = iota
	taskReplyHandled
	taskReplyDuplicate
	taskReplyExpired
	taskReplyFinished
)

// replyTaskCall 按统一任务内核的回调表（canvas_task_calls）处理一次回填。
//
// 未登记的回调返回 taskReplyNotFound。
func replyTaskCall(ctx context.Context, projectID, taskKind, kind, callID string, body []byte) (taskReplyOutcome, error) {
	row, err := tasks.LookupTaskCall(ctx, db.DB, callID)
	if err != nil {
		if errors.Is(err, tasks.ErrTaskCallExpired) {
			return taskReplyExpired, nil
		}
		return taskReplyNotFound, err
	}
	if row == nil {
		return taskReplyNotFound, nil
	}
	var task model.CanvasTask
	if err := db.DB.WithContext(ctx).
		Where("id = ? AND project_id = ? AND kind = ?", row.TaskID, projectID, taskKind).
		First(&task).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return taskReplyNotFound, nil
		}
		return taskReplyNotFound, err
	}
	if task.Status != model.CanvasTaskStatusQueued && task.Status != model.CanvasTaskStatusRunning {
		return taskReplyFinished, nil
	}
	duplicated, dupErr := tasks.HasTaskReplyMessage(ctx, db.DB, task.ID, kind, callID)
	if dupErr != nil {
		return taskReplyNotFound, dupErr
	}
	if duplicated {
		return taskReplyDuplicate, nil
	}
	if err := tasks.EnqueueTaskMessage(ctx, db.DB, task.ID, row.RunID, kind, body, 0); err != nil {
		return taskReplyNotFound, err
	}
	// 标记失败只影响「重连补齐」是否会多显示一次已回答的回调；消息已入队，不回滚。
	_ = tasks.MarkTaskCallReplied(ctx, db.DB, callID)
	return taskReplyHandled, nil
}

// pendingTaskCallsFor 列出项目内指定任务类型的未决回调。
func pendingTaskCallsFor(ctx context.Context, projectID, taskKind string) ([]tasks.TaskPendingCall, error) {
	rows, err := tasks.PendingTaskCalls(ctx, db.DB, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]tasks.TaskPendingCall, 0, len(rows))
	for _, row := range rows {
		if row.TaskKind == taskKind {
			out = append(out, row)
		}
	}
	return out, nil
}
