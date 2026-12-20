package canvasapi

import (
	"context"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// 云端项目删除的**唯一入口**（用户端与管理台共用）。
//
// 顺序固定为「停执行面 → DB 事务（协作域数据 + 项目行）」。
type projectDeleteResult struct {
	FreedBytes     int64 `json:"freedBytes"`
	DeletedFiles   int   `json:"deletedFiles"`
	PendingDeletes int   `json:"pendingDeletes"`
}

// removeProjectCascade 级联硬删一个云端项目（幂等）。
func removeProjectCascade(ctx context.Context, projectID string) (projectDeleteResult, error) {
	var res projectDeleteResult

	// 1. 停执行面：否则任务在删除后完成会重新写回路径/产物。
	cancelProjectExecution(ctx, projectID)

	// 2. 同一事务：硬删所有项目数据。
	err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var paths int64
		if err := tx.Model(&model.WorkspacePath{}).Where("project_id = ?", projectID).Count(&paths).Error; err != nil {
			return err
		}
		res.DeletedFiles = int(paths)
		// 协作域：成员/邀请/聊天/文档 Room/任务/路径/输出/调用。
		for _, row := range []any{
			&model.ProjectMember{}, &model.ProjectInvitation{}, &model.ProjectActivity{},
			&model.ProjectChatMessage{}, &model.ProjectChatRead{}, &model.DocUpdate{},
			&model.DocSnapshot{}, &model.CollabRoom{}, &model.NodeGenerationGuard{},
			&model.CanvasTaskBatch{}, &model.CanvasTask{}, &model.WorkspacePath{},
			&model.ProjectBlob{}, &model.ProjectOutput{}, &model.TaskOutbox{}, &model.CanvasCall{},
		} {
			if err := tx.Where("project_id = ?", projectID).Delete(row).Error; err != nil {
				return err
			}
		}
		return tx.Where("id = ?", projectID).Delete(&model.CanvasProject{}).Error
	})
	if err != nil {
		return res, err
	}
	return res, nil
}

// cancelProjectExecution 取消排队/执行中的任务，并让未决调用立即失败。
func cancelProjectExecution(ctx context.Context, projectID string) {
	now := time.Now()
	if err := db.DB.WithContext(ctx).Model(&model.CanvasTask{}).
		Where("project_id = ? AND status IN ?", projectID,
			[]string{model.CanvasTaskStatusQueued, model.CanvasTaskStatusRunning}).
		Updates(map[string]any{
			"status":      model.CanvasTaskStatusCanceled,
			"finished_at": now,
			"worker_id":   "",
		}).Error; err != nil {
		logger.L().Warn("项目删除：取消任务失败", zap.String("project_id", projectID), zap.Error(err))
	}
	if err := db.DB.WithContext(ctx).Model(&model.CanvasCall{}).
		Where("project_id = ? AND status = ?", projectID, model.CanvasCallPending).
		Updates(map[string]any{
			"status":     model.CanvasCallFailed,
			"error_code": "canvas_project_deleted",
		}).Error; err != nil {
		logger.L().Warn("项目删除：关闭未决调用失败", zap.String("project_id", projectID), zap.Error(err))
	}
}
