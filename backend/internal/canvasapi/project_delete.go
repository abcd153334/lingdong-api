package canvasapi

import (
	"context"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	blobsvc "lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// 云端项目删除的**唯一入口**（用户端与管理台共用）。
//
// 顺序固定为「停执行面 → DB 事务（锁项目行、收集 blob、删协作域数据 + 项目行）→ 登记 blob 回收」。
// 对象字节按 sha256 全局共享，事务提交后由统一 Blob GC 判断无全局引用后登记墓碑并异步清理。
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

	var blobIDs []string
	// 2. 同一事务：先锁项目行（与引用写入的 FOR KEY SHARE 互斥），再删所有项目数据。
	err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 项目已不存在也继续幂等清理残留；存在时锁住，阻断并发新引用。
		var locked []string
		if err := tx.Raw(`SELECT id FROM canvas_projects WHERE id = ? FOR UPDATE`, projectID).
			Scan(&locked).Error; err != nil {
			return err
		}
		var paths int64
		if err := tx.Model(&model.WorkspacePath{}).Where("project_id = ?", projectID).Count(&paths).Error; err != nil {
			return err
		}
		res.DeletedFiles = int(paths)
		if err := tx.Raw(`
			SELECT DISTINCT blob_id FROM (
				SELECT blob_id FROM workspace_paths WHERE project_id = ? AND blob_id <> ''
				UNION
				SELECT blob_id FROM project_outputs WHERE project_id = ? AND blob_id <> ''
				UNION
				SELECT blob_id FROM project_blobs WHERE project_id = ?
				UNION
				SELECT a->>'blobId' FROM project_chat_messages m,
					LATERAL jsonb_array_elements(m.attachments) a
				WHERE m.project_id = ?
			) t
			WHERE blob_id ~ '^[0-9a-f]{64}$'`,
			projectID, projectID, projectID, projectID).Scan(&blobIDs).Error; err != nil {
			return err
		}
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
	if len(blobIDs) == 0 {
		return res, nil
	}
	// 3. 项目已删除，允许立即回收（MinAge=0），且只登记本项目收集到的候选；
	// 其他项目 live ref / 近期归属仍保护共享 blob，全局历史孤儿交给周期 Blob GC。
	// 未能在本步登记（如服务错误）的 blob 由周期 Blob GC 兜底，不影响项目删除成功返回。
	claim, claimErr := blobsvc.NewService(db.DB).ClaimUnreferencedBlobs(ctx, blobsvc.ClaimOptions{
		Limit:   len(blobIDs),
		MinAge:  0,
		BlobIDs: blobIDs,
	})
	if claimErr != nil {
		logger.L().Warn("项目删除：登记 blob 回收失败，等待周期回收",
			zap.String("project_id", projectID), zap.Int("candidates", len(blobIDs)), zap.Error(claimErr))
		return res, nil
	}
	res.PendingDeletes = len(claim.BlobIDs)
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
