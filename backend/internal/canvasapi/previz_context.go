package canvasapi

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/assistantmemory"
	"lingdong-api/internal/canvasbuiltin"
	"lingdong-api/internal/canvasjob"
	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// 本文件实现白模预演的「不需要执行节点」的三类端点（宿主上下文 / 技能清单 / 技能读取），
// 以及执行节点领取 previz / kiln 作业时的上下文编译。
//
// 宿主上下文与技能都在服务端直接算：它们的真相是工作区文件、用户设置与内置资源，
// 让 worker 再跑一趟只会多一次往返和一类「两端不一致」的风险。

const previzHostContextMaxBytes = 20_000

// previzHostContext POST /projects/:pid/previz/host-context
//
// 全局长期记忆来自服务端用户级存储（与画布助手 worker 同一真相），按共享模板与预算注入；
// 内置工具「全局记忆」被停用时与桌面同口径不注入。
func previzHostContext(c *gin.Context) {
	uid := c.GetUint64("user_id")
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	p := acc.Project
	var in struct {
		NodeID string `json:"nodeId"`
	}
	if !jsonBody(c, &in) {
		return
	}
	agents := readWorkspaceTextFile(p.ID, "AGENTS.md", previzHostContextMaxBytes)
	settings, disabledTools, settingsErr := buildAgentSettings(c.Request.Context(), uid)
	if settingsErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	custom := ""
	if canvas, ok := settings["canvas"].(map[string]any); ok {
		if value, ok := canvas["agentSystemPrompt"].(string); ok {
			custom = strings.TrimSpace(value)
		}
	}
	memoryPrompt := ""
	if !containsString(disabledTools, "memory") {
		if doc, err := assistantmemory.Read(c.Request.Context(), uid); err == nil {
			memoryPrompt = renderAssistantMemoryPrompt(doc.Content)
		}
	}
	parts := make([]string, 0, 3)
	if agents != "" {
		parts = append(parts, "## 工作区 AGENTS.md（当前项目的约定，优先于全局规范）\n"+agents)
	}
	if memoryPrompt != "" {
		parts = append(parts, memoryPrompt)
	}
	if custom != "" {
		parts = append(parts, "## 用户自定义要求\n"+custom)
	}
	response.OK(c, strings.Join(parts, "\n\n"))
}

// previzSkills GET /projects/:pid/previz/skills —— 投影成 `PrevizAgentSkillInfo[]`。
func previzSkills(c *gin.Context) {
	uid := c.GetUint64("user_id")
	if _, ok := projectAccess(c, c.Param("pid"), acl.CapRead); !ok {
		return
	}
	skills, err := buildAgentSkills(c.Request.Context(), uid)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	out := make([]gin.H, 0, len(skills))
	seen := make(map[string]struct{}, len(skills))
	for _, item := range skills {
		// 菜单只展示可选域：与画布助手一致排除框架技能，并按 slug 去重（内置优先）。
		if strings.TrimSpace(item.Kind) == "framework" {
			continue
		}
		if _, dup := seen[item.Slug]; dup {
			continue
		}
		seen[item.Slug] = struct{}{}
		out = append(out, gin.H{
			"name":        item.Slug,
			"displayName": item.DisplayName,
			"description": item.Description,
			"filePath":    "skills/" + item.Slug + "/SKILL.md",
			"scope":       "global",
		})
	}
	response.OK(c, out)
}

// previzReadSkill POST /projects/:pid/previz/read-skill
func previzReadSkill(c *gin.Context) {
	uid := c.GetUint64("user_id")
	if _, ok := projectAccess(c, c.Param("pid"), acl.CapRead); !ok {
		return
	}
	var in struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if !jsonBody(c, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	clean, pathErr := normalizeRel(strings.TrimSpace(in.Path))
	if pathErr != nil || clean == "" {
		clean = "SKILL.md"
	}
	slug := strings.TrimPrefix(strings.TrimPrefix(name, "builtin:"), "user:")
	skills, skillsErr := buildAgentSkills(c.Request.Context(), uid)
	if skillsErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	readable := false
	for _, item := range skills {
		if item.Slug == slug {
			readable = true
			break
		}
	}
	if !readable {
		if _, ok := canvasbuiltin.Skill(slug); ok {
			response.FailDefMsg(c, errs.CanvasPluginNotFound, "技能当前不可用（已停用或未作用于画布）："+name)
			return
		}
		if _, ok := installedSkillRoot(uid, slug); ok {
			response.FailDefMsg(c, errs.CanvasPluginNotFound, "技能当前不可用（已停用或未作用于画布）："+name)
			return
		}
		response.FailDefMsg(c, errs.CanvasPluginNotFound, "技能不存在："+name)
		return
	}
	text, err := readSkillText(uid, slug, clean)
	switch {
	case err == nil:
		response.OK(c, text)
	case err == errSkillPathInvalid:
		response.FailDef(c, errs.CanvasPathInvalid)
	case err == errSkillTooLarge:
		response.FailDef(c, errs.CanvasFileTooLarge)
	default:
		response.FailDefMsg(c, errs.CanvasPluginNotFound, "技能文件不可读："+name+"/"+clean)
	}
}

// workerPrevizContext 编译白模预演作业的执行上下文（模型条目 + run token + 技能 + 设置）。
//
// 与助手的差别：不下发智能体与插件工具（白模预演不接入插件工具），额外下发 nodeId 与 Kiln 能力。
func workerPrevizContext(c *gin.Context, job *workerContextJob, taskID string) {
	var payload struct {
		Input previzRunInput `json:"input"`
	}
	if len(job.Payload) > 0 {
		if err := json.Unmarshal(job.Payload, &payload); err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
	}
	actorID := job.ActorUserID
	if actorID == 0 {
		actorID = job.UserID
	}
	entry, err := resolveAgentEntry(c.Request.Context(), actorID, job.ProjectID, payload.Input.EntryID, payload.Input.ProviderID, payload.Input.ModelID, len(payload.Input.Images) > 0)
	if err != nil {
		failAgentEntry(c, err)
		return
	}
	payload.Input.EntryID = entry.ID
	payload.Input.ProviderID = entry.VendorID
	payload.Input.ModelID = entry.ModelID

	token := ""
	if secret, secretErr := canvasjob.WorkerSecret(); secretErr == nil {
		// 令牌有效期与单轮上限对齐（30 分钟）：作业进入终态后令牌同时失效（见 RunTokenActive）。
		token, _ = canvasjob.IssueRunToken(secret, canvasjob.RunClaims{
			UserID: job.UserID, ActorID: actorID, ProjectID: job.ProjectID, RunID: job.RunID, TaskID: taskID, EntryID: entry.ID,
		}, previzLimits.RunMaxDuration)
	}
	if token == "" {
		response.FailDef(c, errs.CanvasWorkerUnavailable)
		return
	}
	skills, skillsErr := buildAgentSkills(c.Request.Context(), actorID)
	if skillsErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	settings, disabledTools, settingsErr := buildAgentSettings(c.Request.Context(), actorID)
	if settingsErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	out := gin.H{
		"job": gin.H{
			"id": job.ID, "runId": job.RunID, "sessionFile": job.SessionFile,
			"userId": job.UserID, "projectId": job.ProjectID, "nodeId": job.NodeID,
		},
		"input":          payload.Input.toMap(job.RunID),
		"nodeId":         job.NodeID,
		"token":          token,
		"tokenExpiresAt": time.Now().Add(previzLimits.RunMaxDuration).Unix(),
		"model": gin.H{
			"entry":         entry,
			"contractModel": agentContractModel(entry),
		},
		"projectSettings": agentProjectSettings(c.Request.Context(), actorID, job.ProjectID),
		"settings":        settings,
		"skills":          skills,
		"skillRoots":      gin.H{"builtin": "/app/assets/skills", "plugins": "/plugins"},
		"disabledTools":   disabledTools,
		"brand_name":      projectBrandName(c.Request.Context(), job.ProjectID),
		// 不下发 maxRunMs：白模预演作业的看门狗用自己的超时口径，从不读这个字段
		// （只有助手作业读），下发一个没人读的数只会让两端看起来像同源。
		"limits": gin.H{"maxEventBytes": previzLimits.EventMaxBytes},
		// Kiln 由独立执行池承担：能力由在线实例派生，previz 侧据此决定是否接入 Kiln 工具。
		"kiln": gin.H{"enabled": workerCapabilityOnline("kiln")},
	}
	body, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if len(body) > agentContextMaxBytes {
		response.FailDefMsg(c, errs.CanvasWorkerUnavailable, "当前内容过多，请精简后重试")
		return
	}
	encoded, encodeErr := response.Encode(json.RawMessage(body))
	if encodeErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	c.Data(200, "application/json", encoded)
}

// workerKilnContext 编译 Kiln 作业上下文：只需要作业与入参（不需要模型、技能与 run token）。
func workerKilnContext(c *gin.Context, job *workerContextJob, _ string) {
	var payload map[string]any
	if len(job.Payload) > 0 {
		if err := json.Unmarshal(job.Payload, &payload); err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
	}
	out := gin.H{
		"job": gin.H{
			"id": job.ID, "runId": job.RunID, "sessionFile": job.SessionFile,
			"userId": job.UserID, "projectId": job.ProjectID, "nodeId": job.NodeID,
		},
		"input": payload,
	}
	body, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	encoded, encodeErr := response.Encode(json.RawMessage(body))
	if encodeErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	c.Data(200, "application/json", encoded)
}

// readWorkspaceTextFile 读取工作区文本文件的前 maxBytes 字节（不存在返回空串）。
func readWorkspaceTextFile(projectID, rel string, maxBytes int) string {
	text, err := readWorkspaceTextStrict(projectID, rel, maxBytes)
	if err != nil {
		return ""
	}
	return text
}
