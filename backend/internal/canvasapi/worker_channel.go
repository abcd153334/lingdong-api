package canvasapi

import (
	"crypto/subtle"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/canvasjob"
	"lingdong-api/internal/collab/notify"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// WorkerAuth 校验执行面共享密钥（Bearer）。
//
// 未配置密钥时直接 503：内部通道绝不能「无密钥也放行」。
func WorkerAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		secret, err := canvasjob.WorkerSecret()
		if err != nil {
			response.FailDef(c, errs.CanvasWorkerUnavailable)
			c.Abort()
			return
		}
		raw := strings.TrimSpace(strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer "))
		if subtle.ConstantTimeCompare([]byte(raw), secret) != 1 {
			response.FailDef(c, errs.Unauthorized)
			c.Abort()
			return
		}
		c.Next()
	}
}

// RegisterWorkerChannel 挂载执行节点通道。
func RegisterWorkerChannel(g *gin.RouterGroup) {
	g.POST("/worker/register", workerRegister)
	// 会话同步调用（canvas_calls）：助手会话 CRUD/队列/引导走独立通道。
	g.POST("/worker/calls/claim", workerClaimCall)
	g.POST("/worker/calls/:id/result", workerCallResult)
	g.GET("/worker/projects/:pid/tree", workerTree)
	g.GET("/worker/projects/:pid/files", workerReadFile)
	g.PUT("/worker/projects/:pid/files", workerWriteFile)
	g.DELETE("/worker/projects/:pid/files", workerDeleteFile)
	g.POST("/worker/projects/:pid/artifacts", workerIngest)
	g.POST("/worker/abort", workerAbort)
	// 用户级长期记忆通道（worker 作业内读写服务端存储，跨实例/重建持久）。
	g.GET("/worker/memory", workerReadAssistantMemory)
	g.PUT("/worker/memory", workerSaveAssistantMemory)
	g.POST("/worker/memory/undo", workerUndoAssistantMemory)
	// 统一任务内核（canvas_tasks）worker 协议。
	registerTaskWorkerRoutes(g)
}

type workerRegisterInput struct {
	ID       string   `json:"id"`
	Addr     string   `json:"addr"`
	Version  string   `json:"version"`
	Protocol int      `json:"protocol"`
	Caps     []string `json:"caps"`
	Slots    int      `json:"slots"`
	Inflight int      `json:"inflight"`
}

func workerRegister(c *gin.Context) {
	var in workerRegisterInput
	if !jsonBody(c, &in) {
		return
	}
	if strings.TrimSpace(in.ID) == "" || strings.TrimSpace(in.Addr) == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	caps, _ := json.Marshal(in.Caps)
	inst := model.CanvasWorkerInstance{
		ID: in.ID, Addr: in.Addr, Version: in.Version, Protocol: in.Protocol,
		Caps: model.JSON(caps), Slots: in.Slots, Inflight: in.Inflight,
	}
	if err := canvasjob.Register(c.Request.Context(), db.DB, inst); err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"leaseTtl": int(canvasjob.LeaseTTL.Seconds()), "protocol": 2})
}

// workerClaimCall 领一条同步调用（会话 CRUD / queue / steer / command）。
//
// waitMs>0 时等待新调用入队（Redis 通知唤醒，超时返回 204），避免 worker 空闲退避拖慢会话操作。
func workerClaimCall(c *gin.Context) {
	var in struct {
		WorkerID string   `json:"workerId"`
		Ops      []string `json:"ops"`
		WaitMs   int      `json:"waitMs"`
	}
	if !jsonBody(c, &in) {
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
	if waitMs > 0 {
		var call *model.CanvasCall
		waitErr := notify.Wait(ctx, notify.CallAnyChannel(), time.Duration(waitMs)*time.Millisecond, func() (bool, error) {
			found, err := canvasjob.ClaimCall(ctx, db.DB, in.WorkerID, in.Ops)
			if err != nil {
				return false, err
			}
			if found != nil {
				call = found
				return true, nil
			}
			return false, nil
		})
		if waitErr != nil && !notify.IsTimeout(waitErr) && !strings.Contains(waitErr.Error(), "context canceled") {
			response.FailDef(c, errs.Internal)
			return
		}
		if call == nil {
			c.Status(204)
			return
		}
		response.OK(c, call)
		return
	}
	call, err := canvasjob.ClaimCall(ctx, db.DB, in.WorkerID, in.Ops)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if call == nil {
		c.Status(204)
		return
	}
	response.OK(c, call)
}

// workerCallResult 写回同步调用结果。
func workerCallResult(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var in struct {
		WorkerID  string          `json:"workerId"`
		Status    string          `json:"status"`
		Result    json.RawMessage `json:"result"`
		ErrorCode string          `json:"errorCode"`
	}
	if !jsonBody(c, &in) {
		return
	}
	status := strings.TrimSpace(in.Status)
	if status != model.CanvasCallDone && status != model.CanvasCallFailed {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if strings.TrimSpace(in.WorkerID) == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if err := canvasjob.FinishCall(c.Request.Context(), db.DB, id, in.WorkerID, status, in.Result, in.ErrorCode); err != nil {
		response.FailDefMsg(c, errs.Internal, err.Error())
		return
	}
	response.OK(c, gin.H{"ok": true})
}

func workerAbort(c *gin.Context) {
	var in struct {
		WorkerID string `json:"workerId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	// 优雅停机：清掉注册行，能力派生立刻反映「无在线节点」；在途任务等租约过期后自动回收。
	if err := db.DB.Where("id = ?", in.WorkerID).Delete(&model.CanvasWorkerInstance{}).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"ok": true})
}
