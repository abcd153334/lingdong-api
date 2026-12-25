package canvasapi

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/tasks"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// 本文件是画布本地模型的**用户面作业端点**（只入队与读状态，不含执行）。
//
// 四条边界：
//  1. 作业归属按 `user_id + project_id` 双条件；权重是平台级资源，不按用户隔离。
//  2. 入参路径一律走 `normalizeRel`（拒绝绝对路径、`..`、控制字符、Windows 保留名）。
//  3. 可执行性只有一个判据 `localModelReason`（与 host-capabilities 同源）。
//  4. 配额：每用户同时在飞 6 条、每日分钟数；单作业时长上限由回收器按 started_at 兜底。

const (
	// localModelQueueLimit 是每用户同时在排队/运行的本地模型作业上限（唯一软上限）：
	// 超过才拒绝；同类型并发由领取端按 localModelKindLimits 分池。
	localModelQueueLimit = 6
	// localModelDailyMinutes 是每用户每日可用的推理分钟数（已结束按实际时长，在飞按至今）。
	localModelDailyMinutes = 120
	// localModelBusyRetryAfter 是并发超限时给客户端的建议重试间隔（秒）。
	localModelBusyRetryAfter = 30
	// localModelOptionsMaxBytes 是 options 入参上限：节点面板参数远小于它。
	localModelOptionsMaxBytes = 256 << 10
)

// localModelKindLimits 是每种作业类型的同时运行上限：图片轻、音频重，混跑会让图片排队。
// 领取端按它过滤（提交端只保留排队上限），数值只在这里定义一次。
var localModelKindLimits = map[string]int{"image": 2, "audio": 1}

// localModelMaxConcurrency 返回分池上限的最大值（管理台 `concurrency` 字段展示口径）。
func localModelMaxConcurrency() int {
	max := 0
	for _, limit := range localModelKindLimits {
		if limit > max {
			max = limit
		}
	}
	return max
}

// localModelJobKinds 是作业类型白名单（与 shared 契约 `LocalModelJobInput.kind` 同形）。
//
// 只服务 Web：桌面端走 IPC，不经过本端点。视频本地模型（补帧/超分/抠像/字幕）已整体退役，
// 因此这里不再接受 `video`；shared 契约仍保留该枚举供桌面 IPC 使用。
var localModelJobKinds = map[string]struct{}{"image": {}, "audio": {}}

type localModelJobInput struct {
	RequestID string          `json:"requestId"`
	Kind      string          `json:"kind"`
	Source    string          `json:"source"`
	Output    string          `json:"output"`
	Options   json.RawMessage `json:"options"`
}

// localModelJobPayload 是落库的作业入参快照（不含任何密钥）。
type localModelJobPayload struct {
	Request localModelJobInput `json:"request"`
}

var errLocalModelInput = errors.New("canvas: 本地模型作业入参无效")

// normalizeLocalModelJob 校验并归一化作业入参（纯函数）。
//
// requestId 是幂等键也是取消键，长度受任务运行标识列宽约束；
// source/output 必须是工作区内的**文件**相对路径（空串代表画布根，不接受）。
func normalizeLocalModelJob(in localModelJobInput) (localModelJobInput, error) {
	out := localModelJobInput{
		RequestID: strings.TrimSpace(in.RequestID),
		Kind:      strings.TrimSpace(in.Kind),
	}
	if out.RequestID == "" || len(out.RequestID) > 64 {
		return out, errLocalModelInput
	}
	if _, ok := localModelJobKinds[out.Kind]; !ok {
		return out, errLocalModelInput
	}
	source, err := normalizeRel(in.Source)
	if err != nil || source == "" {
		return out, errPathInvalid
	}
	output, err := normalizeRel(in.Output)
	if err != nil || output == "" {
		return out, errPathInvalid
	}
	out.Source, out.Output = source, output
	options := in.Options
	if len(options) == 0 {
		options = json.RawMessage(`{}`)
	}
	if len(options) > localModelOptionsMaxBytes {
		return out, errLocalModelInput
	}
	var probe map[string]any
	if err := json.Unmarshal(options, &probe); err != nil || probe == nil {
		return out, errLocalModelInput
	}
	out.Options = options
	return out, nil
}

// localModelGateDef 把不可用原因映射成明确的错误码：三种原因三种码，客户端动作不同。
func localModelGateDef(reason string) errs.Def {
	switch reason {
	case capabilityReasonWorkerDisabled:
		return errs.CanvasLocalModelDisabled
	case capabilityReasonModelNotInstalled:
		return errs.CanvasLocalModelNotInstalled
	default:
		return errs.CanvasLocalModelNoWorker
	}
}

// localModelActiveJobs 该用户当前在排队/运行的本地模型作业数。
func localModelActiveJobs(ctx context.Context, userID uint64) (int, error) {
	var n int64
	err := db.DB.WithContext(ctx).Model(&model.CanvasTask{}).
		Where("kind = ? AND created_by = ? AND status IN ?", model.CanvasTaskKindLocalModel, userID,
			[]string{model.CanvasTaskStatusQueued, model.CanvasTaskStatusRunning}).
		Count(&n).Error
	return int(n), err
}

// localModelTaskRunningByKind 统计任务表内全局正在运行的本地模型任务数（按子类型）。
func localModelTaskRunningByKind(ctx context.Context) (map[string]int, error) {
	var rows []struct {
		Kind  string
		Total int
	}
	err := db.DB.WithContext(ctx).Raw(`
		SELECT COALESCE(params->'request'->>'kind', '') AS kind, count(*) AS total
		FROM canvas_tasks
		WHERE kind = ? AND status = ?
		GROUP BY 1`, model.CanvasTaskKindLocalModel, model.CanvasTaskStatusRunning).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]int, len(rows))
	for _, row := range rows {
		out[row.Kind] = row.Total
	}
	return out, nil
}

// blockedLocalModelKinds 返回已达运行上限、本轮不应再领取的子类型（纯函数，便于单测）。
func blockedLocalModelKinds(running map[string]int) []string {
	out := make([]string, 0, len(localModelKindLimits))
	for kind, limit := range localModelKindLimits {
		if running[kind] >= limit {
			out = append(out, kind)
		}
	}
	sort.Strings(out)
	return out
}

// localModelDailyUsage 该用户今日已占用的推理秒数，以及距下一个自然日的秒数（Retry-After）。
//
// 口径与回收器的时长上限同源：已结束按实际时长，在飞按至今；排队中（started_at 为空）不计。
// 日期边界用数据库时间（`date_trunc('day', now())`），与写入侧一致。
func localModelDailyUsage(ctx context.Context, userID uint64) (int64, int, error) {
	var row struct {
		UsedSeconds float64
		RetryAfter  float64
	}
	err := db.DB.WithContext(ctx).Model(&model.CanvasTask{}).
		Where("kind = ? AND created_by = ? AND started_at IS NOT NULL AND started_at >= date_trunc('day', now())",
			model.CanvasTaskKindLocalModel, userID).
		Select(`COALESCE(SUM(EXTRACT(EPOCH FROM (COALESCE(finished_at, now()) - started_at))), 0) AS used_seconds,
		        EXTRACT(EPOCH FROM (date_trunc('day', now()) + interval '1 day' - now())) AS retry_after`).
		Scan(&row).Error
	if err != nil {
		return 0, 0, err
	}
	retryAfter := int(row.RetryAfter)
	if retryAfter < 1 {
		retryAfter = 1
	}
	return int64(row.UsedSeconds), retryAfter, nil
}

type localModelStatusView struct {
	ModelID     string `json:"modelId"`
	Version     string `json:"version"`
	Enabled     bool   `json:"enabled"`
	InstalledAt string `json:"installedAt"`
	// CanRun 是逐条可执行性：启用 ∧ 模型在当前平台可安装目录内 ∧ 依赖闭包全部在目录内且已安装。
	CanRun bool `json:"canRun"`
}

type localModelJobView struct {
	RequestID  string          `json:"requestId"`
	Status     string          `json:"status"`
	Attempts   int             `json:"attempts"`
	ErrorCode  string          `json:"errorCode,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	StartedAt  string          `json:"startedAt,omitempty"`
	FinishedAt string          `json:"finishedAt,omitempty"`
}

// localModelCanRun 单条安装记录是否可执行（纯函数）。
//
// 判据与桌面一致：启用 ∧ 模型在当前平台可安装目录内（服务端执行器会调用）∧ 依赖闭包全部在目录内且已安装。
// byID 是当前平台可安装资产的索引（`installableLocalModelAssets`）。
func localModelCanRun(modelID string, enabled bool, installed map[string]bool, byID map[string]localModelAsset) bool {
	if !enabled {
		return false
	}
	if _, ok := byID[modelID]; !ok {
		return false
	}
	seen := map[string]bool{}
	var walk func(id string) bool
	walk = func(id string) bool {
		asset, ok := byID[id]
		if !ok {
			return false
		}
		for _, dep := range asset.Requires {
			if seen[dep] {
				continue
			}
			seen[dep] = true
			if !installed[dep] || !walk(dep) {
				return false
			}
		}
		return true
	}
	return walk(modelID)
}

// localModelStatus GET /projects/:pid/local-models
//
// 只回平台安装记录与可执行性；模型清单（名称/体积/下载源）不在这里派生。
func localModelStatus(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	p := acc.Project
	var rows []model.CanvasLocalModel
	if err := db.DB.WithContext(c.Request.Context()).
		Where("app_id = ?", p.AppID).Order("model_id ASC").Find(&rows).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	installed := make(map[string]bool, len(rows))
	for i := range rows {
		installed[rows[i].ModelID] = true
	}
	byID := map[string]localModelAsset{}
	for _, asset := range installableLocalModelAssets(serverPlatform()) {
		byID[asset.ID] = asset
	}
	items := make([]localModelStatusView, 0, len(rows))
	for i := range rows {
		items = append(items, localModelStatusView{
			ModelID:     rows[i].ModelID,
			Version:     rows[i].Version,
			Enabled:     rows[i].Enabled,
			InstalledAt: rows[i].InstalledAt.UTC().Format(time.RFC3339),
			CanRun:      localModelCanRun(rows[i].ModelID, rows[i].Enabled, installed, byID),
		})
	}
	reason := localModelReason(probeWorkerCapabilities(), p.AppID)
	response.OK(c, gin.H{"models": items, "canRun": reason == "", "reason": reason})
}

// localModelJobSubmit POST /projects/:pid/local-models/jobs
//
// 立即返回 `{requestId}`；进度与终态走 WS `localModel` 频道。
func localModelJobSubmit(c *gin.Context) {
	uid := c.GetUint64("user_id")
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	if _, ok := authorizeProjectGeneration(c, acc); !ok {
		return
	}
	p := acc.Project
	var in localModelJobInput
	if !jsonBody(c, &in) {
		return
	}
	job, err := normalizeLocalModelJob(in)
	if err != nil {
		if errors.Is(err, errPathInvalid) {
			response.FailDef(c, errs.CanvasPathInvalid)
			return
		}
		response.FailDef(c, errs.InvalidParam)
		return
	}
	ctx := c.Request.Context()
	// 幂等：同一 requestId 重复提交返回同一任务。
	if _, findErr := taskService().FindByRunID(ctx, p.ID, model.CanvasTaskKindLocalModel, job.RequestID); findErr == nil {
		response.OK(c, gin.H{"requestId": job.RequestID})
		return
	}
	if reason := localModelReason(probeWorkerCapabilities(), p.AppID); reason != "" {
		response.FailDef(c, localModelGateDef(reason))
		return
	}
	active, err := localModelActiveJobs(ctx, uid)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if active >= localModelQueueLimit {
		c.Header("Retry-After", strconv.Itoa(localModelBusyRetryAfter))
		response.FailDef(c, errs.CanvasLocalModelBusy)
		return
	}
	used, retryAfter, err := localModelDailyUsage(ctx, uid)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if used >= int64(localModelDailyMinutes)*60 {
		c.Header("Retry-After", strconv.Itoa(retryAfter))
		response.FailDef(c, errs.CanvasLocalModelQuota)
		return
	}
	// 本地模型作业会向项目写入产物文件：创建任务前做存储容量预检。
	if err := checkProjectStorageTaskGate(ctx, p.ID); err != nil {
		failErr(c, err)
		return
	}
	params := map[string]any{
		"request": gin.H{
			"requestId": job.RequestID, "kind": job.Kind, "source": job.Source,
			"output": job.Output, "options": json.RawMessage(job.Options),
		},
		"runId": job.RequestID,
	}
	if _, _, err := taskService().CreateTask(ctx, uid, p, acc.Role, tasks.CreateTaskInput{
		Kind: model.CanvasTaskKindLocalModel, Params: params,
	}); err != nil {
		failErr(c, err)
		return
	}
	// `queued` 只作观测：同子类型当前在跑多少条，客户端不需要据此阻塞。
	running, err := localModelTaskRunningByKind(ctx)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"requestId": job.RequestID, "queued": running[job.Kind]})
	KickCanvasTasks(context.Background())
}

// localModelJobGet GET /projects/:pid/local-models/jobs/:requestId
//
// 只读：WS 断线后据此补齐作业状态。
func localModelJobGet(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	p := acc.Project
	requestID := strings.TrimSpace(c.Param("requestId"))
	if requestID == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	view, err := taskService().FindByRunID(c.Request.Context(), p.ID, model.CanvasTaskKindLocalModel, requestID)
	if err != nil {
		if errors.Is(err, errs.CanvasTaskNotFound) {
			response.FailDef(c, errs.CanvasLocalModelJobNotFound)
			return
		}
		failErr(c, err)
		return
	}
	response.OK(c, localModelTaskViewOf(view))
}

// localModelTaskViewOf 把任务视图投影成前端本地模型作业视图。
func localModelTaskViewOf(task *tasks.TaskView) localModelJobView {
	view := localModelJobView{
		RequestID: taskRunIDOfView(task),
		Status:    task.Status,
		Attempts:  task.Attempt,
		ErrorCode: task.ErrorCode,
	}
	if len(task.ResultArtifacts) > 0 {
		view.Result = json.RawMessage(task.ResultArtifacts)
	}
	if task.StartedAt != nil {
		view.StartedAt = *task.StartedAt
	}
	if task.FinishedAt != nil {
		view.FinishedAt = *task.FinishedAt
	}
	return view
}

// taskRunIDOfView 从任务视图参数中取运行标识（与服务端 taskRunID 同口径）。
func taskRunIDOfView(task *tasks.TaskView) string {
	if task == nil || len(task.Params) == 0 {
		return ""
	}
	var params map[string]any
	if json.Unmarshal(task.Params, &params) != nil {
		return ""
	}
	for _, key := range []string{"runId", "requestId", "taskId"} {
		if value, ok := params[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	if request, ok := params["request"].(map[string]any); ok {
		if value, ok := request["requestId"].(string); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// localModelJobCancel POST /projects/:pid/local-models/jobs/:requestId/cancel
//
// 两件事：投一条 `stop` 消息（执行节点轮询后中止），并把还在排队的作业标成取消。
// 已结束/从未创建：幂等成功，客户端不需要区分。
func localModelJobCancel(c *gin.Context) {
	uid := c.GetUint64("user_id")
	// 运行控制/取消只要求项目编辑权，不依赖成员生成策略是否仍开启。
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapEdit)
	if !ok {
		return
	}
	p := acc.Project
	requestID := strings.TrimSpace(c.Param("requestId"))
	if requestID == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if err := taskStopByRun(c.Request.Context(), p.ID, model.CanvasTaskKindLocalModel, requestID, uid); err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true})
}
