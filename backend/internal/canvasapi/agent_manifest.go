package canvasapi

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"regexp"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/canvasbuiltin"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/canvasstore"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

const (
	defaultAgentID       = "canvas-director"
	agentDisplayNameMax  = 80
	agentDescriptionMax  = 500
	agentInstructionsMax = 40000
	agentSkillsMax       = 64
	agentDelegatesMax    = 32
	agentVersionMax      = 32
)

var agentSlugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

type agentManifestWire struct {
	ID           string   `json:"id"`
	DisplayName  string   `json:"displayName"`
	Description  string   `json:"description"`
	Version      string   `json:"version,omitempty"`
	Skills       []string `json:"skills"`
	Delegates    []string `json:"delegates"`
	Instructions string   `json:"instructions"`
	Source       string   `json:"source,omitempty"`
	Overridden   bool     `json:"overridden,omitempty"`
}

func agentPath(uid uint64, id string) (string, error) {
	path, err := canvasstore.AgentPath(uid, id)
	if errors.Is(err, canvasstore.ErrInvalidID) {
		return "", errPathInvalid
	}
	return path, err
}

func builtinAgentIDs() map[string]struct{} {
	out := map[string]struct{}{}
	if agents, err := canvasbuiltin.Agents(); err == nil {
		for _, raw := range agents {
			var probe struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(raw, &probe) == nil && strings.TrimSpace(probe.ID) != "" {
				out[strings.TrimSpace(probe.ID)] = struct{}{}
			}
		}
	}
	return out
}

// mergeAgentManifests 合并内置与用户智能体：用户覆盖优先、同 ID 去重，并注入派生字段。
func mergeAgentManifests(builtinRaw, userRaw [][]byte) []json.RawMessage {
	builtinIDs := map[string]struct{}{}
	builtinByID := map[string]json.RawMessage{}
	builtinOrder := make([]string, 0, len(builtinRaw))
	for _, raw := range builtinRaw {
		var probe struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &probe) != nil {
			continue
		}
		id := strings.TrimSpace(probe.ID)
		if !canvasstore.ValidAgentID(id) {
			log.Printf("[canvas-agent] 忽略非法智能体 id（内置）：%q", id)
			continue
		}
		if _, dup := builtinByID[id]; dup {
			continue
		}
		builtinIDs[id] = struct{}{}
		builtinByID[id] = json.RawMessage(raw)
		builtinOrder = append(builtinOrder, id)
	}
	overrides := map[string]json.RawMessage{}
	extra := make([]json.RawMessage, 0, len(userRaw))
	seenExtra := map[string]struct{}{}
	for _, raw := range userRaw {
		var document map[string]any
		if json.Unmarshal(raw, &document) != nil || document == nil {
			continue
		}
		id, _ := document["id"].(string)
		id = strings.TrimSpace(id)
		if !canvasstore.ValidAgentID(id) {
			log.Printf("[canvas-agent] 忽略非法智能体 id（用户文件）：%q", id)
			continue
		}
		if _, ok := builtinIDs[id]; ok {
			document["source"] = "local"
			document["overridden"] = true
			if encoded, err := json.Marshal(document); err == nil {
				overrides[id] = encoded
			}
			continue
		}
		if _, dup := seenExtra[id]; dup {
			continue
		}
		seenExtra[id] = struct{}{}
		if encoded, err := json.Marshal(document); err == nil {
			extra = append(extra, encoded)
		}
	}
	out := make([]json.RawMessage, 0, len(builtinOrder)+len(extra))
	for _, id := range builtinOrder {
		if raw, ok := overrides[id]; ok {
			out = append(out, raw)
			continue
		}
		out = append(out, builtinByID[id])
	}
	return append(out, extra...)
}

func hasAgentOverride(userID uint64, id string) bool {
	_, err := canvasstore.ReadAgent(userID, id)
	return err == nil
}

func readAgentOverride(userID uint64, id string) ([]byte, bool) {
	raw, err := canvasstore.ReadAgent(userID, id)
	if err != nil {
		return nil, false
	}
	var document map[string]any
	if json.Unmarshal(raw, &document) != nil || document == nil {
		return nil, false
	}
	if _, builtin := builtinAgentIDs()[strings.TrimSpace(id)]; builtin {
		document["source"] = "local"
		document["overridden"] = true
		encoded, marshalErr := json.Marshal(document)
		if marshalErr != nil {
			return nil, false
		}
		return encoded, true
	}
	return raw, true
}

// normalizeAgentForSave 按已知字段白名单规范化：只序列化契约字段，剥离未知字段与派生字段。
func normalizeAgentForSave(raw []byte) ([]byte, error) {
	var probe map[string]any
	if json.Unmarshal(raw, &probe) != nil || probe == nil {
		return nil, errs.InvalidParam.WithMessage("智能体 JSON 不合法")
	}
	var wire agentManifestWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, errs.InvalidParam.WithMessage("智能体 JSON 不合法")
	}
	wire.ID = strings.TrimSpace(wire.ID)
	wire.DisplayName = strings.TrimSpace(wire.DisplayName)
	wire.Description = strings.TrimSpace(wire.Description)
	wire.Version = strings.TrimSpace(wire.Version)
	wire.Instructions = strings.TrimSpace(wire.Instructions)
	wire.Skills = trimStringItems(wire.Skills)
	wire.Delegates = trimStringItems(wire.Delegates)
	wire.Source = "local"
	wire.Overridden = false
	return json.Marshal(wire)
}

func trimStringItems(items []string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, strings.TrimSpace(item))
	}
	return out
}

// listAgents GET /api/canvas/agent —— 内置智能体 + 用户/市场智能体（用户覆盖优先）。
func listAgents(c *gin.Context) {
	uid := c.GetUint64("user_id")
	builtinRaw := make([][]byte, 0, 8)
	if agents, err := canvasbuiltin.Agents(); err == nil {
		for _, raw := range agents {
			builtinRaw = append(builtinRaw, []byte(raw))
		}
	}
	rows, err := canvasstore.ListAgents(uid)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, mergeAgentManifests(builtinRaw, rows))
}

// getAgent GET /api/canvas/agent/:id —— 用户覆盖优先，其次内置。
func getAgent(c *gin.Context) {
	uid := c.GetUint64("user_id")
	id := strings.TrimSpace(c.Param("id"))
	if raw, ok := readAgentOverride(uid, id); ok {
		response.OK(c, json.RawMessage(raw))
		return
	}
	if raw, ok := canvasbuiltin.Agent(id); ok {
		response.OK(c, json.RawMessage(raw))
		return
	}
	// 用户文件存在但 JSON 损坏：返回原文，让编辑器显式报错。
	if raw, err := canvasstore.ReadAgent(uid, id); err == nil {
		response.OK(c, json.RawMessage(raw))
		return
	} else if errors.Is(err, canvasstore.ErrInvalidID) {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	response.FailDef(c, errs.NotFound)
}

// saveAgent PUT /api/canvas/agent/:id —— 允许内置 ID（写用户覆盖）。
func saveAgent(c *gin.Context) {
	uid := c.GetUint64("user_id")
	id := c.Param("id")
	body, readErr := readLimited(c, maxTextBytes)
	if readErr != nil {
		response.FailDef(c, errs.CanvasFileTooLarge)
		return
	}
	normalized, normErr := normalizeAgentForSave(body)
	if normErr != nil {
		if def, ok := normErr.(errs.Def); ok {
			response.FailDef(c, def)
			return
		}
		response.FailDefMsg(c, errs.InvalidParam, normErr.Error())
		return
	}
	if err := validateAgentManifest(uid, id, normalized); err != nil {
		if def, ok := err.(errs.Def); ok {
			response.FailDef(c, def)
			return
		}
		response.FailDefMsg(c, errs.InvalidParam, err.Error())
		return
	}
	if err := canvasstore.WriteAgent(uid, id, normalized); err != nil {
		if errors.Is(err, canvasstore.ErrInvalidID) {
			response.FailDef(c, errs.CanvasPathInvalid)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, json.RawMessage(normalized))
}

// removeAgent DELETE /api/canvas/agent/:id —— 内置 ID 只删除用户覆盖（幂等，跳过委派引用检查）；
// 非内置 ID 被其他智能体委派引用时拒绝删除，避免留下悬空 delegates。
func removeAgent(c *gin.Context) {
	uid := c.GetUint64("user_id")
	id := strings.TrimSpace(c.Param("id"))
	if !canvasstore.ValidAgentID(id) {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	if _, builtin := builtinAgentIDs()[id]; builtin {
		if err := canvasstore.RemoveAgent(uid, id); err != nil {
			if errors.Is(err, canvasstore.ErrInvalidID) {
				response.FailDef(c, errs.CanvasPathInvalid)
				return
			}
			response.FailDef(c, errs.Internal)
			return
		}
		response.OK(c, gin.H{"ok": true})
		return
	}
	if referrers := agentReferrerNames(allAgentManifests(uid), id); len(referrers) > 0 {
		response.FailDefMsg(c, errs.CanvasAgentReferenced, "智能体仍被委派引用："+strings.Join(referrers, "、"))
		return
	}
	if err := canvasstore.RemoveAgent(uid, id); err != nil {
		if errors.Is(err, canvasstore.ErrInvalidID) {
			response.FailDef(c, errs.CanvasPathInvalid)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"ok": true})
}

// agentReferrerNames 返回委派目标包含 id 的其他智能体名称（纯函数便于单测）。
func agentReferrerNames(agents map[string]agentManifestWire, id string) []string {
	names := make([]string, 0, 2)
	for refID, agent := range agents {
		if refID == id {
			continue
		}
		for _, target := range agent.Delegates {
			if strings.TrimSpace(target) != id {
				continue
			}
			name := strings.TrimSpace(agent.DisplayName)
			if name == "" {
				name = refID
			}
			names = append(names, name)
			break
		}
	}
	sort.Strings(names)
	return names
}

// validateAgentManifest 把桌面 AgentService 保存校验在服务端再执行一次。
func validateAgentManifest(userID uint64, pathID string, raw []byte) error {
	var agent agentManifestWire
	if err := json.Unmarshal(raw, &agent); err != nil {
		return errs.InvalidParam.WithMessage("智能体 JSON 不合法")
	}
	id := strings.TrimSpace(agent.ID)
	if id == "" {
		return errs.InvalidParam.WithMessage("智能体 ID 必填")
	}
	if id != strings.TrimSpace(pathID) {
		return errs.InvalidParam.WithMessage("智能体 ID 与路径不一致")
	}
	if !canvasstore.ValidAgentID(id) {
		return errs.CanvasPathInvalid
	}
	displayName := strings.TrimSpace(agent.DisplayName)
	if displayName == "" {
		return errs.InvalidParam.WithMessage("智能体名称不能为空")
	}
	if len([]rune(displayName)) > agentDisplayNameMax {
		return errs.InvalidParam.WithMessage("智能体名称超过 80 字")
	}
	description := strings.TrimSpace(agent.Description)
	if description == "" {
		return errs.InvalidParam.WithMessage("智能体描述不能为空")
	}
	if len([]rune(description)) > agentDescriptionMax {
		return errs.InvalidParam.WithMessage("智能体描述超过 500 字")
	}
	version := strings.TrimSpace(agent.Version)
	if version == "" {
		return errs.InvalidParam.WithMessage("智能体版本不能为空")
	}
	if len([]rune(version)) > agentVersionMax {
		return errs.InvalidParam.WithMessage("智能体版本超过 32 字")
	}
	instructions := strings.TrimSpace(agent.Instructions)
	if instructions == "" {
		return errs.InvalidParam.WithMessage("智能体职责指令不能为空")
	}
	if len([]rune(instructions)) > agentInstructionsMax {
		return errs.InvalidParam.WithMessage("智能体职责指令超过 40000 字")
	}
	skills, err := normalizeStringList(agent.Skills, agentSkillsMax, "技能")
	if err != nil {
		return err
	}
	delegates, err := normalizeStringList(agent.Delegates, agentDelegatesMax, "可委派智能体")
	if err != nil {
		return err
	}
	if containsString(delegates, id) {
		return errs.InvalidParam.WithMessage("智能体不能委派给自己")
	}
	installed, err := installedSkillInfos(userID)
	if err != nil {
		return err
	}
	for _, slug := range skills {
		if !agentSlugRE.MatchString(slug) {
			return errs.InvalidParam.WithMessage("技能标识不合法：" + slug)
		}
		if meta, ok := canvasbuiltin.Skill(slug); ok {
			if strings.TrimSpace(meta.Kind) == "framework" {
				return errs.InvalidParam.WithMessage("框架技能由宿主自动加载，不能绑定：" + slug)
			}
			if !skillVisibleForCanvas(true, meta.Kind, meta.Agents) {
				return errs.InvalidParam.WithMessage("技能当前不可用（已停用或未作用于画布）：" + slug)
			}
			continue
		}
		info, ok := installed[slug]
		if !ok {
			return errs.InvalidParam.WithMessage("技能不存在：" + slug)
		}
		if !skillVisibleForCanvas(info.enabled, info.kind, info.agents) {
			return errs.InvalidParam.WithMessage("技能当前不可用（已停用或未作用于画布）：" + slug)
		}
	}
	allAgents := allAgentManifests(userID)
	for _, target := range delegates {
		if target == id {
			continue
		}
		if _, exists := allAgents[target]; !exists {
			return errs.InvalidParam.WithMessage("可委派智能体不存在：" + target)
		}
	}
	// 候选覆盖写入图后做环检测。
	candidate := agentManifestWire{ID: id, Delegates: delegates}
	allAgents[id] = candidate
	if cycle := findDelegateCycle(allAgents); cycle != "" {
		return errs.InvalidParam.WithMessage("智能体委派存在环：" + cycle)
	}
	return nil
}

func normalizeStringList(items []string, max int, label string) ([]string, error) {
	if len(items) > max {
		return nil, errs.InvalidParam.WithMessage("智能体" + label + "数量超过上限")
	}
	out := make([]string, 0, len(items))
	seen := map[string]struct{}{}
	for _, item := range items {
		clean := strings.TrimSpace(item)
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			return nil, errs.InvalidParam.WithMessage("智能体" + label + "不能重复")
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out, nil
}

func allAgentManifests(userID uint64) map[string]agentManifestWire {
	out := map[string]agentManifestWire{}
	consume := func(raw []byte) {
		var agent agentManifestWire
		if json.Unmarshal(raw, &agent) != nil {
			return
		}
		id := strings.TrimSpace(agent.ID)
		if !canvasstore.ValidAgentID(id) {
			return
		}
		out[id] = agent
	}
	if agents, err := canvasbuiltin.Agents(); err == nil {
		for _, raw := range agents {
			consume(raw)
		}
	}
	if rows, err := canvasstore.ListAgents(userID); err == nil {
		for _, raw := range rows {
			consume(raw)
		}
	}
	return out
}

func findDelegateCycle(agents map[string]agentManifestWire) string {
	const (
		white = 0
		gray  = 1
		black = 2
	)
	state := map[string]int{}
	var stack []string
	var visit func(id string) string
	visit = func(id string) string {
		state[id] = gray
		stack = append(stack, id)
		for _, target := range agents[id].Delegates {
			target = strings.TrimSpace(target)
			if target == "" {
				continue
			}
			if state[target] == gray {
				start := 0
				for index, item := range stack {
					if item == target {
						start = index
						break
					}
				}
				return strings.Join(append(append([]string{}, stack[start:]...), target), " → ")
			}
			if state[target] == white {
				if _, exists := agents[target]; !exists {
					continue
				}
				if cycle := visit(target); cycle != "" {
					return cycle
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[id] = black
		return ""
	}
	for id := range agents {
		if state[id] == white {
			if cycle := visit(id); cycle != "" {
				return cycle
			}
		}
	}
	return ""
}

// agentForID 读取单个智能体定义（用户覆盖优先，其次内置）。
func agentForID(userID uint64, id string) (agentManifestWire, bool, error) {
	uid := userID
	if raw, ok := readAgentOverride(uid, id); ok {
		var agent agentManifestWire
		if json.Unmarshal(raw, &agent) == nil {
			return agent, true, nil
		}
	}
	if raw, ok := canvasbuiltin.Agent(id); ok {
		var agent agentManifestWire
		if json.Unmarshal(raw, &agent) == nil {
			return agent, true, nil
		}
	}
	return agentManifestWire{}, false, nil
}

// installedSkillInfo 是服务端校验所需的技能启停与作用域信息。
type installedSkillInfo struct {
	enabled bool
	kind    string
	agents  []string
}

// installedSkillInfos 返回该用户已安装市场技能的启停状态与 frontmatter 作用域元数据。
func installedSkillInfos(userID uint64) (map[string]installedSkillInfo, error) {
	out := map[string]installedSkillInfo{}
	if db.DB == nil {
		return out, nil
	}
	rows, err := loadInstalledSkills(db.DB.WithContext(context.Background()), userID)
	if err != nil {
		return nil, err
	}
	states := loadPluginStates(context.Background(), userID)
	for _, row := range rows {
		slug := strings.TrimPrefix(row.PluginKey, "skill:")
		enabled := true
		if value, ok := states["skill:"+slug]; ok {
			enabled = value
		}
		meta := readInstalledSkillMeta(row)
		out[slug] = installedSkillInfo{enabled: enabled, kind: meta.Kind, agents: meta.Agents}
	}
	return out, nil
}
