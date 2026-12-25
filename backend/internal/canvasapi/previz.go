package canvasapi

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/tasks"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
)

// 本文件实现白模预演（previz）的用户端接口：run / stop / steer / tool-result / answer / pending-calls。
//
// 与助手同一套作业 + 邮箱 + 回调句柄模型，差别只有三处：
//  1. 作业类型是 `previz_run`，按 **nodeId** 互斥（桌面语义：同一节点同时只能有一个 Agent）；
//  2. 世界工具调用回填走 `previz-result` 消息（助手是 `canvas-result`）；
//  3. 事件频道是 `previz`，载荷固定 `{runId, nodeId, event}`。
//
// 大载荷一律引用化：参考图与工具结果里的图片/大文本由渲染层先落工作区，
// 这里只校验引用路径与声明大小，不接收内联 base64（内联上限 1 MiB）。

// 下面四条正则与 `validate` 是 TS 契约 `packages/shared/src/canvas/previz-agent.ts`
// （zod schema）与 `previz-refs.ts`（`PREVIZ_REF_PATH_PATTERN`）的**手抄孪生**：
// TS 是真相源，改动必须两边一起改，并由 `previz_limits_test.go` 的跨语言 golden 用例
// 钉住「同一组样本、同一组结论」。
var (
	previzRefPathRE     = regexp.MustCompile(`^assets/[A-Za-z0-9._-]{1,128}/previz-refs/[a-f0-9]{64}\.[a-z0-9]{1,10}$`)
	previzSha256RE      = regexp.MustCompile(`^[a-f0-9]{64}$`)
	previzToolNameRE    = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,63}$`)
	previzImageURLRE    = regexp.MustCompile(`^data:image/(png|jpeg|webp|gif);base64,[A-Za-z0-9+/]+={0,2}$`)
	previzThinkingLevel = map[string]struct{}{
		"off": {}, "minimal": {}, "low": {}, "medium": {}, "high": {}, "xhigh": {}, "max": {},
	}
)

// previzLimits 是白模预演链路在 Go 侧的**唯一**上限表（真相源见上方注释指向的 TS 契约）。
//
// 事件帧与回调原文两条上限由助手作业共用（`limits.maxEventBytes` 与登记回调时），
// 因此 `agent_context.go` / `worker_channel.go` 也只从这里读，不再各写一份 256 KiB。
var previzLimits = struct {
	PromptMaxChars      int
	MaxTools            int
	MaxHostTools        int
	MaxImages           int
	ImageMaxBytes       int64
	ImageTotalBytes     int64
	InlineMaxBytes      int64
	SteerMaxChars       int
	ToolDescMaxLen      int
	EventMaxBytes       int
	CallPayloadMaxBytes int
	ContextReserveBytes int
	CallMinTTL          time.Duration
	RunMaxDuration      time.Duration
}{
	PromptMaxChars:      200_000,
	MaxTools:            128,
	MaxHostTools:        32,
	MaxImages:           16,
	ImageMaxBytes:       8 << 20,
	ImageTotalBytes:     64 << 20,
	InlineMaxBytes:      1 << 20,
	SteerMaxChars:       20_000,
	ToolDescMaxLen:      20_000,
	EventMaxBytes:       256 << 10,
	CallPayloadMaxBytes: 256 << 10,
	// ContextReserveBytes 是 worker 上下文里除入参外的预留（技能/设置/模型条目/令牌）。
	ContextReserveBytes: 256 << 10,
	// CallMinTTL 必须**大于**桥的 10 分钟超时并留余量：句柄先于桥失效时，浏览器回填必然 410。
	CallMinTTL: 15 * time.Minute,
	// RunMaxDuration 是单轮总时长上限（对应 TS `PREVIZ_TOTAL_TIMEOUT_MS`）：
	// run token 的有效期与它对齐，令牌不会比一轮活得更久。
	RunMaxDuration: 30 * time.Minute,
}

type previzRef struct {
	Path     string `json:"path"`
	MimeType string `json:"mimeType"`
	Bytes    int64  `json:"bytes"`
	Sha256   string `json:"sha256"`
}

type previzImage struct {
	Name    string     `json:"name"`
	DataURL string     `json:"dataUrl,omitempty"`
	Ref     *previzRef `json:"ref,omitempty"`
}

type previzTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// previzRunInput 与共享契约 `PrevizAgentRunInput` 字段一致（入参快照，不含密钥）。
type previzRunInput struct {
	NodeID           string        `json:"nodeId"`
	EntryID          string        `json:"entryId"`
	ProviderID       string        `json:"providerId"`
	ModelID          string        `json:"modelId"`
	ThinkingLevel    string        `json:"thinkingLevel"`
	SystemPrompt     string        `json:"systemPrompt"`
	Prompt           string        `json:"prompt"`
	Images           []previzImage `json:"images"`
	Tools            []previzTool  `json:"tools"`
	HostTools        []string      `json:"hostTools"`
	KilnTools        *bool         `json:"kilnTools"`
	StreamVersion    int           `json:"streamVersion"`
	RequestID        string        `json:"requestId"`
	ClientInstanceID string        `json:"clientInstanceId"`
}

func (in previzRunInput) toMap(runID string) gin.H {
	// 只下发契约里存在的键：执行节点用**严格 zod schema** 校验，
	// 多余键、null 或空串都会让整轮直接失败。
	out := gin.H{
		"nodeId": in.NodeID, "providerId": in.ProviderID, "modelId": in.ModelID,
		"systemPrompt": in.SystemPrompt, "prompt": in.Prompt, "tools": in.Tools,
	}
	if in.EntryID != "" {
		out["entryId"] = in.EntryID
	}
	if in.ThinkingLevel != "" {
		out["thinkingLevel"] = in.ThinkingLevel
	}
	if len(in.Images) > 0 {
		out["images"] = in.Images
	}
	if len(in.HostTools) > 0 {
		out["hostTools"] = in.HostTools
	}
	if in.KilnTools != nil {
		out["kilnTools"] = *in.KilnTools
	}
	if in.StreamVersion == 2 {
		out["streamVersion"] = 2
	}
	if strings.TrimSpace(in.RequestID) != "" {
		out["requestId"] = strings.TrimSpace(in.RequestID)
	}
	if strings.TrimSpace(in.ClientInstanceID) != "" {
		out["clientInstanceId"] = strings.TrimSpace(in.ClientInstanceID)
	}
	return out
}

// validate 与 `previzAgentRunInputSchema` 同口径：字段范围、工具名唯一、引用路径与大小。
func (in previzRunInput) validate() string {
	if nodeID := strings.TrimSpace(in.NodeID); nodeID == "" || len(nodeID) > 128 {
		return "节点标识无效"
	}
	if len(in.EntryID) > 256 || strings.TrimSpace(in.ProviderID) == "" || len(in.ProviderID) > 128 {
		return "模型标识无效"
	}
	if strings.TrimSpace(in.ModelID) == "" || len(in.ModelID) > 512 {
		return "模型标识无效"
	}
	if in.ThinkingLevel != "" {
		if _, ok := previzThinkingLevel[in.ThinkingLevel]; !ok {
			return "思考档位无效"
		}
	}
	if in.StreamVersion != 0 && in.StreamVersion != 2 {
		return "运行流协议版本无效"
	}
	if len(in.RequestID) > 128 || len(in.ClientInstanceID) > 128 {
		return "运行标识过长"
	}
	if strings.TrimSpace(in.SystemPrompt) == "" || len(in.SystemPrompt) > previzLimits.PromptMaxChars {
		return "系统提示词为空或过长"
	}
	if strings.TrimSpace(in.Prompt) == "" || len(in.Prompt) > previzLimits.PromptMaxChars {
		return "提示词为空或过长"
	}
	if len(in.Tools) == 0 || len(in.Tools) > previzLimits.MaxTools {
		return "世界工具数量超出范围"
	}
	names := make(map[string]struct{}, len(in.Tools))
	for _, tool := range in.Tools {
		if !previzToolNameRE.MatchString(tool.Name) {
			return "世界工具名称无效"
		}
		if _, dup := names[tool.Name]; dup {
			return "世界工具名称不能重复"
		}
		names[tool.Name] = struct{}{}
		if strings.TrimSpace(tool.Description) == "" || len(tool.Description) > previzLimits.ToolDescMaxLen {
			return "世界工具描述为空或过长"
		}
		var params struct {
			Type string `json:"type"`
		}
		if len(tool.Parameters) == 0 || json.Unmarshal(tool.Parameters, &params) != nil || params.Type != "object" {
			return "世界工具参数必须是 JSON Schema 对象"
		}
	}
	if len(in.HostTools) > previzLimits.MaxHostTools {
		return "宿主工具数量超出范围"
	}
	if len(in.Images) > previzLimits.MaxImages {
		return "参考图片最多 16 张"
	}
	var inline, referenced int64
	for _, image := range in.Images {
		if len(image.Name) > 200 {
			return "参考图片名称过长"
		}
		hasURL := image.DataURL != ""
		hasRef := image.Ref != nil
		if hasURL == hasRef {
			return "参考图片必须且只能提供 dataUrl 或 ref"
		}
		if hasURL {
			if !previzImageURLRE.MatchString(image.DataURL) {
				return "参考图片格式无效"
			}
			inline += int64((len(image.DataURL) * 3) / 4)
			continue
		}
		ref := image.Ref
		if !previzRefPathRE.MatchString(ref.Path) || !previzSha256RE.MatchString(ref.Sha256) {
			return "参考图片引用路径或哈希无效"
		}
		if strings.TrimSpace(ref.MimeType) == "" || len(ref.MimeType) > 128 {
			return "参考图片引用类型无效"
		}
		if ref.Bytes < 1 || ref.Bytes > previzLimits.ImageMaxBytes {
			return "参考图片引用大小超出范围"
		}
		referenced += ref.Bytes
	}
	if inline > previzLimits.InlineMaxBytes {
		return "内联参考图片合计超过 1 MiB，请改用引用"
	}
	if referenced > previzLimits.ImageTotalBytes {
		return "参考图片合计超过 64 MiB"
	}
	return ""
}

// previzRun POST /projects/:pid/previz/run
//
// 立即返回 `{runId}`（与桌面一致），事件走 WS `previz` 频道；
// run token 由 worker 领单后调 `/jobs/:id/context` 临时签发，不写进 payload。
func previzRun(c *gin.Context) {
	uid := c.GetUint64("user_id")
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	if _, ok := authorizeProjectGeneration(c, acc); !ok {
		return
	}
	p := acc.Project
	if !workerCapabilityOnline("previz") {
		response.FailDef(c, errs.CanvasWorkerUnavailable)
		return
	}
	var in previzRunInput
	if !jsonBody(c, &in) {
		return
	}
	if message := in.validate(); message != "" {
		response.FailDefMsg(c, errs.InvalidParam, message)
		return
	}

	entry, entryErr := resolveAgentEntry(c.Request.Context(), uid, p.ID, in.EntryID, in.ProviderID, in.ModelID, len(in.Images) > 0)
	if entryErr != nil {
		failAgentEntry(c, entryErr)
		return
	}
	in.EntryID = entry.ID
	in.ProviderID = entry.VendorID
	in.ModelID = entry.ModelID

	// 幂等重试：同一 requestId 已创建过任务则直接返回原 runId（响应丢失后重试不创建双 run）。
	if strings.TrimSpace(in.RequestID) != "" {
		var existing model.CanvasTask
		findErr := db.DB.WithContext(c.Request.Context()).
			Where("kind = ? AND project_id = ? AND params->'input'->>'requestId' = ?",
				model.CanvasTaskKindPrevizRun, p.ID, strings.TrimSpace(in.RequestID)).
			Order("created_at DESC, id DESC").First(&existing).Error
		if findErr == nil {
			payload := gin.H{"runId": taskRunID(&existing), "nodeId": in.NodeID}
			if existing.ModelEntryID != "" {
				payload["entryId"] = existing.ModelEntryID
			}
			response.OK(c, payload)
			return
		}
		if findErr != gorm.ErrRecordNotFound {
			failAgentInternal(c, "previz_idempotency_query", "", "", findErr)
			return
		}
	}
	// 同一节点同时只允许一个运行：应用层先查（给出可读错误）。
	activeStatus := []string{model.CanvasTaskStatusQueued, model.CanvasTaskStatusRunning}
	var active model.CanvasTask
	activeErr := db.DB.WithContext(c.Request.Context()).
		Where("kind = ? AND project_id = ? AND node_id = ? AND status IN ?",
			model.CanvasTaskKindPrevizRun, p.ID, in.NodeID, activeStatus).
		Order("created_at DESC, id DESC").First(&active).Error
	if activeErr == nil {
		response.FailDefMsg(c, errs.CanvasAgentBusy, "该白模预演节点已有 Agent 在运行，请先停止")
		return
	}
	if activeErr != nil && activeErr != gorm.ErrRecordNotFound {
		failAgentInternal(c, "previz_active_query", "", "", activeErr)
		return
	}

	runID := ulid.New()
	params := map[string]any{"input": in.toMap(runID), "runId": runID}
	payload, marshalErr := json.Marshal(params)
	if marshalErr != nil {
		failAgentInternal(c, "previz_payload_marshal", runID, "", marshalErr)
		return
	}
	// 领单前预检：worker 上下文上限只有 agentContextMaxBytes（1 MiB），入参快照必须给
	// 技能/设置/模型条目/令牌留出余量。超限直接 413。
	if len(payload) > agentContextMaxBytes-previzLimits.ContextReserveBytes {
		response.FailDefMsg(c, errs.RequestTooLarge, "白模预演入参超过执行上下文上限，请精简系统提示词或工具定义")
		return
	}
	// 预演会向项目写入运行文件：创建任务前做存储容量预检。
	if err := checkProjectStorageTaskGate(c.Request.Context(), p.ID); err != nil {
		failErr(c, err)
		return
	}
	if _, _, err := taskService().CreateTask(c.Request.Context(), uid, p, acc.Role, tasks.CreateTaskInput{
		NodeID: in.NodeID, Kind: model.CanvasTaskKindPrevizRun, Params: params,
	}); err != nil {
		failErr(c, err)
		return
	}
	metrics.Inc(metrics.NameCanvasPrevizRuns, "status", "queued")
	// 回传实际解析出的模型条目：调用方据此核对「选中的模型」没有被静默替换（未显式指定时也能看到实际用的是哪个）。
	response.OK(c, gin.H{"runId": runID, "nodeId": in.NodeID, "entryId": entry.ID})
	KickCanvasTasks(context.Background())
}

// previzStop POST /projects/:pid/previz/stop
//
// runId 走请求体而不是路径段：同一层同时存在静态段与通配段会让 gin 注册期行为依赖版本，
// 而 api-contract 记录的就是 body 形态。
func previzStop(c *gin.Context) {
	uid := c.GetUint64("user_id")
	// 停止属于运行控制：只要求项目编辑权，不依赖当前成员生成策略。
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapEdit)
	if !ok {
		return
	}
	p := acc.Project
	var in struct {
		RunID string `json:"runId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	runID := strings.TrimSpace(in.RunID)
	if runID == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if err := taskStopByRun(c.Request.Context(), p.ID, model.CanvasTaskKindPrevizRun, runID, uid); err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true})
}

// previzSteer POST /projects/:pid/previz/steer —— 生成途中把用户引导交给当前会话。
func previzSteer(c *gin.Context) {
	// 运行中引导属于交互控制：编辑者即可发送，不依赖当前成员生成策略。
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapEdit)
	if !ok {
		return
	}
	p := acc.Project
	var in struct {
		RunID string `json:"runId"`
		Text  string `json:"text"`
	}
	if !jsonBody(c, &in) {
		return
	}
	runID := strings.TrimSpace(in.RunID)
	if runID == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	text := strings.TrimSpace(in.Text)
	if text == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if len(text) > previzLimits.SteerMaxChars {
		response.FailDefMsg(c, errs.InvalidParam, "引导内容过长")
		return
	}
	body, marshalErr := json.Marshal(gin.H{"text": text})
	if marshalErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	// 新链路（统一任务内核）：运行/排队中的任务投 steer 消息。
	view, err := taskService().FindByRunID(c.Request.Context(), p.ID, model.CanvasTaskKindPrevizRun, runID)
	if err != nil {
		if errors.Is(err, errs.CanvasTaskNotFound) {
			response.FailDefMsg(c, errs.CanvasTaskNotFound, "该白模预演 Agent 已结束")
			return
		}
		failErr(c, err)
		return
	}
	if view.Status != model.CanvasTaskStatusQueued && view.Status != model.CanvasTaskStatusRunning {
		response.FailDefMsg(c, errs.CanvasTaskNotFound, "该白模预演 Agent 已结束")
		return
	}
	if err := tasks.EnqueueTaskMessage(c.Request.Context(), db.DB, view.ID, runID, "steer", body, 10*time.Minute); err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"ok": true})
}

// previzToolResult POST /projects/:pid/previz/tool-result —— 世界工具调用回填。
func previzToolResult(c *gin.Context) { previzReply(c, "previz-result") }

// previzAnswer POST /projects/:pid/previz/answer —— 提问回填。
func previzAnswer(c *gin.Context) { previzReply(c, "answer") }

// previzReply 是两条回填端点的共同实现（差别只在消息 kind）。
//
// 客户端只带 callId；服务端经 `canvas_task_calls` 反查 run，再投邮箱。
// 找不到（未登记）回 404；句柄已过期回 410、作业已终态回 409 —— 三者客户端动作不同，
// 不能合成一个码让前端一律当「刷新重试」。
func previzReply(c *gin.Context, kind string) {
	// 世界工具结果/提问回填是运行中的交互控制：编辑者即可完成，不因策略关闭被锁死。
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapEdit)
	if !ok {
		return
	}
	p := acc.Project
	var in struct {
		CallID   string          `json:"callId"`
		Response json.RawMessage `json:"response"`
		Result   json.RawMessage `json:"result"`
	}
	if !jsonBody(c, &in) {
		return
	}
	callID := strings.TrimSpace(in.CallID)
	if callID == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	ctx := c.Request.Context()
	body := gin.H{"callId": callID}
	if kind == "answer" {
		body["response"] = rawOrNull(in.Response)
	} else {
		// 工具结果整体透传（`PrevizCallResult`：result / error / cancelled），服务端不解释内容。
		body["response"] = rawOrNull(in.Result)
	}
	encoded, marshalErr := json.Marshal(body)
	if marshalErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	outcome, replyErr := replyTaskCall(ctx, p.ID, model.CanvasTaskKindPrevizRun, kind, callID, encoded)
	if replyErr != nil {
		failAgentInternal(c, "previz_reply_enqueue", "", "", replyErr)
		return
	}
	switch outcome {
	case taskReplyHandled:
		response.OK(c, gin.H{"ok": true})
		return
	case taskReplyDuplicate:
		response.OK(c, gin.H{"ok": true, "duplicate": true})
		return
	case taskReplyExpired:
		response.FailDefMsg(c, errs.CanvasCallExpired, "回调已过期，请重新发起")
		return
	case taskReplyFinished:
		response.FailDefMsg(c, errs.CanvasRunFinished, "该白模预演已结束，回调不再接受")
		return
	}
	response.FailDefMsg(c, errs.CanvasTaskNotFound, "回调已失效，请刷新后重试")
}

// previzPendingCalls GET /projects/:pid/previz/pending-calls
//
// WS 通道不重放：刷新/断线后靠这条补齐未决的世界工具调用与提问（`calls`），
// 以及各轮次的运行状态与终态事件原文（`runs`）。
func previzPendingCalls(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	p := acc.Project
	ctx := c.Request.Context()
	calls := make([]gin.H, 0, 4)
	taskRows, taskErr := pendingTaskCallsFor(ctx, p.ID, model.CanvasTaskKindPrevizRun)
	if taskErr != nil {
		failAgentInternal(c, "previz_pending_calls", "", "", taskErr)
		return
	}
	for _, row := range taskRows {
		kind := ""
		switch row.Kind {
		case "previz":
			kind = "previzCall"
		case "question":
			kind = "question"
		default:
			continue
		}
		calls = append(calls, gin.H{
			"callId": row.CallID,
			"runId":  row.RunID,
			"nodeId": row.NodeID,
			"kind":   kind,
			"event":  row.Payload,
		})
	}
	runViews := make([]gin.H, 0, 8)
	// 在飞全部 + 最近结束 8 条（10 分钟内）。
	active := []string{model.CanvasTaskStatusQueued, model.CanvasTaskStatusRunning}
	var taskRuns []model.CanvasTask
	if err := db.DB.WithContext(ctx).Where("kind = ? AND project_id = ? AND status IN ?",
		model.CanvasTaskKindPrevizRun, p.ID, active).
		Order("created_at DESC, id DESC").Find(&taskRuns).Error; err != nil {
		failAgentInternal(c, "previz_pending_runs", "", "", err)
		return
	}
	var finishedRuns []model.CanvasTask
	if err := db.DB.WithContext(ctx).Where("kind = ? AND project_id = ? AND status NOT IN ? AND finished_at >= ?",
		model.CanvasTaskKindPrevizRun, p.ID, active, time.Now().Add(-previzTerminalWindow)).
		Order("created_at DESC, id DESC").Limit(previzRunsLimit).Find(&finishedRuns).Error; err != nil {
		failAgentInternal(c, "previz_pending_runs", "", "", err)
		return
	}
	allTaskRuns := append(taskRuns, finishedRuns...)
	for _, run := range allTaskRuns {
		view := gin.H{
			"runId":  taskRunID(&run),
			"nodeId": run.NodeID,
			"status": previzRunStatus(run.Status),
		}
		if run.Status == model.CanvasTaskStatusFailed && run.ErrorMessage != "" {
			view["terminal"] = gin.H{"type": "error", "message": run.ErrorMessage}
		}
		runViews = append(runViews, view)
	}
	response.OK(c, gin.H{"calls": calls, "runs": runViews})
}

const (
	// previzRunsLimit 是「最近结束」的轮次上限（按创建时间倒序）。
	previzRunsLimit = 8
	// previzTerminalWindow 是终态轮次的保留窗口：结束 10 分钟内仍可从 pending-calls 取到终态。
	previzTerminalWindow = 10 * time.Minute
)

// previzRunStatus 把任务状态投影成客户端词表（`succeeded` → `finished`）。
func previzRunStatus(status string) string {
	if status == model.CanvasTaskStatusSucceeded {
		return "finished"
	}
	return status
}
