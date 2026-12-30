package canvasapi

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"go.uber.org/zap"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/tasks"
	"lingdong-api/internal/db"
	"lingdong-api/internal/gateway"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/usermodel"
)

// 本文件实现助手运行的创建/停止、提问与画布结果回填、未决调用补齐。
//
// 会话 CRUD、command/queue/steer/branch 等要求**同步拿到 worker 返回值**的端点在
// `agent_session.go`（走 `canvas_calls` 同步调用通道），不在这里。

// agentRunInput 是助手一轮的入参快照（与共享契约 AgentRunInput 字段一致）。
type agentRunInput struct {
	Prompt            string          `json:"prompt"`
	SessionFile       string          `json:"sessionFile"`
	CanvasID          string          `json:"canvasId"`
	AgentID           string          `json:"agentId"`
	SkillID           string          `json:"skillId"`
	RunID             string          `json:"runId"`
	ExpectedRunID     string          `json:"expectedRunId"`
	EntryID           string          `json:"entryId"`
	EntryExplicit     bool            `json:"entryExplicit,omitempty"`
	ProviderID        string          `json:"providerId"`
	ModelID           string          `json:"modelId"`
	ThinkingLevel     string          `json:"thinkingLevel"`
	Attachments       json.RawMessage `json:"attachments"`
	Mentions          json.RawMessage `json:"mentions"`
	StreamingBehavior string          `json:"streamingBehavior"`
	GoalStart         json.RawMessage `json:"goalStart"`
	StreamVersion     int             `json:"streamVersion"`
}

func (in agentRunInput) toMap(runID, sessionFile string) gin.H {
	out := gin.H{
		"prompt": in.Prompt, "sessionFile": sessionFile, "canvasId": in.CanvasID,
		"agentId": in.AgentID, "skillId": in.SkillID, "runId": runID,
		"expectedRunId": in.ExpectedRunID, "entryId": in.EntryID,
		"entryExplicit": in.EntryExplicit,
		"providerId":    in.ProviderID, "modelId": in.ModelID,
		"thinkingLevel": in.ThinkingLevel, "attachments": rawOrNull(in.Attachments),
		"mentions": rawOrNull(in.Mentions), "streamingBehavior": in.StreamingBehavior,
		"goalStart": rawOrNull(in.GoalStart),
	}
	if in.StreamVersion == 2 {
		out["streamVersion"] = 2
	}
	return out
}

var agentRunIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// failAgentInternal 记录助手 500 的底层原因后回统一信封。
//
// 不记日志时调用方只看到 internal_error，而任务表也不会留下任何痕迹，
// 根因无处可查；这里带上 request_id、阶段与 runId/sessionFile。
func failAgentInternal(c *gin.Context, stage, runID, sessionFile string, err error) {
	logger.L().Error("助手运行失败",
		zap.String("request_id", gateway.RequestIDOf(c)),
		zap.String("stage", stage),
		zap.String("run_id", runID),
		zap.String("session_file", sessionFile),
		zap.Error(err))
	response.FailDef(c, errs.Internal)
}

// agentIDValid 拒绝 `.`/`..`：它们在正则字符集内，但作为对话标识没有意义，
// 且容易在路径拼接时退化成分隔符。
func agentIDValid(value string) bool {
	return agentRunIDRE.MatchString(value) && value != "." && value != ".."
}

// agentRun POST /projects/:pid/agent/run
//
// 立即返回 `{runId, sessionFile}`（与桌面一致），正文走 WS `agent` 频道。
// run token 不再写进 payload：执行前由 worker 调 `/jobs/:id/context` 临时签发。
func agentRun(c *gin.Context) {
	uid := c.GetUint64("user_id")
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	if _, ok := authorizeProjectGeneration(c, acc); !ok {
		return
	}
	p := acc.Project
	if !workerCapabilityOnline("agent") {
		response.FailDef(c, errs.CanvasWorkerUnavailable)
		return
	}
	var in agentRunInput
	if !jsonBody(c, &in) {
		return
	}
	if len(in.Prompt) > 100_000 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if !rawGoalStartEmpty(in.GoalStart) && !hasAgentGoalStart(in.GoalStart) {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	// 消息语义（空正文、隐藏恢复、附件/提及组合）统一由运行时判定，边界只做结构校验。
	if len(in.Attachments) > 2<<20 || len(in.Mentions) > 256<<10 {
		response.FailDef(c, errs.InvalidParam)
		return
	}

	runID := strings.TrimSpace(in.RunID)
	if runID == "" {
		runID = ulid.New()
	}
	sessionFile := strings.TrimSpace(in.SessionFile)
	if sessionFile == "" {
		sessionFile = runID + ".jsonl"
	}
	if !agentIDValid(runID) || !agentIDValid(sessionFile) ||
		strings.ContainsAny(sessionFile, `/\`) || strings.Contains(sessionFile, "..") {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	// 列宽护栏：runId 最长 64、sessionFile 最长 128。
	// 超长直接 400，避免变成落库时的 500（调用方只能看到 internal_error）。
	if len(runID) > 64 || len(sessionFile) > 128 {
		response.FailDefMsg(c, errs.InvalidParam, "运行标识过长")
		return
	}

	explicitModel := strings.TrimSpace(in.EntryID) != ""
	entry, entryErr := resolveAgentEntry(c.Request.Context(), uid, p.ID, in.EntryID, in.ProviderID, in.ModelID, false)
	if entryErr != nil {
		failAgentEntry(c, entryErr)
		return
	}
	in.EntryID = entry.ID
	in.EntryExplicit = explicitModel
	in.ProviderID = entry.VendorID
	in.ModelID = entry.ModelID

	active, activeErr := findActiveAgentRun(c.Request.Context(), p.ID, sessionFile)
	if activeErr != nil {
		failAgentInternal(c, "active_query", runID, sessionFile, activeErr)
		return
	}
	hasActive := active != nil

	streaming := strings.TrimSpace(in.StreamingBehavior)
	if streaming != "" {
		if !hasActive || active.Status != model.CanvasTaskStatusRunning {
			response.FailDefMsg(c, errs.CanvasAgentBusy, "当前回复已结束，请重新发送消息")
			return
		}
		activeRunID := taskRunID(active)
		if expected := strings.TrimSpace(in.ExpectedRunID); expected != "" && expected != activeRunID {
			response.FailDefMsg(c, errs.CanvasAgentBusy, "当前任务已变化或正在停止，请刷新对话后重试")
			return
		}
		body, marshalErr := json.Marshal(gin.H{"input": in.toMap(activeRunID, sessionFile)})
		if marshalErr != nil {
			failAgentInternal(c, "stream_marshal", activeRunID, sessionFile, marshalErr)
			return
		}
		if err := tasks.EnqueueTaskMessage(c.Request.Context(), db.DB, active.ID, activeRunID,
			"agent-input", body, 10*time.Minute); err != nil {
			failAgentInternal(c, "stream_enqueue", activeRunID, sessionFile, err)
			return
		}
		response.OK(c, gin.H{"runId": activeRunID, "sessionFile": sessionFile})
		return
	}
	if hasActive {
		response.FailDef(c, errs.CanvasAgentBusy)
		return
	}

	// 同项目内 runId 必须唯一：邮箱/事件都按 runId 路由，重号会把两轮响应混在一起。
	duplicate, dupErr := findActiveAgentRunByRunID(c.Request.Context(), p.ID, runID)
	if dupErr != nil {
		failAgentInternal(c, "duplicate_query", runID, sessionFile, dupErr)
		return
	}
	if duplicate != nil {
		response.FailDef(c, errs.CanvasAgentBusy)
		return
	}

	params := map[string]any{
		"input": in.toMap(runID, sessionFile), "runId": runID, "sessionFile": sessionFile,
	}
	if _, _, err := taskService().CreateTask(c.Request.Context(), uid, p, acc.Role, tasks.CreateTaskInput{
		Kind: model.CanvasTaskKindAgentRun, Params: params,
	}); err != nil {
		// 并发下先查后建仍可能竞争，正确性由两条部分唯一索引兜底；
		// 仅在本创建路径按 SQLSTATE 23505 + 约束名映射为 busy，不改通用 CreateTask 语义。
		if isAgentActiveConflict(err) {
			response.FailDef(c, errs.CanvasAgentBusy)
			return
		}
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"runId": runID, "sessionFile": sessionFile})
	KickCanvasTasks(context.Background())
}

// resolveAgentEntry 解析本轮使用的模型条目。
//
// 显式 entryId：必须就是它且可用，否则返回可执行错误 —— 不再静默按 provider/model →
// 用户路由链 → 首个可用 → 云端兜底替换（那会让「选中的模型」变成「另一个模型跑完」）。
// 未指定 entryId：沿用渲染层口径（provider/model → 路由链 → 云端兜底），
// 每一层都过同一个可用判据，且**只认云端条目**（历史非云端条目不得再被选中）。
//
// 只返回条目（不含密钥）；worker 用 run token 走网关。
func resolveAgentEntry(
	ctx context.Context,
	uid uint64,
	projectID, entryID, providerID, modelID string,
	requireVision bool,
) (usermodel.ModelEntry, error) {
	entryID = strings.TrimSpace(entryID)
	/*
	 * 自定义模型（BYOK）已整体清退：助手/白模预演只接受平台云端模型。
	 * 非云端条目按「不可用」处理（而不是静默换成云端兜底）—— 换模型会换计费方。
	 */
	if entryID != "" {
		resolved, err := usermodel.Resolve(ctx, uid, entryID)
		if err != nil || resolved == nil || !resolved.IsCloud || !agentEntryUsable(resolved.Entry, requireVision) {
			if requireVision && err == nil && resolved != nil && agentEntryUsable(resolved.Entry, false) {
				return usermodel.ModelEntry{}, errAgentEntryNoVision
			}
			// 选中的是已清退的自定义模型：与「不可用」分开，回同一个错误码（前端同名）。
			if usermodel.IsRetiredEntry(ctx, uid, entryID) {
				return usermodel.ModelEntry{}, errs.CustomModelRetired
			}
			return usermodel.ModelEntry{}, errAgentEntryUnusable
		}
		return resolved.Entry, nil
	}
	if strings.TrimSpace(modelID) != "" {
		if resolved, err := usermodel.ResolveByProviderModel(ctx, uid, providerID, modelID); err == nil &&
			resolved != nil && resolved.IsCloud && agentEntryUsable(resolved.Entry, requireVision) {
			return resolved.Entry, nil
		}
	}
	// 项目默认 → 用户路由 → 服务端默认 → 自动首个可用，与媒体共用同一回退顺序；
	// 助手路径保留 Load 失败直接返回错误的既有语义。
	snap, err := usermodel.Load(ctx, uid)
	if err != nil {
		return usermodel.ModelEntry{}, err
	}
	if resolved, ok := selectModelFallback(
		projectCanvasDefault(ctx, uid, projectID, "assistant"),
		snap.Routing["llm"],
		pricingDefaultForSlot("assistant"),
		func(id string) (*usermodel.Resolved, bool) { return resolveCloudEntryID(ctx, uid, id) },
		func(entry usermodel.ModelEntry) bool { return agentEntryUsable(entry, requireVision) },
		func() []usermodel.ModelEntry {
			all, err := usermodel.CloudModels()
			if err != nil {
				return nil
			}
			return all
		},
	); ok {
		return resolved.Entry, nil
	}
	return usermodel.ModelEntry{}, errs.CanvasAgentModelMissing
}

// 显式选中的模型不可用时的可执行错误（文案与渲染层 `previz/service.ts` 的 resolveEntry 对齐）。
var (
	errAgentEntryUnusable = errors.New("所选模型不可用、未开启工具调用或不支持对话，请重新选择")
	errAgentEntryNoVision = errors.New("所选模型不支持图片输入，请移除参考图或更换模型")
	errAgentEntryNoAudio  = errors.New("所选模型不支持音频输入，请更换支持音频输入的模型")
)

// failAgentEntry 把模型解析失败映射成响应：显式选中不可用时带上可执行的下一步。
func failAgentEntry(c *gin.Context, err error) {
	if errors.Is(err, errs.CustomModelRetired) {
		response.FailDef(c, errs.CustomModelRetired)
		return
	}
	if errors.Is(err, errAgentEntryUnusable) || errors.Is(err, errAgentEntryNoVision) || errors.Is(err, errAgentEntryNoAudio) {
		response.FailDefMsg(c, errs.CanvasAgentModelMissing, err.Error())
		return
	}
	response.FailDef(c, errs.CanvasAgentModelMissing)
}

// agentEntryUsable 是「这条模型能不能跑助手/白模」的判据：
// 启用 + 能力 llm（+ 需要图片输入时平台契约声明了图片输入）。
//
// 自定义模型（BYOK）已清退：云端条目由契约现算、不带 `Dialect`/`Capabilities`，
// 原「契约关闭 tools」「对话协议可用」两条判据对云端条目恒不生效（执行节点网关只有
// OpenAI chat/completions，上游协议由平台渠道适配器处理；平台契约也没有 tools 字段），
// 一并删除，避免留下永远为真的死判据。
func agentEntryUsable(entry usermodel.ModelEntry, requireVision bool) bool {
	if !entry.Enabled || entry.Capability != "llm" {
		return false
	}
	if requireVision && !agentEntryVisionCapable(entry) {
		return false
	}
	return true
}

// agentEntryVisionCapable 判图片输入：云端条目不落用户配置，只读平台契约
// （`capabilities.llm.inputs.image`）。
func agentEntryVisionCapable(entry usermodel.ModelEntry) bool {
	if db.DB == nil {
		return false
	}
	element := agentContractModel(entry)
	return element != nil && element.Capabilities.Llm != nil && element.Capabilities.Llm.Inputs != nil &&
		element.Capabilities.Llm.Inputs.Image != nil && *element.Capabilities.Llm.Inputs.Image
}

// agentEntryAudioCapable 判音频输入：只读平台契约 `capabilities.llm.inputs.audio`。
func agentEntryAudioCapable(entry usermodel.ModelEntry) bool {
	if db.DB == nil {
		return false
	}
	element := agentContractModel(entry)
	return element != nil && element.Capabilities.Llm != nil && element.Capabilities.Llm.Inputs != nil &&
		element.Capabilities.Llm.Inputs.Audio != nil && *element.Capabilities.Llm.Inputs.Audio
}

// chatEntryUsable 是聊天路径的可用性判据：保留 agentEntryUsable 原语义，再叠加音频输入要求，
// 避免影响 modelpolicy/previz 等只关心图片输入的调用方。
func chatEntryUsable(entry usermodel.ModelEntry, requireVision, requireAudio bool) bool {
	if !agentEntryUsable(entry, requireVision) {
		return false
	}
	if requireAudio && !agentEntryAudioCapable(entry) {
		return false
	}
	return true
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// isAgentActiveConflict 仅识别两条活跃助手部分唯一索引冲突。
func isAgentActiveConflict(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return false
	}
	return pgErr.ConstraintName == "uq_canvas_tasks_agent_session_active" ||
		pgErr.ConstraintName == "uq_canvas_tasks_agent_run_active"
}

// agentStop POST /projects/:pid/agent/stop
//
// 投 `stop` 消息（运行中）或直接置取消（未领取），与 ffmpeg 取消同一套语义。
func agentStop(c *gin.Context) {
	uid := c.GetUint64("user_id")
	// 停止属于运行控制：只要求项目编辑权，不依赖当前成员生成策略。
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapEdit)
	if !ok {
		return
	}
	p := acc.Project
	var in struct {
		RunIDs []string `json:"runIds"`
	}
	if !jsonBody(c, &in) {
		return
	}
	for _, raw := range in.RunIDs {
		runID := strings.TrimSpace(raw)
		if runID == "" {
			continue
		}
		if err := taskStopByRun(c.Request.Context(), p.ID, model.CanvasTaskKindAgentRun, runID, uid); err != nil {
			failErr(c, err)
			return
		}
	}
	response.OK(c, gin.H{"ok": true})
}

// agentAnswer POST /projects/:pid/agent/answer —— 提问回填。
//
// 客户端只带 callId；服务端经 `canvas_task_calls` 反查 run，再投邮箱。
// 找不到（已过期/未登记）回 404：让前端显示「提问已失效」，而不是假装成功。
func agentAnswer(c *gin.Context) {
	agentReply(c, "answer")
}

// agentCanvasResult POST /projects/:pid/agent/canvas-result —— 画布操作结果回填。
func agentCanvasResult(c *gin.Context) {
	agentReply(c, "canvas-result")
}

// agentReply 是两条回填端点的共同实现（差别只在消息 kind）。
func agentReply(c *gin.Context, kind string) {
	// 提问/画布结果回填是运行中的交互控制：编辑者即可完成，不因策略关闭被锁死。
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapEdit)
	if !ok {
		return
	}
	p := acc.Project
	var in struct {
		CallID   string          `json:"callId"`
		Response json.RawMessage `json:"response"`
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
	body, marshalErr := json.Marshal(gin.H{"callId": callID, "response": rawOrNull(in.Response)})
	if marshalErr != nil {
		failAgentInternal(c, "reply_marshal", "", "", marshalErr)
		return
	}
	// 统一任务内核回调表（canvas_task_calls）。
	outcome, err := replyTaskCall(ctx, p.ID, model.CanvasTaskKindAgentRun, kind, callID, body)
	if err != nil {
		failAgentInternal(c, "reply_enqueue", "", "", err)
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
		response.FailDefMsg(c, errs.CanvasCallExpired, "提问或回调已过期，请重新发送")
		return
	case taskReplyFinished:
		response.FailDefMsg(c, errs.CanvasRunFinished, "该助手运行已结束，回调不再接受")
		return
	}
	response.FailDefMsg(c, errs.CanvasTaskNotFound, "回调已失效，请刷新对话后重试")
}

// agentPendingCalls GET /projects/:pid/agent/pending-calls
//
// 断线重连/刷新后补齐未决的画布调用与提问：事件原文由执行节点登记回调时一并落库，
// 已回填（`replied_at`）、已过期或作业已结束的调用不会出现在这里。
func agentPendingCalls(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	p := acc.Project
	calls := make([]gin.H, 0, 4)
	taskRows, err := pendingTaskCallsFor(c.Request.Context(), p.ID, model.CanvasTaskKindAgentRun)
	if err != nil {
		failAgentInternal(c, "pending_calls", "", "", err)
		return
	}
	for _, row := range taskRows {
		if row.Kind != "question" && row.Kind != "canvas" {
			continue
		}
		calls = append(calls, gin.H{
			"callId":      row.CallID,
			"runId":       row.RunID,
			"sessionFile": row.SessionFile,
			"kind":        row.Kind,
			"event":       row.Payload,
		})
	}
	response.OK(c, gin.H{"calls": calls})
}

// workerCapabilityOnline 判断某个能力是否有在线节点（与 host-capabilities 同一谓词）。
func workerCapabilityOnline(capability string) bool {
	return probeWorkerCapabilities().online(capability)
}

func rawOrNull(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return raw
}

// rawGoalStartEmpty 判断 goalStart 是否未提供（缺失或 null）。
func rawGoalStartEmpty(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	return strings.TrimSpace(string(raw)) == "null"
}

// hasAgentGoalStart 校验 goalStart 形状：对象 {id 非空字符串, revision 正整数}。
func hasAgentGoalStart(raw json.RawMessage) bool {
	if rawGoalStartEmpty(raw) {
		return false
	}
	var ref struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
	}
	if json.Unmarshal(raw, &ref) != nil {
		return false
	}
	return strings.TrimSpace(ref.ID) != "" && ref.Revision > 0
}
