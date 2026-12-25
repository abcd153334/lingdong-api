package canvasapi

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/notify"
	"lingdong-api/internal/collab/tasks"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/storageusage"
)

// checkProjectStorageTaskGate 预检项目 owner 的云端存储容量：未开通/已满/超额拒绝创建落文件任务。
func checkProjectStorageTaskGate(ctx context.Context, projectID string) error {
	ownerID, err := acl.OwnerUserID(db.DB, projectID)
	if err != nil {
		return err
	}
	return storageusage.CheckCanStartStorageTask(ctx, ownerID)
}

func taskService() *tasks.Service {
	return &tasks.Service{
		DB:      db.DB,
		Billing: tasks.NewSessionBilling(db.DB),
		Pricing: canvasTaskPricingResolver{},
		Lease:   2 * time.Minute,
	}
}

// listProjectTasks GET /api/canvas/projects/:pid/tasks
func listProjectTasks(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	limit := 50
	if raw := c.Query("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	items, err := taskService().ListProjectTasks(c.Request.Context(), acc.Project.ID, limit)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"tasks": items})
}

// resolveProjectTask 先按内核任务主键查，未命中再按客户端任务号（params.taskId）查。
//
// 客户端只持久化自己生成的 UUID，刷新/切端后凭它恢复与取消；服务端主键与客户端任务号
// 必须都能定位到同一条任务，否则重开画布就只能当成「任务不存在」。
func resolveProjectTask(ctx context.Context, projectID, id string) (*tasks.TaskView, error) {
	svc := taskService()
	view, err := svc.GetTask(ctx, projectID, id)
	if err == nil {
		return view, nil
	}
	if !errors.Is(err, errs.CanvasTaskNotFound) {
		return nil, err
	}
	return svc.FindByClientTaskID(ctx, projectID, id)
}

// getProjectTask GET /api/canvas/projects/:pid/tasks/:id
func getProjectTask(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	view, err := resolveProjectTask(c.Request.Context(), acc.Project.ID, c.Param("id"))
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, view)
}

type createGenerationBatchReq struct {
	CanvasID       string           `json:"canvasId"`
	NodeID         string           `json:"nodeId"`
	Kind           string           `json:"kind"`
	Items          []tasks.TaskItem `json:"items"`
	IdempotencyKey string           `json:"idempotencyKey"`
}

// createGenerationBatch POST /api/canvas/projects/:pid/nodes/:nodeId/generation-batches
func createGenerationBatch(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	// 授权先于幂等回放与素材发布：策略收紧后旧幂等键不能绕过，也避免未授权时产生上传副作用。
	if _, ok := authorizeProjectGeneration(c, acc); !ok {
		return
	}
	var req createGenerationBatchReq
	if !jsonBody(c, &req) {
		return
	}
	key := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if key == "" {
		key = strings.TrimSpace(req.IdempotencyKey)
	}
	in := tasks.CreateBatchInput{
		CanvasID:       req.CanvasID,
		NodeID:         c.Param("nodeId"),
		Kind:           req.Kind,
		Items:          req.Items,
		IdempotencyKey: key,
	}
	if strings.TrimSpace(in.CanvasID) == "" || strings.TrimSpace(in.NodeID) == "" {
		failErr(c, errs.CanvasTaskInvalid.WithMessage("缺少画布或节点标识"))
		return
	}
	if !tasks.ValidKind(in.Kind) {
		failErr(c, errs.CanvasTaskInvalid.WithMessage("不支持的任务类型"))
		return
	}
	if !tasks.CreatableKind(in.Kind) {
		failErr(c, errs.CanvasTaskInvalid.WithMessage("该任务类型暂未开放"))
		return
	}
	if len(in.Items) == 0 || len(in.Items) > 20 {
		failErr(c, errs.CanvasTaskInvalid.WithMessage("批次任务数量需在 1 到 20 之间"))
		return
	}
	for i := range in.Items {
		kind := in.Items[i].Kind
		if kind == "" {
			kind = in.Kind
		}
		if !tasks.CreatableKind(kind) {
			failErr(c, errs.CanvasTaskInvalid.WithMessage("该任务类型暂未开放"))
			return
		}
	}
	svc := taskService()
	// 幂等重放前置：避免重复发布参考素材（发布会产生新的上传记录）。
	if key != "" {
		existing, err := svc.LookupBatch(c.Request.Context(), acc.Member.UserID, acc.Project.ID, key)
		if err != nil {
			failErr(c, err)
			return
		}
		if existing != nil {
			response.OK(c, existing)
			return
		}
	}
	// 存储容量预检：在发布参考素材与冻结计费之前拒绝，避免「扣费后无法落盘」。
	if err := checkProjectStorageTaskGate(c.Request.Context(), acc.Project.ID); err != nil {
		failErr(c, err)
		return
	}
	// 媒体任务：创建批次前发布参考素材并回写已发布 URL，
	// 让定价（含参考素材时长）与执行器拿到同一份参数快照。
	if err := prepareGenerationItems(c, acc.Member.UserID, acc.Project, in.Kind, in.NodeID, in.Items); err != nil {
		response.FailDefMsg(c, errs.InvalidParam, err.Error())
		return
	}
	result, err := svc.CreateBatch(c.Request.Context(), acc.Member.UserID, acc.Project, acc.Role, in)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, result)
	// 提交后立刻派发；worker 周期任务仍作兜底。
	KickCanvasTasks(context.Background())
}

// prepareGenerationItems 为媒体任务发布参考素材，并把已发布 URL 回写进任务参数。
func prepareGenerationItems(c *gin.Context, uid uint64, p *model.CanvasProject, batchKind, nodeID string, items []tasks.TaskItem) error {
	for i := range items {
		kind := items[i].Kind
		if kind == "" {
			kind = batchKind
		}
		if kind != model.CanvasTaskKindMediaGeneration {
			continue
		}
		mi, err := decodeCanvasMediaInput(items[i].Params)
		if err != nil {
			return errors.New("任务参数不合法")
		}
		if mi.EntryID == "" {
			mi.EntryID = items[i].ModelEntryID
		}
		if mi.MediaType == "" {
			mi.MediaType = items[i].MediaType
		}
		if strings.TrimSpace(mi.NodeID) == "" {
			mi.NodeID = nodeID
		}
		if _, err := prepareCanvasMedia(c, uid, p, &mi); err != nil {
			return err
		}
		raw, err := json.Marshal(mi)
		if err != nil {
			return errors.New("任务参数不合法")
		}
		params := map[string]any{}
		if err := json.Unmarshal(raw, &params); err != nil {
			return errors.New("任务参数不合法")
		}
		items[i].Params = params
		if items[i].MediaType == "" {
			items[i].MediaType = mi.MediaType
		}
		if items[i].ModelEntryID == "" {
			items[i].ModelEntryID = mi.EntryID
		}
	}
	return nil
}

// cancelProjectTask POST /api/canvas/projects/:pid/tasks/:id/cancel
func cancelProjectTask(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapEdit)
	if !ok {
		return
	}
	got, err := resolveProjectTask(c.Request.Context(), acc.Project.ID, c.Param("id"))
	if err != nil {
		failErr(c, err)
		return
	}
	view, err := taskService().Cancel(c.Request.Context(), acc.Project.ID, got.ID, acc.Member.UserID)
	if err != nil {
		failErr(c, err)
		return
	}
	_ = ensureRunStreamTerminal(c.Request.Context(), got.ID)
	response.OK(c, view)
}

/* ------------------------------ Worker 内部通道 ------------------------------ */

func registerTaskWorkerRoutes(g *gin.RouterGroup) {
	g.POST("/worker/tasks/claim", workerTaskClaim)
	g.POST("/worker/tasks/:id/context", workerTaskContext)
	g.POST("/worker/tasks/:id/heartbeat", workerTaskHeartbeat)
	g.POST("/worker/tasks/:id/complete", workerTaskComplete)
	g.POST("/worker/tasks/:id/fail", workerTaskFail)
	g.POST("/worker/tasks/:id/cancel", workerTaskCancel)
	g.POST("/worker/tasks/:id/messages/poll", workerTaskMessages)
	g.POST("/worker/tasks/:id/messages/ack", workerTaskMessagesAck)
	g.POST("/worker/tasks/:id/calls", workerTaskRegisterCall)
	g.POST("/worker/tasks/:id/events", workerTaskEvents)
	// Kiln 子任务（previz 任务派生）：仍仅内部通道可达。
	g.POST("/worker/tasks/:id/kiln/jobs", workerTaskKilnCreate)
	g.POST("/worker/tasks/:id/kiln/jobs/:kid/poll", workerTaskKilnPoll)
	g.POST("/worker/tasks/:id/kiln/jobs/:kid/cancel", workerTaskKilnCancel)
}

type workerTaskClaimReq struct {
	WorkerID     string   `json:"workerId"`
	Kinds        []string `json:"kinds"`
	LeaseSeconds int      `json:"leaseSeconds"`
	WaitMs       int      `json:"waitMs"`
}

func workerTaskClaim(c *gin.Context) {
	var req workerTaskClaimReq
	if !jsonBody(c, &req) {
		return
	}
	waitMs := req.WaitMs
	if waitMs < 0 {
		waitMs = 0
	}
	if waitMs > 30000 {
		waitMs = 30000
	}
	lease := time.Duration(req.LeaseSeconds) * time.Second
	svc := taskService()
	ctx := c.Request.Context()
	if waitMs == 0 {
		view, err := svc.Claim(ctx, req.WorkerID, req.Kinds, lease)
		if err != nil {
			failErr(c, err)
			return
		}
		response.OK(c, gin.H{"task": view})
		return
	}
	var view *tasks.TaskView
	waitErr := notify.Wait(ctx, notify.TaskAnyChannel(), time.Duration(waitMs)*time.Millisecond, func() (bool, error) {
		claimed, err := svc.Claim(ctx, req.WorkerID, req.Kinds, lease)
		if err != nil {
			return false, err
		}
		if claimed != nil {
			view = claimed
			return true, nil
		}
		return false, nil
	})
	if waitErr != nil && !notify.IsTimeout(waitErr) && !strings.Contains(waitErr.Error(), "context canceled") {
		failErr(c, waitErr)
		return
	}
	response.OK(c, gin.H{"task": view})
}

type workerTaskHeartbeatReq struct {
	WorkerID     string `json:"workerId"`
	FenceToken   int64  `json:"fenceToken"`
	LeaseSeconds int    `json:"leaseSeconds"`
}

func workerTaskHeartbeat(c *gin.Context) {
	var req workerTaskHeartbeatReq
	if !jsonBody(c, &req) {
		return
	}
	if req.FenceToken <= 0 {
		response.FailDef(c, errs.CanvasTaskInvalid.WithMessage("缺少 fenceToken"))
		return
	}
	until, err := taskService().Heartbeat(c.Request.Context(), c.Param("id"), req.WorkerID, req.FenceToken, time.Duration(req.LeaseSeconds)*time.Second)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"leaseExpiresAt": until.UTC().Format(time.RFC3339)})
}

type workerTaskCompleteReq struct {
	WorkerID   string          `json:"workerId"`
	FenceToken int64           `json:"fenceToken"`
	Artifacts  json.RawMessage `json:"artifacts"`
}

func workerTaskComplete(c *gin.Context) {
	var req workerTaskCompleteReq
	if !jsonBody(c, &req) {
		return
	}
	if req.FenceToken <= 0 {
		response.FailDef(c, errs.CanvasTaskInvalid.WithMessage("缺少 fenceToken"))
		return
	}
	view, err := taskService().Complete(c.Request.Context(), c.Param("id"), req.WorkerID, req.FenceToken, req.Artifacts)
	if err != nil {
		failErr(c, err)
		return
	}
	_ = ensureRunStreamTerminal(c.Request.Context(), c.Param("id"))
	response.OK(c, view)
}

// workerTaskCancel POST /worker/tasks/:id/cancel —— 执行节点按自身中止结果把任务落到 canceled。
func workerTaskCancel(c *gin.Context) {
	var req struct {
		WorkerID   string `json:"workerId"`
		FenceToken int64  `json:"fenceToken"`
	}
	if !jsonBody(c, &req) {
		return
	}
	task, ok := loadWorkerTaskOwned(c, req.WorkerID)
	if !ok {
		return
	}
	if req.FenceToken <= 0 || task.FenceToken != req.FenceToken {
		response.FailDef(c, errs.CanvasTaskFenced)
		return
	}
	view, err := taskService().Cancel(c.Request.Context(), task.ProjectID, task.ID, 0)
	if err != nil {
		failErr(c, err)
		return
	}
	_ = ensureRunStreamTerminal(c.Request.Context(), task.ID)
	response.OK(c, view)
}

type workerTaskFailReq struct {
	WorkerID     string `json:"workerId"`
	FenceToken   int64  `json:"fenceToken"`
	ErrorCode    string `json:"errorCode"`
	ErrorMessage string `json:"errorMessage"`
	Retryable    bool   `json:"retryable"`
}

func workerTaskFail(c *gin.Context) {
	var req workerTaskFailReq
	if !jsonBody(c, &req) {
		return
	}
	if req.FenceToken <= 0 {
		response.FailDef(c, errs.CanvasTaskInvalid.WithMessage("缺少 fenceToken"))
		return
	}
	view, err := taskService().Fail(c.Request.Context(), c.Param("id"), req.WorkerID, req.FenceToken, req.ErrorCode, req.ErrorMessage, req.Retryable)
	if err != nil {
		failErr(c, err)
		return
	}
	_ = ensureRunStreamTerminal(c.Request.Context(), c.Param("id"))
	response.OK(c, view)
}
