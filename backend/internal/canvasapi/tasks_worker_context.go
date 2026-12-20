package canvasapi

import (
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/tasks"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// 统一任务内核（canvas_tasks）下非媒体任务的执行上下文与 Kiln 子任务端点。
//
// 上下文编译逻辑复用 agent_context.go / previz_context.go，
// run token 钉在任务上（RunClaims.TaskID），数据来源是 canvas_tasks。

const (
	// 标准档配额：每用户同时 2 个、每项目同时 1 个 Kiln 任务。
	kilnMaxPerUser    = 2
	kilnMaxPerProject = 1
	// 轮询节奏提示：previz 侧据此等待，避免空转。
	kilnPollHintMs = 200
	// 工具参数上限与共享 Kiln 工具一致（256 KiB）。
	kilnArgsMaxBytes = 256 << 10
)

// workerContextJob 是上下文编译用的作业视图（任务主键走 TaskID 令牌，ID 固定为 0）。
type workerContextJob struct {
	ID uint64
	// UserID 是计费/sessionkey 主体（payer）；ActorUserID 是操作成员（审计/设置/配额）。
	UserID      uint64
	ActorUserID uint64
	ProjectID   string
	RunID       string
	SessionFile string
	NodeID      string
	Payload     model.JSON
}

// taskAsJob 把任务投影成上下文编译用的作业视图。
func taskAsJob(task *model.CanvasTask) *workerContextJob {
	runID := taskRunID(task)
	sessionFile := ""
	if len(task.Params) > 0 {
		var params struct {
			SessionFile string `json:"sessionFile"`
		}
		if json.Unmarshal(task.Params, &params) == nil {
			sessionFile = strings.TrimSpace(params.SessionFile)
		}
	}
	actorID := task.CreatedBy
	if actorID == 0 {
		actorID = task.PayerUserID
	}
	return &workerContextJob{
		UserID:      task.PayerUserID,
		ActorUserID: actorID,
		ProjectID:   task.ProjectID,
		RunID:       runID,
		SessionFile: sessionFile,
		NodeID:      task.NodeID,
		Payload:     task.Params,
	}
}

// workerTaskContext POST /worker/tasks/:id/context
func workerTaskContext(c *gin.Context) {
	var in struct {
		WorkerID string `json:"workerId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	task, ok := loadWorkerTaskOwned(c, in.WorkerID)
	if !ok {
		return
	}
	job := taskAsJob(task)
	switch task.Kind {
	case model.CanvasTaskKindAgentRun:
		writeAgentContext(c, job, task.ID)
	case model.CanvasTaskKindPrevizRun:
		workerPrevizContext(c, job, task.ID)
	case model.CanvasTaskKindKiln:
		workerKilnContext(c, job, task.ID)
	default:
		response.FailDef(c, errs.Forbidden)
	}
}

// workerTaskKilnCreate POST /worker/tasks/:id/kiln/jobs —— previz 任务派生 Kiln 子任务。
func workerTaskKilnCreate(c *gin.Context) {
	parentID := strings.TrimSpace(c.Param("id"))
	var in struct {
		WorkerID string          `json:"workerId"`
		Op       string          `json:"op"`
		Args     json.RawMessage `json:"args"`
	}
	if !jsonBody(c, &in) {
		return
	}
	if parentID == "" || strings.TrimSpace(in.WorkerID) == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var parent model.CanvasTask
	if err := db.DB.Where("id = ?", parentID).First(&parent).Error; err != nil {
		response.FailDef(c, errs.CanvasTaskNotFound)
		return
	}
	if parent.WorkerID != strings.TrimSpace(in.WorkerID) || parent.Status != model.CanvasTaskStatusRunning {
		response.FailDef(c, errs.Forbidden)
		return
	}
	if parent.Kind != model.CanvasTaskKindPrevizRun {
		response.FailDef(c, errs.Forbidden)
		return
	}
	op := strings.TrimSpace(in.Op)
	if op == "" || len(op) > 64 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if len(in.Args) > kilnArgsMaxBytes {
		response.FailDef(c, errs.RequestTooLarge)
		return
	}
	ctx := c.Request.Context()
	active := []string{model.CanvasTaskStatusQueued, model.CanvasTaskStatusRunning}
	var userActive int64
	if err := db.DB.WithContext(ctx).Model(&model.CanvasTask{}).
		Where("kind = ? AND created_by = ? AND status IN ?", model.CanvasTaskKindKiln, parent.CreatedBy, active).
		Count(&userActive).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if userActive >= kilnMaxPerUser {
		c.Header("Retry-After", "2")
		response.FailDef(c, errs.RateLimited)
		return
	}
	var projectActive int64
	if err := db.DB.WithContext(ctx).Model(&model.CanvasTask{}).
		Where("kind = ? AND project_id = ? AND status IN ?", model.CanvasTaskKindKiln, parent.ProjectID, active).
		Count(&projectActive).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if projectActive >= kilnMaxPerProject {
		c.Header("Retry-After", "2")
		response.FailDef(c, errs.RateLimited)
		return
	}
	params := map[string]any{
		"op": op, "parentTaskId": parent.ID, "nodeId": parent.NodeID, "runId": taskRunID(&parent),
	}
	if len(in.Args) > 0 {
		var args any
		if json.Unmarshal(in.Args, &args) == nil {
			params["args"] = args
		}
	}
	view, err := taskService().CreateSystemTask(ctx, parent.ProjectID, parent.CreatedBy, parent.PayerUserID, tasks.CreateTaskInput{
		CanvasID: parent.CanvasID, NodeID: parent.NodeID, Kind: model.CanvasTaskKindKiln, Params: params,
	})
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"jobId": view.ID, "pollMs": kilnPollHintMs})
}

// loadTaskKilnChild 校验 Kiln 子任务归属（父任务由该 worker 持有且运行中，子任务 parentTaskId 指向父任务）。
func loadTaskKilnChild(c *gin.Context, workerID string) (*model.CanvasTask, *model.CanvasTask, bool) {
	parentID := strings.TrimSpace(c.Param("id"))
	childID := strings.TrimSpace(c.Param("kid"))
	workerID = strings.TrimSpace(workerID)
	if parentID == "" || childID == "" || workerID == "" {
		response.FailDef(c, errs.InvalidParam)
		return nil, nil, false
	}
	var parent model.CanvasTask
	if err := db.DB.Where("id = ?", parentID).First(&parent).Error; err != nil {
		response.FailDef(c, errs.CanvasTaskNotFound)
		return nil, nil, false
	}
	if parent.WorkerID != workerID || parent.Status != model.CanvasTaskStatusRunning || parent.Kind != model.CanvasTaskKindPrevizRun {
		response.FailDef(c, errs.Forbidden)
		return nil, nil, false
	}
	var child model.CanvasTask
	if err := db.DB.Where("id = ?", childID).First(&child).Error; err != nil {
		response.FailDef(c, errs.CanvasTaskNotFound)
		return nil, nil, false
	}
	var params struct {
		ParentTaskID string `json:"parentTaskId"`
	}
	_ = json.Unmarshal(child.Params, &params)
	if child.Kind != model.CanvasTaskKindKiln || params.ParentTaskID != parent.ID {
		response.FailDef(c, errs.Forbidden)
		return nil, nil, false
	}
	return &parent, &child, true
}

// workerTaskKilnPoll POST /worker/tasks/:id/kiln/jobs/:kid/poll
func workerTaskKilnPoll(c *gin.Context) {
	var in struct {
		WorkerID string `json:"workerId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	_, child, ok := loadTaskKilnChild(c, in.WorkerID)
	if !ok {
		return
	}
	response.OK(c, gin.H{
		"jobId":        child.ID,
		"status":       child.Status,
		"result":       json.RawMessage(child.ResultArtifacts),
		"errorCode":    child.ErrorCode,
		"errorMessage": child.ErrorMessage,
	})
}

// workerTaskKilnCancel POST /worker/tasks/:id/kiln/jobs/:kid/cancel
func workerTaskKilnCancel(c *gin.Context) {
	var in struct {
		WorkerID string `json:"workerId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	_, child, ok := loadTaskKilnChild(c, in.WorkerID)
	if !ok {
		return
	}
	if child.Status == model.CanvasTaskStatusQueued || child.Status == model.CanvasTaskStatusRunning {
		// 幂等：已终态/已被回收都视为取消成功。
		_, _ = taskService().Cancel(c.Request.Context(), child.ProjectID, child.ID, child.CreatedBy)
	}
	response.OK(c, gin.H{"ok": true})
}
