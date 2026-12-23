package canvasapi

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/canvasjob"
	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/events"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
)

// 本文件把「需要返回值」的助手端点接到同步调用通道上。
//
// 为什么不能由 Go 自己实现：会话是 pi `SessionManager` 的语义（parentId/branch/
// 队列快照），Go 复刻一份就等于第二真相源。这里只做透传：请求体 → worker →
// 原样回传返回值，服务端不理解也不改写内容。

const (
	// agentAccessRead：共享会话只读（viewer 可读，D3）。
	agentAccessRead = iota
	// agentAccessWrite：会话管理写（不扣生成配额，但需通过统一成员生成策略授权，viewer 拒绝）。
	agentAccessWrite
)

// agentSessionCall 是通用透传：`op` 决定 worker 侧分派，payload 原样带过去。
func agentSessionCall(c *gin.Context, op string, payload gin.H, access int) {
	uid := c.GetUint64("user_id")
	// 会话管理属于项目写操作：用 CapEdit 区分 viewer，不再依赖成员生成策略开关。
	capability := acl.CapRead
	if access == agentAccessWrite {
		capability = acl.CapEdit
	}
	acc, ok := projectAccess(c, c.Param("pid"), capability)
	if !ok {
		return
	}
	p := acc.Project
	if !workerCapabilityOnline("agent") {
		response.FailDef(c, errs.CanvasWorkerUnavailable)
		return
	}
	body, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	call, err := canvasjob.CreateCall(c.Request.Context(), db.DB, uid, p.ID, op, body)
	if err != nil {
		if errors.Is(err, canvasjob.ErrSessionBusy) {
			response.FailDef(c, errs.CanvasSessionBusy)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	result, errorCode, waitErr := canvasjob.WaitCall(c.Request.Context(), db.DB, call.ID)
	if waitErr != nil {
		if waitErr == canvasjob.ErrCallTimeout {
			response.FailDef(c, errs.CanvasWorkerUnavailable)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	if errorCode != "" {
		logger.L().Warn("画布助手同步调用失败", zap.String("request_id", c.GetHeader("X-Request-Id")), zap.String("error_code", errorCode))
		failAgentSessionError(c, result)
		return
	}
	// 会话元数据写操作：发一次结构化会话事件，其他端局部更新列表/当前会话，不广播通用 path 事件。
	if sessionMetaActionOf(op) != "" {
		var probe struct {
			File string `json:"file"`
		}
		_ = json.Unmarshal(body, &probe)
		file := strings.TrimSpace(probe.File)
		action := sessionMetaActionOf(op)
		_ = db.DB.Transaction(func(tx *gorm.DB) error {
			_, enqueueErr := events.Enqueue(tx, p.ID, "", events.EventProjectionChanged, map[string]any{
				"event": "agent_session_changed", "category": "agent-session",
				"action": action, "file": file,
			})
			return enqueueErr
		})
	}
	// 原样透传：返回值形状由 worker（pi 语义）决定，Go 不重新序列化。
	response.OK(c, jsonRawMessage(result))
}

// agentSessionErrorDef 业务状态到错误定义的唯一映射；未知状态按执行节点不可用处理。
func agentSessionErrorDef(status int) errs.Def {
	switch status {
	case 400:
		return errs.CanvasAgentInvalid
	case 404:
		return errs.CanvasAgentNotFound
	case 409:
		return errs.CanvasAgentConflict
	default:
		return errs.CanvasWorkerUnavailable
	}
}

// failAgentSessionError 将 worker 结构化业务错误还原为对应 HTTP 状态；未知错误仍按不可用处理。
func failAgentSessionError(c *gin.Context, result []byte) {
	var payload struct {
		Error *struct {
			Status  int    `json:"status"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(result, &payload); err != nil || payload.Error == nil {
		response.FailDef(c, errs.CanvasWorkerUnavailable)
		return
	}
	def := agentSessionErrorDef(payload.Error.Status)
	msg := strings.TrimSpace(payload.Error.Message)
	if msg == "" {
		response.FailDef(c, def)
		return
	}
	response.FailDefMsg(c, def, msg)
}

func sessionMetaActionOf(op string) string {
	switch op {
	case "session.create":
		return "create"
	case "session.rename":
		return "rename"
	case "session.remove":
		return "remove"
	case "session.branch":
		return "branch"
	case "session.deleteMessage":
		return "delete-message"
	case "session.command":
		return "command"
	default:
		return ""
	}
}

// fileParamOf 取路径里的会话文件名（GET/PATCH/DELETE 共用）。
func fileParamOf(c *gin.Context) string {
	file := strings.TrimSpace(c.Param("file"))
	if file == "" || strings.ContainsAny(file, `/\`) || strings.Contains(file, "..") {
		return ""
	}
	return file
}

// ---- 会话 CRUD ----

func agentConversationCreate(c *gin.Context) {
	agentSessionCall(c, "session.create", gin.H{}, agentAccessWrite)
}

func agentConversationList(c *gin.Context) {
	agentSessionCall(c, "session.list", gin.H{}, agentAccessRead)
}

func agentConversationGet(c *gin.Context) {
	file := fileParamOf(c)
	if file == "" {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	agentSessionCall(c, "session.get", gin.H{"file": file}, agentAccessRead)
}

func agentConversationRename(c *gin.Context) {
	file := fileParamOf(c)
	if file == "" {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	if rejectIfSessionRunning(c, file) {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !jsonBody(c, &in) {
		return
	}
	agentSessionCall(c, "session.rename", gin.H{"file": file, "name": in.Name}, agentAccessWrite)
}

func agentConversationRemove(c *gin.Context) {
	file := fileParamOf(c)
	if file == "" {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	if rejectIfSessionRunning(c, file) {
		return
	}
	agentSessionCall(c, "session.remove", gin.H{"file": file}, agentAccessWrite)
}

// ---- 运行控制 / 队列 ----

func agentCommand(c *gin.Context) {
	var in struct {
		File    string          `json:"file"`
		Command json.RawMessage `json:"command"`
	}
	if !jsonBody(c, &in) {
		return
	}
	agentSessionCall(c, "session.command", gin.H{"file": in.File, "command": rawOrNil(in.Command)}, agentAccessWrite)
}

func agentQueue(c *gin.Context) {
	var in struct {
		File  string `json:"file"`
		RunID string `json:"runId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	agentSessionCall(c, "session.queue", gin.H{"file": in.File, "runId": in.RunID}, agentAccessWrite)
}

func agentSteer(c *gin.Context) {
	var in struct {
		File      string `json:"file"`
		RunID     string `json:"runId"`
		MessageID string `json:"messageId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	agentSessionCall(c, "session.steer", gin.H{"file": in.File, "runId": in.RunID, "messageId": in.MessageID}, agentAccessWrite)
}

func agentEditQueued(c *gin.Context) {
	var in struct {
		File      string `json:"file"`
		RunID     string `json:"runId"`
		MessageID string `json:"messageId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	agentSessionCall(c, "session.editQueued", gin.H{"file": in.File, "runId": in.RunID, "messageId": in.MessageID}, agentAccessWrite)
}

func agentDeleteQueued(c *gin.Context) {
	var in struct {
		File      string `json:"file"`
		RunID     string `json:"runId"`
		MessageID string `json:"messageId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	agentSessionCall(c, "session.deleteQueued", gin.H{"file": in.File, "runId": in.RunID, "messageId": in.MessageID}, agentAccessWrite)
}

func agentDeleteMessage(c *gin.Context) {
	var in struct {
		File     string   `json:"file"`
		ReplyTo  string   `json:"replyTo"`
		EntryIDs []string `json:"entryIds"`
	}
	if !jsonBody(c, &in) {
		return
	}
	if rejectIfSessionRunning(c, in.File) {
		return
	}
	agentSessionCall(c, "session.deleteMessage", gin.H{"file": in.File, "replyTo": in.ReplyTo, "entryIds": in.EntryIDs}, agentAccessWrite)
}

func agentBranch(c *gin.Context) {
	var in struct {
		File      string `json:"file"`
		MessageID string `json:"messageId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	if rejectIfSessionRunning(c, in.File) {
		return
	}
	agentSessionCall(c, "session.branch", gin.H{"file": in.File, "messageId": in.MessageID}, agentAccessWrite)
}

// agentSkills GET /projects/:pid/agent/skills?agentId= —— 技能菜单。
//
// 技能池硬边界：只返回该智能体 `skills` 声明的可用技能（框架技能由宿主常驻注入，不进池）。
// `name` 必须与运行时清单的主键一致：内置用 slug，市场用 `user:<slug>`；
// 作用域与启停已由 `buildAgentSkills` 判定，这里不再重复过滤。
func agentSkills(c *gin.Context) {
	if _, ok := projectAccess(c, c.Param("pid"), acl.CapRead); !ok {
		return
	}
	userID := c.GetUint64("user_id")
	requested := strings.TrimSpace(c.Query("agentId"))
	agentID := requested
	if agentID == "" {
		// 与桌面 runtime.skills 同口径：未显式传 agentId 时用用户设置默认智能体，再回落内置默认。
		if settings, _, err := buildAgentSettings(c.Request.Context(), userID); err == nil {
			if canvas, ok := settings["canvas"].(map[string]any); ok {
				if value, ok := canvas["assistantAgentId"].(string); ok {
					agentID = strings.TrimSpace(value)
				}
			}
		}
	}
	if agentID == "" {
		agentID = defaultAgentID
	}
	agent, found, err := agentForID(userID, agentID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if !found && requested == "" && agentID != defaultAgentID {
		agentID = defaultAgentID
		agent, found, err = agentForID(userID, agentID)
		if err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
	}
	if !found {
		response.FailDefMsg(c, errs.NotFound, "智能体不存在："+agentID)
		return
	}
	skills, err := buildAgentSkills(c.Request.Context(), userID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, filterAgentSkillPool(skills, agent))
}

// filterAgentSkillPool 是按智能体技能池过滤的核心逻辑（抽出便于单测）。
func filterAgentSkillPool(skills []agentSkillContext, agent agentManifestWire) []gin.H {
	allowed := make(map[string]struct{}, len(agent.Skills))
	for _, slug := range agent.Skills {
		if clean := strings.TrimSpace(slug); clean != "" {
			allowed[clean] = struct{}{}
		}
	}
	out := make([]gin.H, 0, len(allowed))
	seen := make(map[string]struct{}, len(allowed))
	for _, skill := range skills {
		if strings.TrimSpace(skill.Kind) == "framework" {
			continue
		}
		if _, ok := allowed[skill.Slug]; !ok {
			continue
		}
		// 与运行时按 slug 解析一致：同名技能内置优先，不重复投影。
		if _, dup := seen[skill.Slug]; dup {
			continue
		}
		seen[skill.Slug] = struct{}{}
		id := skill.ID
		if strings.TrimSpace(id) == "" {
			id = "builtin:" + skill.Slug
			if skill.Source == "server" {
				id = "user:" + skill.Slug
			}
		}
		name := skill.Slug
		if skill.Source == "server" {
			name = "user:" + skill.Slug
		}
		row := gin.H{
			"id":          id,
			"slug":        skill.Slug,
			"name":        name,
			"displayName": skill.DisplayName,
			"description": skill.Description,
			"filePath":    "skills/" + skill.Slug + "/SKILL.md",
			"scope":       "global",
		}
		if skill.Kind != "" {
			row["kind"] = skill.Kind
		}
		if skill.Category != "" {
			row["category"] = skill.Category
		}
		if len(skill.Tags) > 0 {
			row["tags"] = skill.Tags
		}
		out = append(out, row)
	}
	return out
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func agentMention(c *gin.Context) {
	var in map[string]any
	if !jsonBody(c, &in) {
		return
	}
	agentSessionCall(c, "session.mention", gin.H{"query": in}, agentAccessRead)
}

// rejectIfSessionRunning 阻止运行中的对话被删除/分支/删消息。
//
// 会话文件由运行中的 pi SessionManager 持有；这些操作会截断或重建文件，
// 运行中的写入会与删除交错，表现为历史丢失或 JSONL 损坏。
func rejectIfSessionRunning(c *gin.Context, file string) bool {
	if strings.TrimSpace(file) == "" {
		return false
	}
	active, err := findActiveAgentRun(c.Request.Context(), c.Param("pid"), strings.TrimSpace(file))
	if err != nil || active == nil {
		return false
	}
	response.FailDefMsg(c, errs.CanvasAgentBusy, "对话正在运行，请先停止或等待完成")
	return true
}

// rawOrNil 让可选字段在 JSON 里保持 null（而不是空对象），与客户端入参一致。
func rawOrNil(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return raw
}
