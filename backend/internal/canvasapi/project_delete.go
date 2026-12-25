package canvasapi

import (
	"context"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	blobsvc "lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/collab/projectcleanup"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/storageusage"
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
	var ownerID uint64
	// 2. 同一事务：先锁项目行（与引用写入的 FOR KEY SHARE 互斥），再删所有项目数据。
	err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 项目已不存在也继续幂等清理残留；存在时锁住，阻断并发新引用。
		var locked []struct {
			ID          string `gorm:"column:id"`
			CoverBlobID string `gorm:"column:cover_blob_id"`
		}
		if err := tx.Raw(`SELECT id, cover_blob_id FROM canvas_projects WHERE id = ? FOR UPDATE`, projectID).
			Scan(&locked).Error; err != nil {
			return err
		}
		// owner 必须在删 project_members 之前读取（删完就查不到了，用量事件会丢）。
		var oerr error
		ownerID, oerr = projectOwnerIDTx(tx, projectID)
		if oerr != nil {
			return oerr
		}
		var paths int64
		if err := tx.Model(&model.WorkspacePath{}).Where("project_id = ?", projectID).Count(&paths).Error; err != nil {
			return err
		}
		res.DeletedFiles = int(paths)
		// 任务消息/回调按 task_id 归属，必须先收集 taskIDs 再删任务。
		var taskIDs []string
		if err := tx.Model(&model.CanvasTask{}).Where("project_id = ?", projectID).
			Pluck("id", &taskIDs).Error; err != nil {
			return err
		}
		if len(taskIDs) > 0 {
			if err := tx.Where("task_id IN ?", taskIDs).Delete(&model.CanvasTaskMessage{}).Error; err != nil {
				return err
			}
			if err := tx.Where("task_id IN ?", taskIDs).Delete(&model.CanvasTaskCall{}).Error; err != nil {
				return err
			}
		}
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
				UNION
				SELECT cover_blob_id FROM canvas_projects WHERE id = ? AND cover_blob_id <> ''
			) t
			WHERE blob_id ~ '^[0-9a-f]{64}$'`,
			projectID, projectID, projectID, projectID, projectID).Scan(&blobIDs).Error; err != nil {
			return err
		}
		// 协作域：成员/邀请/聊天/文档 Room/任务/路径/输出/运行事件/调用（与孤儿回收共用同一清单）。
		if err := projectcleanup.DeleteByProjectTx(tx, projectID); err != nil {
			return err
		}
		if err := tx.Where("id = ?", projectID).Delete(&model.CanvasProject{}).Error; err != nil {
			return err
		}
		if ownerID > 0 {
			// project_id 为空：用户级事件，不能带已删项目号（否则会被项目孤儿清理误删）。
			return storageusage.EnqueueUsageChanged(tx, ownerID)
		}
		return nil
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
	res.FreedBytes = claim.Bytes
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
