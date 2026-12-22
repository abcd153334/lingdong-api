package canvasapi

import (
	"context"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
)

// activeAgentTaskStatuses 是助手运行活跃态的唯一状态集合（与两条部分唯一索引条件一致）。
var activeAgentTaskStatuses = []string{model.CanvasTaskStatusQueued, model.CanvasTaskStatusRunning}

// findActiveAgentRun 按会话文件查询活跃助手任务；不存在返回 (nil, nil)。
// 该查询是 agent.go 创建前检查、rejectIfSessionRunning 与 state 接口的共同真相源。
func findActiveAgentRun(ctx context.Context, projectID, sessionFile string) (*model.CanvasTask, error) {
	var task model.CanvasTask
	err := db.DB.WithContext(ctx).
		Where("kind = ? AND project_id = ? AND params->>'sessionFile' = ? AND status IN ?",
			model.CanvasTaskKindAgentRun, projectID, strings.TrimSpace(sessionFile), activeAgentTaskStatuses).
		Order("created_at DESC, id DESC").First(&task).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &task, nil
}

// findActiveAgentRunByRunID 按 runId 查询同项目活跃助手任务；不存在返回 (nil, nil)。
func findActiveAgentRunByRunID(ctx context.Context, projectID, runID string) (*model.CanvasTask, error) {
	var task model.CanvasTask
	err := db.DB.WithContext(ctx).
		Where("kind = ? AND project_id = ? AND params->>'runId' = ? AND status IN ?",
			model.CanvasTaskKindAgentRun, projectID, strings.TrimSpace(runID), activeAgentTaskStatuses).
		Order("created_at DESC, id DESC").First(&task).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &task, nil
}

// agentConversationState GET /projects/:pid/agent/conversations/:file/state
//
// 跨实例权威活跃态：直接查 canvas_tasks，不依赖会话文件所在 worker 进程的 activeRuns，
// 不调用 worker，也不解析会话内容。客户端以该接口判断当前是否 running。
func agentConversationState(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	file := fileParamOf(c)
	if file == "" {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	task, err := findActiveAgentRun(c.Request.Context(), acc.Project.ID, file)
	if err != nil {
		failAgentInternal(c, "state_query", "", file, err)
		return
	}
	if task == nil {
		response.OK(c, gin.H{"active": false})
		return
	}
	// 唯一索引上线后不应出现多条；若仍出现，记录告警并返回最新一条（查询已按时间倒序）。
	rows, listErr := activeAgentRunCount(c.Request.Context(), acc.Project.ID, file)
	if listErr == nil && rows > 1 {
		logger.L().Warn("会话存在多条活跃助手任务（唯一索引生效前的历史数据）",
			zap.String("projectId", acc.Project.ID), zap.String("sessionFile", file), zap.Int64("count", rows))
	}
	startedAt := task.CreatedAt
	if task.StartedAt != nil {
		startedAt = *task.StartedAt
	}
	response.OK(c, gin.H{
		"active":    true,
		"runId":     taskRunID(task),
		"status":    task.Status,
		"createdBy": task.CreatedBy,
		"startedAt": startedAt.UTC().Format("2006-01-02T15:04:05.000Z07:00"),
	})
}

func activeAgentRunCount(ctx context.Context, projectID, sessionFile string) (int64, error) {
	var count int64
	err := db.DB.WithContext(ctx).Model(&model.CanvasTask{}).
		Where("kind = ? AND project_id = ? AND params->>'sessionFile' = ? AND status IN ?",
			model.CanvasTaskKindAgentRun, projectID, strings.TrimSpace(sessionFile), activeAgentTaskStatuses).
		Count(&count).Error
	return count, err
}