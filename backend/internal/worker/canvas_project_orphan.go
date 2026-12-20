package worker

import (
	"context"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// canvasProjectOrphanInterval：项目级残留回收节拍。
//
// 为什么是小时级：正常删除已在 removeProjectCascade 里同步完成，这里只兜底
// 「删除时进程崩溃 / 存储不可用 / 旧版本遗留」的残留，不需要秒级时效。
const canvasProjectOrphanInterval = time.Hour

// 单轮上限：批量 SQL 与目录遍历都要限制，避免长事务与磁盘抖动。
const canvasProjectOrphanBatch = 500

// CanvasProjectOrphanJob 回收「项目已不存在」的协作域 DB 行。
type CanvasProjectOrphanJob struct{ last atomic.Int64 }

func NewCanvasProjectOrphanJob() *CanvasProjectOrphanJob { return &CanvasProjectOrphanJob{} }

func (*CanvasProjectOrphanJob) Name() string { return "canvas_project_orphan" }

func (*CanvasProjectOrphanJob) Interval() time.Duration { return canvasProjectOrphanInterval }

func (j *CanvasProjectOrphanJob) LastCount() int { return int(j.last.Load()) }

func (j *CanvasProjectOrphanJob) Run(ctx context.Context) error {
	gdb := db.DB
	if gdb == nil {
		return nil
	}
	var total int64

	// 1. 项目已删除的协作域数据：任务/路径/输出/成员/聊天/文档 Room/同步调用。
	for _, item := range []struct {
		model any
		where string
	}{
		{&model.CanvasTask{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.CanvasTaskBatch{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.WorkspacePath{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.ProjectBlob{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.ProjectOutput{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.TaskOutbox{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.ProjectMember{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.ProjectInvitation{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.ProjectActivity{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.ProjectChatMessage{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.ProjectChatRead{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.DocUpdate{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.DocSnapshot{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.CollabRoom{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.NodeGenerationGuard{}, "project_id NOT IN (SELECT id FROM canvas_projects)"},
		{&model.CanvasCall{}, "project_id <> '' AND project_id NOT IN (SELECT id FROM canvas_projects)"},
	} {
		res := gdb.WithContext(ctx).Where(item.where).Delete(item.model)
		if res.Error != nil {
			return res.Error
		}
		total += res.RowsAffected
	}

	// 2. 任务消息/回调：所属任务已不存在。
	for _, item := range []struct {
		model any
		where string
	}{
		{&model.CanvasTaskMessage{}, "task_id NOT IN (SELECT id FROM canvas_tasks)"},
		{&model.CanvasTaskCall{}, "task_id NOT IN (SELECT id FROM canvas_tasks)"},
	} {
		res := gdb.WithContext(ctx).Where(item.where).Delete(item.model)
		if res.Error != nil {
			return res.Error
		}
		total += res.RowsAffected
	}

	j.last.Store(total)
	if total > 0 {
		logger.L().Info("画布项目残留回收完成", zap.Int64("rows", total))
	}
	return nil
}
