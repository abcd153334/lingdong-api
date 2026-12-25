package canvasapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/canvasbuiltin"
	"lingdong-api/internal/canvasjob"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/canvasstore"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pluginrunner"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/usermodel"
)

// 本文件实现「执行节点领取助手作业后的上下文编译」。
//
// 为什么由服务端编译：模型条目/技能/智能体/插件工具的真相都在服务端；
// worker 只拿执行所需的最小投影，不接触用户密钥，也不自己查库。

const (
	defaultAgentTokenTTL = 6 * time.Hour
	agentContextMaxBytes = 1 << 20
)

// writeAgentContext 编译助手执行上下文；taskID 非空表示统一任务内核（canvas_tasks）签发，
// run token 钉在任务上（终态即失效走 canvas_tasks 判定）。
func writeAgentContext(c *gin.Context, job *workerContextJob, taskID string) {
	var payload struct {
		Input agentRunInput `json:"input"`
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
	entry, err := resolveAgentEntry(c.Request.Context(), actorID, job.ProjectID, payload.Input.EntryID, payload.Input.ProviderID, payload.Input.ModelID, false)
	if err != nil {
		failAgentEntry(c, err)
		return
	}
	payload.Input.EntryID = entry.ID
	payload.Input.ProviderID = entry.VendorID
	payload.Input.ModelID = entry.ModelID

	settings, disabledTools, err := buildAgentSettings(c.Request.Context(), actorID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	token := ""
	if secret, secretErr := canvasjob.WorkerSecret(); secretErr == nil {
		token, _ = canvasjob.IssueRunToken(secret, canvasjob.RunClaims{
			UserID: job.UserID, ActorID: actorID, ProjectID: job.ProjectID, RunID: job.RunID, TaskID: taskID,
			EntryID: entry.ID,
		}, agentTokenTTL())
	}
	if token == "" {
		response.FailDef(c, errs.CanvasWorkerUnavailable)
		return
	}

	skills, err := buildAgentSkills(c.Request.Context(), actorID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	agents, err := buildAgentDefinitions(actorID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	toolPlugins, toolPluginIssues := buildAgentToolPlugins(c.Request.Context(), actorID)

	out := gin.H{
		"job": gin.H{
			"id": job.ID, "runId": job.RunID, "sessionFile": job.SessionFile,
			"userId": job.UserID, "projectId": job.ProjectID,
		},
		"input":          payload.Input.toMap(job.RunID, job.SessionFile),
		"token":          token,
		"tokenExpiresAt": time.Now().Add(agentTokenTTL()).Unix(),
		"model": gin.H{
			"entry":         entry,
			"contractModel": agentContractModel(entry),
		},
		"projectSettings":  agentProjectSettings(c.Request.Context(), actorID, job.ProjectID),
		"settings":         settings,
		"skills":           skills,
		"skillRoots":       gin.H{"builtin": "/app/assets/skills", "plugins": "/plugins"},
		"agents":           agents,
		"toolPlugins":      toolPlugins,
		"toolPluginIssues": toolPluginIssues,
		"disabledTools":    disabledTools,
		"brand_name":       projectBrandName(c.Request.Context(), job.ProjectID),
		"limits":           gin.H{"maxRunMs": int64(agentTokenTTL() / time.Millisecond), "maxEventBytes": previzLimits.EventMaxBytes},
	}
	body, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if len(body) > agentContextMaxBytes {
		// 上下文失控通常意味着技能/智能体/模型配置异常；宁可失败并暴露，也不静默截断。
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

// projectBrandName 按项目所属应用解析运行时展示名；查不到时返回空串，由客户端回落“本应用”，不阻断任务。
func projectBrandName(ctx context.Context, projectID string) string {
	if db.DB == nil || strings.TrimSpace(projectID) == "" {
		return ""
	}
	var project model.CanvasProject
	if err := db.DB.WithContext(ctx).Select("app_id").Where("id = ?", projectID).Take(&project).Error; err != nil {
		logger.L().Warn("助手上下文：读取项目应用归属失败", zap.String("project_id", projectID), zap.Error(err))
		return ""
	}
	if project.AppID == 0 {
		return ""
	}
	app, err := appsvc.Get(ctx, db.DB, project.AppID)
	if err != nil {
		logger.L().Warn("助手上下文：读取应用品牌失败", zap.String("project_id", projectID), zap.Uint64("app_id", project.AppID), zap.Error(err))
		return ""
	}
	return strings.TrimSpace(appsvc.DisplayNameOf(app))
}

// agentTokenTTL 读取 `LD_CANVAS_AGENT_TOKEN_TTL`（Go duration），缺省 6h。
func agentTokenTTL() time.Duration {
	raw := strings.TrimSpace(os.Getenv("LD_CANVAS_AGENT_TOKEN_TTL"))
	if raw == "" {
		return defaultAgentTokenTTL
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	return defaultAgentTokenTTL
}

// agentContractModel 下发云端条目的原始契约元素。
//
// 执行节点的运行时条目（capabilities/params/billing）必须由契约现算（与桌面同一份
// `contractToAiEntry`）：服务端合成的最小条目没有 capabilities，运行时读
// `entry.capabilities.llm` 会直接崩。
func agentContractModel(entry usermodel.ModelEntry) *modelcontract.ModelElement {
	return contractModel(entry.ModelID)
}

// agentProjectSettings 读取项目画布设置（`canvas_projects.settings.canvas`）。
//
// 助手运行在独立沙箱里，`project.json` 只是物化投影；上下文直接下发一份，
// 避免下载失败/投影缺失时表现为「项目默认模型未设置」。DB 仍是唯一真相。
func agentProjectSettings(ctx context.Context, userID uint64, projectID string) map[string]any {
	var project model.CanvasProject
	if err := db.DB.WithContext(ctx).Select("settings").
		Where("id = ? AND EXISTS (SELECT 1 FROM project_members pm WHERE pm.project_id = ? AND pm.user_id = ?)",
			projectID, projectID, userID).First(&project).Error; err != nil {
		return map[string]any{}
	}
	return canvasSettingsOf([]byte(project.Settings))
}

// canvasSettingsOf 是纯函数：项目设置 JSON → `settings.canvas`。
func canvasSettingsOf(raw []byte) map[string]any {
	settings := projectSettings(raw)
	if canvas, ok := settings["canvas"].(map[string]any); ok {
		return canvas
	}
	return map[string]any{}
}

type agentSkillContext struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
	Source      string `json:"source"`
	// Enabled/Agents 是执行节点的清单投影字段（运行时据此标记 disableModelInvocation）；
	// 作用域与启停的**判定**只在 buildAgentSkills，端点不再二次过滤。
	Enabled bool     `json:"enabled"`
	Agents  []string `json:"agents,omitempty"`
	// Kind 是技能类型（仅内置技能声明）；执行节点据此判定框架技能。
	Kind string `json:"kind,omitempty"`
	// Category/Tags 是标准可选字段：编辑器分组与检索语料。
	Category  string         `json:"category,omitempty"`
	Tags      []string       `json:"tags,omitempty"`
	RootRef   map[string]any `json:"rootRef"`
	ObjectDir string         `json:"objectDir,omitempty"`
}

// skillReadableForCanvas 是运行时可读域判定：启用且作用于 canvas（含框架技能）。
// 供执行节点下发的技能清单使用：skillOperator read 可读全部启用 canvas 技能与框架资料。
func skillReadableForCanvas(enabled bool, agents []string) bool {
	if !enabled {
		return false
	}
	return len(agents) == 0 || containsString(agents, "canvas")
}

// skillVisibleForCanvas 是技能可选域判定：停用/框架/非画布一律不可选；
// agents 缺省（含市场安装）视为全可见，与桌面 `isSkillAvailableForCanvas` 同口径。
func skillVisibleForCanvas(enabled bool, kind string, agents []string) bool {
	if !skillReadableForCanvas(enabled, agents) {
		return false
	}
	return strings.TrimSpace(kind) != "framework"
}

// effectiveSkillAgents 解析有效作用域：安装覆盖非空优先，否则 frontmatter；两者都为空 = 全作用域可见。
func effectiveSkillAgents(override, frontmatter []string) []string {
	if len(override) > 0 {
		return override
	}
	return frontmatter
}

func buildAgentSkills(ctx context.Context, userID uint64) ([]agentSkillContext, error) {
	out := make([]agentSkillContext, 0, 8)
	if builtin, err := canvasbuiltin.Skills(); err == nil {
		for _, item := range builtin {
			if !skillReadableForCanvas(true, item.Agents) {
				continue
			}
			out = append(out, agentSkillContext{
				ID: "builtin:" + item.Slug, Slug: item.Slug,
				DisplayName: item.DisplayName, Description: item.Description,
				Source: "builtin", Enabled: true, Agents: item.Agents, Kind: item.Kind,
				Category: item.Category, Tags: item.Tags,
				RootRef: map[string]any{"kind": "builtin", "skillSlug": item.Slug},
			})
		}
	}
	entries := loadPluginStateEntries(ctx, userID)
	rows, err := loadInstalledSkills(db.DB.WithContext(ctx), userID)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		slug := strings.TrimPrefix(row.PluginKey, "skill:")
		enabled := true
		entry, hasState := entries["skill:"+slug]
		if hasState && entry.Enabled != nil {
			enabled = *entry.Enabled
		}
		meta := readInstalledSkillMeta(row)
		agents := meta.Agents
		if hasState {
			agents = effectiveSkillAgents(entry.Agents, meta.Agents)
		}
		if !skillReadableForCanvas(enabled, agents) {
			continue
		}
		rootRel := path.Dir(filepath.ToSlash(row.EntryRel))
		if rootRel == "." || rootRel == "/" {
			rootRel = ""
		}
		objectDir := "/plugins/canvas-plugins/" + strings.ToLower(row.Sha256)
		if rootRel != "" {
			objectDir += "/" + rootRel
		}
		out = append(out, agentSkillContext{
			// 与 Web 清单同键：`user:<slug>`；rootId 用 slug（路径安全 id）。
			ID: "user:" + slug, Slug: slug, DisplayName: row.DisplayName,
			Description: row.Description, Source: "server", Enabled: enabled,
			Agents: agents, Kind: meta.Kind, Category: meta.Category, Tags: meta.Tags,
			RootRef:   map[string]any{"kind": "user", "skillSlug": slug, "userSkillRootId": slug},
			ObjectDir: objectDir,
		})
	}
	return out, nil
}

// buildAgentDefinitions 返回内置 + 用户覆盖合并后的完整智能体定义（含内联 instructions）。
// 顺序与 `/agent` 列表一致：用户覆盖优先、同 ID 去重；worker getAgent 取第一个命中。
func buildAgentDefinitions(userID uint64) ([]json.RawMessage, error) {
	builtinRaw := make([][]byte, 0, 8)
	if builtin, err := canvasbuiltin.Agents(); err == nil {
		for _, raw := range builtin {
			builtinRaw = append(builtinRaw, []byte(raw))
		}
	}
	rows, err := canvasstore.ListAgents(userID)
	if err != nil {
		return nil, err
	}
	return mergeAgentManifests(builtinRaw, rows), nil
}

// buildAgentSettings 投影安全设置：取 `settings.canvas` 行，并下发云端用户 `modelRouting` 供
// worker 提示/模型目录与主条目同口径解析；自定义模型（BYOK）已清退，不下发 `aiVendors`/`aiModels`/密钥。
func buildAgentSettings(ctx context.Context, userID uint64) (map[string]any, []string, error) {
	var rows []model.UserData
	if err := db.DB.WithContext(ctx).
		Where("user_id = ? AND app_id = 0 AND namespace LIKE 'settings.%'", userID).
		Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	byNamespace := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		var value map[string]any
		if len(row.Value) == 0 || json.Unmarshal(row.Value, &value) != nil {
			continue
		}
		byNamespace[row.Namespace] = value
	}
	settings := map[string]any{}
	if canvasRow := byNamespace["settings.canvas"]; len(canvasRow) > 0 {
		settings["canvas"] = canvasRow
	}
	// 云端用户全局默认路由：供 worker 提示/canvasModels 与主条目同口径解析，不再让 worker 另算一套。
	if snap, err := usermodel.Load(ctx, userID); err == nil && snap != nil {
		routing := map[string][]string{}
		for _, cap := range []string{"llm", "image", "video", "tts", "music"} {
			chain := snap.Routing[cap]
			if chain == nil {
				chain = []string{}
			}
			routing[cap] = chain
		}
		settings["modelRouting"] = routing
	}
	return settings, disabledToolNames(loadPluginStates(ctx, userID)), nil
}

// disabledToolNames 把插件状态键（`tool:<pluginId>`）投影为运行时工具名。
//
// 内置工具插件键是 `tool:builtin-<name>`，运行时按工具名（如 memory/ffmpeg）判断启停，
// 必须经 canvasbuiltin 的生成映射；非内置工具保持原 id。
func disabledToolNames(states map[string]bool) []string {
	disabled := make([]string, 0, 4)
	for key, enabled := range states {
		if enabled || !strings.HasPrefix(key, "tool:") {
			continue
		}
		id := strings.TrimPrefix(key, "tool:")
		if name, ok := canvasbuiltin.BuiltinToolName(id); ok {
			disabled = append(disabled, name)
		} else {
			disabled = append(disabled, id)
		}
	}
	return disabled
}

type agentToolPluginContext struct {
	ID        string `json:"id"`
	Sha256    string `json:"sha256"`
	EntryPath string `json:"entryPath"`
}

func buildAgentToolPlugins(ctx context.Context, userID uint64) ([]agentToolPluginContext, []string) {
	states := loadPluginStates(ctx, userID)
	var rows []model.CanvasPluginInstall
	_ = db.DB.WithContext(ctx).
		Where("user_id = ? AND app_id = 0 AND plugin_key LIKE 'tool:%'", userID).
		Order("created_at DESC").Find(&rows).Error
	out := make([]agentToolPluginContext, 0, len(rows))
	issues := make([]string, 0, 2)
	for _, row := range rows {
		id := strings.TrimPrefix(row.PluginKey, "tool:")
		if enabled, ok := states[row.PluginKey]; ok && !enabled {
			// 用户主动停用不是故障，不产生 issues。
			continue
		}
		entryPath, err := pluginrunner.ContainerEntryPath(row.Sha256, row.EntryRel)
		if err != nil {
			// 之前这里静默 continue：助手只会“少一个工具”，无法解释原因。
			issues = append(issues, fmt.Sprintf("插件 %s 入口无效，无法加载", id))
			continue
		}
		out = append(out, agentToolPluginContext{ID: id, Sha256: strings.ToLower(row.Sha256), EntryPath: entryPath})
	}
	return out, issues
}

// canvasSkillEntries 是画布技能池唯一投影：过滤框架、按 slug 去重（内置优先）并按 slug 稳定排序。
// 画布助手菜单与白模预演列表必须共用此函数。
func canvasSkillEntries(skills []agentSkillContext) []agentSkillContext {
	bySlug := make(map[string]agentSkillContext, len(skills))
	for _, skill := range skills {
		if !skillVisibleForCanvas(skill.Enabled, skill.Kind, skill.Agents) {
			continue
		}
		slug := strings.TrimSpace(skill.Slug)
		if slug == "" {
			continue
		}
		existing, exists := bySlug[slug]
		if !exists || (existing.Source != "builtin" && skill.Source == "builtin") {
			bySlug[slug] = skill
		}
	}
	out := make([]agentSkillContext, 0, len(bySlug))
	for _, skill := range bySlug {
		out = append(out, skill)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

// loadPluginStateEntries 读取 `plugin.state` 行级结构（启停 + 技能作用域覆盖），供技能投影解析有效作用域。
type pluginStateEntry struct {
	Enabled *bool
	Agents  []string
}

func loadPluginStateEntries(ctx context.Context, userID uint64) map[string]pluginStateEntry {
	out := map[string]pluginStateEntry{}
	if db.DB == nil {
		return out
	}
	var rows []model.UserData
	if err := db.DB.WithContext(ctx).
		Where("user_id = ? AND app_id = 0 AND namespace = 'plugin.state'", userID).
		Find(&rows).Error; err != nil {
		return out
	}
	for _, row := range rows {
		var value struct {
			Enabled *bool    `json:"enabled"`
			Agents  []string `json:"agents"`
		}
		if len(row.Value) == 0 || json.Unmarshal(row.Value, &value) != nil {
			continue
		}
		out[row.ItemKey] = pluginStateEntry{Enabled: value.Enabled, Agents: value.Agents}
	}
	return out
}

// loadPluginStates 读取 `plugin.state`（键为 `kind:id`，值为 {enabled}）。
func loadPluginStates(ctx context.Context, userID uint64) map[string]bool {
	out := map[string]bool{}
	for key, entry := range loadPluginStateEntries(ctx, userID) {
		if entry.Enabled == nil {
			continue
		}
		out[key] = *entry.Enabled
	}
	return out
}
