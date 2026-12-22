package canvasapi

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/notify"
	"lingdong-api/internal/collab/tasks"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// 统一任务内核（canvas_tasks）worker 扩展端点：消息邮箱 / 回调句柄 / 事件上报。
//
// 以 canvas_tasks.id 为主键、worker+fence 归属校验。

// loadWorkerTaskOwned 校验任务确实由该 worker 持有且处于运行中。
func loadWorkerTaskOwned(c *gin.Context, workerID string) (*model.CanvasTask, bool) {
	taskID := strings.TrimSpace(c.Param("id"))
	if taskID == "" || strings.TrimSpace(workerID) == "" {
		response.FailDef(c, errs.InvalidParam)
		return nil, false
	}
	var task model.CanvasTask
	if err := db.DB.Where("id = ?", taskID).First(&task).Error; err != nil {
		response.FailDef(c, errs.CanvasTaskNotFound)
		return nil, false
	}
	if task.WorkerID != strings.TrimSpace(workerID) {
		response.FailDef(c, errs.Forbidden)
		return nil, false
	}
	if task.Status != model.CanvasTaskStatusRunning {
		response.FailDef(c, errs.CanvasTaskFenced)
		return nil, false
	}
	return &task, true
}

// workerTaskMessages POST /worker/tasks/:id/messages/poll
func workerTaskMessages(c *gin.Context) {
	var in struct {
		WorkerID string `json:"workerId"`
		RunID    string `json:"runId"`
		Limit    int    `json:"limit"`
		WaitMs   int    `json:"waitMs"`
	}
	if !jsonBody(c, &in) {
		return
	}
	task, ok := loadWorkerTaskOwned(c, in.WorkerID)
	if !ok {
		return
	}
	runID := strings.TrimSpace(in.RunID)
	if runID == "" || runID != taskRunID(task) {
		response.FailDef(c, errs.Forbidden)
		return
	}
	waitMs := in.WaitMs
	if waitMs < 0 {
		waitMs = 0
	}
	if waitMs > 30000 {
		waitMs = 30000
	}
	ctx := c.Request.Context()
	if waitMs == 0 {
		msgs, err := tasks.TakeTaskMessages(ctx, db.DB, runID, in.Limit)
		if err != nil {
			failErr(c, err)
			return
		}
		response.OK(c, msgs)
		return
	}
	out := make([]model.CanvasTaskMessage, 0)
	waitErr := notify.Wait(ctx, notify.TaskMsgChannel(task.ID), time.Duration(waitMs)*time.Millisecond, func() (bool, error) {
		msgs, err := tasks.TakeTaskMessages(ctx, db.DB, runID, in.Limit)
		if err != nil {
			return false, err
		}
		if len(msgs) > 0 {
			out = msgs
			return true, nil
		}
		return false, nil
	})
	if waitErr != nil && !notify.IsTimeout(waitErr) && !strings.Contains(waitErr.Error(), "context canceled") {
		failErr(c, waitErr)
		return
	}
	response.OK(c, out)
}

// workerTaskMessagesAck POST /worker/tasks/:id/messages/ack
func workerTaskMessagesAck(c *gin.Context) {
	var in struct {
		WorkerID string   `json:"workerId"`
		RunID    string   `json:"runId"`
		IDs      []uint64 `json:"ids"`
	}
	if !jsonBody(c, &in) {
		return
	}
	task, ok := loadWorkerTaskOwned(c, in.WorkerID)
	if !ok {
		return
	}
	if strings.TrimSpace(in.RunID) == "" || in.RunID != taskRunID(task) {
		response.FailDef(c, errs.Forbidden)
		return
	}
	if len(in.IDs) > 64 {
		response.FailDef(c, errs.RequestTooLarge)
		return
	}
	acked, err := tasks.AckTaskMessages(c.Request.Context(), db.DB, task.ID, in.IDs)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"acked": acked})
}

// workerTaskRegisterCall POST /worker/tasks/:id/calls
func workerTaskRegisterCall(c *gin.Context) {
	var in struct {
		WorkerID string          `json:"workerId"`
		CallID   string          `json:"callId"`
		RunID    string          `json:"runId"`
		Kind     string          `json:"kind"`
		TTLSec   int             `json:"ttlSec"`
		Payload  json.RawMessage `json:"payload"`
	}
	if !jsonBody(c, &in) {
		return
	}
	task, ok := loadWorkerTaskOwned(c, in.WorkerID)
	if !ok {
		return
	}
	if strings.TrimSpace(in.CallID) == "" || strings.TrimSpace(in.RunID) == "" || in.RunID != taskRunID(task) {
		response.FailDef(c, errs.Forbidden)
		return
	}
	if len(in.Payload) > 256<<10 {
		response.FailDef(c, errs.RequestTooLarge)
		return
	}
	if err := tasks.RegisterTaskCall(c.Request.Context(), db.DB, task.ID, in.RunID, in.CallID, in.Kind,
		timeSeconds(in.TTLSec), in.Payload); err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true})
}

// workerTaskEvents POST /worker/tasks/:id/events
//
// 事件经统一 WS 通道转发（chat → 用户流，其余 → 项目任务通道）。
func workerTaskEvents(c *gin.Context) {
	var in struct {
		WorkerID string        `json:"workerId"`
		Events   []workerEvent `json:"events"`
	}
	if !jsonBody(c, &in) {
		return
	}
	task, ok := loadWorkerTaskOwned(c, in.WorkerID)
	if !ok {
		return
	}
	if len(in.Events) > 64 {
		response.FailDef(c, errs.RequestTooLarge)
		return
	}
	// 第一遍：全部校验通过才发布，避免旧实现「边发边校验」导致半批已广播。
	lastSeq := float64(0)
	for index, item := range in.Events {
		channel := strings.TrimSpace(item.Channel)
		if _, allowed := canvasEventChannels[channel]; !allowed {
			response.FailDefMsg(c, errs.InvalidParam, "不支持的事件频道："+channel)
			return
		}
		if channel != EventAgent {
			continue
		}
		seq, hasSeq, err := validateAgentWorkerEvent(task, item.Data)
		if err != nil {
			response.FailDefMsg(c, errs.InvalidParam, fmt.Sprintf("第 %d 条助手事件非法：%v", index+1, err))
			return
		}
		if hasSeq {
			if lastSeq > 0 && seq <= lastSeq {
				response.FailDefMsg(c, errs.InvalidParam, "助手事件 seq 必须随批次严格递增")
				return
			}
			lastSeq = seq
		}
	}
	// 第二遍：校验全部通过后统一发布。
	for _, item := range in.Events {
		publishCanvasEvent(task.CreatedBy, task.ProjectID, strings.TrimSpace(item.Channel), item.Data)
	}
	response.OK(c, gin.H{"accepted": len(in.Events)})
}

// validateAgentWorkerEvent 校验 agent 信封归属与 seq；不修改/不理解事件业务语义。
func validateAgentWorkerEvent(task *model.CanvasTask, data any) (seq float64, hasSeq bool, err error) {
	envelope, ok := data.(map[string]any)
	if !ok {
		return 0, false, fmt.Errorf("信封不是对象")
	}
	runID, _ := envelope["runId"].(string)
	sessionFile, _ := envelope["sessionFile"].(string)
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(sessionFile) == "" {
		return 0, false, fmt.Errorf("缺少 runId/sessionFile")
	}
	if runID != taskRunID(task) {
		return 0, false, fmt.Errorf("runId 与任务不一致")
	}
	if sessionFile != taskSessionFile(task) {
		return 0, false, fmt.Errorf("sessionFile 与任务不一致")
	}
	event, ok := envelope["event"].(map[string]any)
	if !ok {
		return 0, false, fmt.Errorf("event 不是对象")
	}
	if eventType, _ := event["type"].(string); strings.TrimSpace(eventType) == "" {
		return 0, false, fmt.Errorf("event.type 为空")
	}
	rawSeq, present := envelope["seq"]
	if !present || rawSeq == nil {
		// 旧 worker 无 seq：legacy 受理。
		return 0, false, nil
	}
	value, ok := rawSeq.(float64)
	if !ok || value <= 0 || math.Trunc(value) != value || value > 9007199254740991 {
		return 0, false, fmt.Errorf("seq 必须为正整数")
	}
	return value, true, nil
}

// taskSessionFile 从任务参数读取会话文件名（落库在顶层 sessionFile）。
func taskSessionFile(task *model.CanvasTask) string {
	if task == nil || len(task.Params) == 0 {
		return ""
	}
	var params map[string]any
	if json.Unmarshal(task.Params, &params) != nil {
		return ""
	}
	if v, ok := params["sessionFile"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if input, ok := params["input"].(map[string]any); ok {
		if v, ok := input["sessionFile"].(string); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// taskRunID 从任务参数读取客户端运行标识（runId / requestId）。
func taskRunID(task *model.CanvasTask) string {
	if task == nil || len(task.Params) == 0 {
		return ""
	}
	var params map[string]any
	if json.Unmarshal(task.Params, &params) != nil {
		return ""
	}
	if v, ok := params["runId"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if v, ok := params["requestId"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if v, ok := params["taskId"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return ""
}

func timeSeconds(sec int) time.Duration {
	if sec <= 0 {
		return 0
	}
	return time.Duration(sec) * time.Second
}
