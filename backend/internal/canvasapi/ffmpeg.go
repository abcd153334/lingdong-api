package canvasapi

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/tasks"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// ffmpegUserQueueCap 是单用户 ffmpeg 排队上限（queued+running）。
// 3 个工具连续提交仍在上限内（C.13 T06）；超过才 429。
const ffmpegUserQueueCap = 16

// ffmpegQueryMethods 是只读探测：优先领取，避免被长导出堵住。
var ffmpegQueryMethods = map[string]struct{}{
	"prepare": {}, "ffprobe": {},
	"availableFilters": {}, "getAvailableFilters": {},
	"availableCodecs": {}, "getAvailableCodecs": {},
	"availableEncoders": {}, "getAvailableEncoders": {},
	"availableFormats": {}, "getAvailableFormats": {},
}

// ffmpegPriority 返回领取优先级：只读探测优先于导出。
func ffmpegPriority(method string) int {
	if _, query := ffmpegQueryMethods[strings.TrimSpace(method)]; query {
		return 10
	}
	return 0
}

// ffmpegExecute POST /projects/:pid/ffmpeg/execute
//
// 与契约一致：**立即返回 `{requestId}`**，进度走 WS `tasks` 频道。
// 任务入 `canvas_tasks`（kind=ffmpeg），由执行节点按租约领取。
func ffmpegExecute(c *gin.Context) {
	uid := c.GetUint64("user_id")
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	if _, ok := authorizeProjectGeneration(c, acc); !ok {
		return
	}
	p := acc.Project
	var in struct {
		Directory    string          `json:"directory"`
		RequestID    string          `json:"requestId"`
		Options      json.RawMessage `json:"options"`
		Calls        json.RawMessage `json:"calls"`
		Operation    json.RawMessage `json:"operation"`
		FilterScript string          `json:"filterScript"`
	}
	if !jsonBody(c, &in) {
		return
	}
	if strings.TrimSpace(in.RequestID) == "" || len(in.Operation) == 0 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var active int64
	if err := db.DB.WithContext(c.Request.Context()).Model(&model.CanvasTask{}).
		Where("created_by = ? AND kind = ? AND status IN ?", uid, model.CanvasTaskKindFFmpeg,
			[]string{model.CanvasTaskStatusQueued, model.CanvasTaskStatusRunning}).
		Count(&active).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if active >= ffmpegUserQueueCap {
		c.Header("Retry-After", "1")
		response.FailDef(c, errs.CanvasFfmpegBusy)
		return
	}
	var operation struct {
		Method string `json:"method"`
	}
	_ = json.Unmarshal(in.Operation, &operation)
	priority := ffmpegPriority(operation.Method)
	// 只读探测不写项目文件；导出等落文件方法在创建任务前做存储容量预检。
	if _, query := ffmpegQueryMethods[strings.TrimSpace(operation.Method)]; !query {
		if err := checkProjectStorageTaskGate(c.Request.Context(), p.ID); err != nil {
			failErr(c, err)
			return
		}
	}
	request := gin.H{
		"directory": in.Directory,
		"requestId": in.RequestID,
		"options":   json.RawMessage(in.Options),
		"calls":     json.RawMessage(in.Calls),
		"operation": json.RawMessage(in.Operation),
	}
	// 受工作区守卫的 filter_complex 脚本路径必须原样转交 worker，否则长滤镜图在云端预览/导出会丢失。
	if script := strings.TrimSpace(in.FilterScript); script != "" {
		request["filterScript"] = script
	}
	params := map[string]any{
		"request":  request,
		"runId":    in.RequestID,
		"priority": priority,
	}
	if _, _, err := taskService().CreateTask(c.Request.Context(), uid, p, acc.Role, tasks.CreateTaskInput{
		Kind: model.CanvasTaskKindFFmpeg, Params: params,
	}); err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"requestId": in.RequestID})
	KickCanvasTasks(context.Background())
}

// ffmpegStatusView 是 ffmpeg 只读状态投影（与任务内核 TaskView 同词表，不返回完整 Params/WorkerID/FenceToken）。
type ffmpegStatusView struct {
	RequestID       string          `json:"requestId"`
	Status          string          `json:"status"`
	Progress        *int            `json:"progress,omitempty"`
	ErrorCode       string          `json:"errorCode,omitempty"`
	ErrorMessage    string          `json:"errorMessage,omitempty"`
	ResultArtifacts json.RawMessage `json:"resultArtifacts,omitempty"`
}

// ffmpegStatus GET /projects/:pid/ffmpeg/:requestId
//
// 只读：WS 未订阅/断线时客户端据此补偿 run/prepare 终态，不承载进度真相。
func ffmpegStatus(c *gin.Context) {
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
	view, err := taskService().FindByRunID(c.Request.Context(), p.ID, model.CanvasTaskKindFFmpeg, requestID)
	if err != nil {
		failErr(c, err)
		return
	}
	out := ffmpegStatusView{
		RequestID:    requestID,
		Status:       view.Status,
		Progress:     view.Progress,
		ErrorCode:    view.ErrorCode,
		ErrorMessage: view.ErrorMessage,
	}
	if len(view.ResultArtifacts) > 0 {
		out.ResultArtifacts = view.ResultArtifacts
	}
	response.OK(c, out)
}

// ffmpegCancel POST /projects/:pid/ffmpeg/:requestId/cancel
//
// 两件事：投一条 `stop` 消息（执行节点轮询后杀进程），并把作业标成取消。
// 不能只标库：进程还在跑就会继续写产物，前端已经不再收事件。
func ffmpegCancel(c *gin.Context) {
	uid := c.GetUint64("user_id")
	// 停止/取消属于运行控制，不是发起新生成：只要求项目编辑权，避免策略关闭后成员无法清理自己的任务。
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
	if err := taskStopByRun(c.Request.Context(), p.ID, model.CanvasTaskKindFFmpeg, requestID, uid); err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true})
}
