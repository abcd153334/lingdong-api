// Package canvasbuiltin 是服务端内置画布资源（技能/智能体/内置节点与工具清单）。
//
// 内容由桌面主仓库的同步脚本从 `skills/`、`apps/desktop/resources/agents/` 与共享内置清单
// 生成并提交到本仓库；这里只读不写，保证 Web 与桌面看到同一份内置资源。
// 其中 assets/skills 与 deploy/canvas-worker/assets/skills 必须保持一致，
// 由 scripts/check-canvas-assets.mjs 门禁校验。
package canvasbuiltin

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"
)

//go:embed assets
var assets embed.FS

// SkillMeta 是内置技能的展示元数据（`assets/skills.json`）。
type SkillMeta struct {
	Slug        string   `json:"slug"`
	DisplayName string   `json:"displayName"`
	Description string   `json:"description"`
	Version     string   `json:"version"`
	Agents      []string `json:"agents"`
	// Kind 是技能类型（framework/workflow/capability/scenario）；未声明为空。
	Kind string `json:"kind"`
	// Category/Tags 是标准技能可选字段：编辑器分组与检索语料。
	Category string   `json:"category,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	Entry    string   `json:"entry"`
}

// SkillFile 是技能包文件树条目（与 `/skills/:slug/files` 契约同形）。
type SkillFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Kind string `json:"kind"`
}

// BuiltinNode 是内置节点插件清单项。
type BuiltinNode struct {
	ID          string `json:"id"`
	NodeName    string `json:"nodeName"`
	DisplayName string `json:"displayName"`
}

// BuiltinTool 是内置工具插件清单项。
type BuiltinTool struct {
	ID       string `json:"id"`
	ToolName string `json:"toolName"`
}

var (
	loadOnce sync.Once
	loadErr  error

	skills        []SkillMeta
	agents        []json.RawMessage
	builtinNodes  []BuiltinNode
	builtinTools  []BuiltinTool
	skillBySlug   map[string]SkillMeta
	agentByID     map[string]json.RawMessage
	builtinNodeID map[string]struct{}
	nodeNames     map[string]struct{}
	toolPluginIDs map[string]struct{}
	toolNamesByID map[string]string
	rootFS        fs.FS
)

func load() {
	loadOnce.Do(func() {
		root, err := fs.Sub(assets, "assets")
		if err != nil {
			loadErr = err
			return
		}
		rootFS = root
		var skillDoc struct {
			Skills []SkillMeta `json:"skills"`
		}
		var agentDoc struct {
			Agents []json.RawMessage `json:"agents"`
		}
		var pluginDoc struct {
			Nodes []BuiltinNode `json:"nodes"`
			Tools []BuiltinTool `json:"tools"`
		}
		if err := readJSON(root, "skills.json", &skillDoc); err != nil {
			loadErr = err
			return
		}
		if err := readJSON(root, "agents.json", &agentDoc); err != nil {
			loadErr = err
			return
		}
		if err := readJSON(root, "builtin-plugins.json", &pluginDoc); err != nil {
			loadErr = err
			return
		}
		skills = skillDoc.Skills
		agents = agentDoc.Agents
		builtinNodes = pluginDoc.Nodes
		builtinTools = pluginDoc.Tools
		skillBySlug = make(map[string]SkillMeta, len(skills))
		for _, item := range skills {
			skillBySlug[item.Slug] = item
		}
		agentByID = make(map[string]json.RawMessage, len(agents))
		for _, raw := range agents {
			var probe struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(raw, &probe) != nil {
				continue
			}
			id := strings.TrimSpace(probe.ID)
			if id == "" {
				continue
			}
			if _, exists := agentByID[id]; exists {
				continue
			}
			agentByID[id] = raw
		}
		builtinNodeID = make(map[string]struct{}, len(builtinNodes))
		nodeNames = make(map[string]struct{}, len(builtinNodes))
		for _, item := range builtinNodes {
			builtinNodeID[item.ID] = struct{}{}
			nodeNames[item.NodeName] = struct{}{}
		}
		toolPluginIDs = make(map[string]struct{}, len(builtinTools))
		toolNamesByID = make(map[string]string, len(builtinTools))
		for _, item := range builtinTools {
			toolPluginIDs[item.ID] = struct{}{}
			toolNamesByID[item.ID] = item.ToolName
		}
	})
}

func readJSON(root fs.FS, name string, out any) error {
	raw, err := fs.ReadFile(root, name)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// ErrUnavailable 表示内置资源未随镜像生成（构建期漏跑同步脚本）。
var ErrUnavailable = errors.New("canvasbuiltin: 内置资源不可用")

func ensure() error {
	load()
	if loadErr != nil {
		return loadErr
	}
	if len(skills) == 0 {
		return ErrUnavailable
	}
	return nil
}

// Skills 返回内置技能列表（与桌面 `listBuiltinSkillSlugs` 顺序一致）。
func Skills() ([]SkillMeta, error) {
	if err := ensure(); err != nil {
		return nil, err
	}
	return append([]SkillMeta(nil), skills...), nil
}

// Skill 返回单个内置技能元数据。
func Skill(slug string) (SkillMeta, bool) {
	if ensure() != nil {
		return SkillMeta{}, false
	}
	item, ok := skillBySlug[strings.TrimSpace(slug)]
	return item, ok
}

// Agents 返回内置智能体列表（完整 AgentManifest，instructions 已内联）。
func Agents() ([]json.RawMessage, error) {
	if err := ensure(); err != nil {
		return nil, err
	}
	out := make([]json.RawMessage, len(agents))
	for index, raw := range agents {
		copied := make([]byte, len(raw))
		copy(copied, raw)
		out[index] = copied
	}
	return out, nil
}

// Agent 返回内置智能体的原始 manifest JSON。
func Agent(id string) ([]byte, bool) {
	if ensure() != nil {
		return nil, false
	}
	raw, ok := agentByID[strings.TrimSpace(id)]
	if !ok {
		return nil, false
	}
	copied := make([]byte, len(raw))
	copy(copied, raw)
	return copied, true
}

// IsBuiltinAgentID 报告智能体 id 是否属于内置智能体（内置只读）。
func IsBuiltinAgentID(id string) bool {
	if ensure() != nil {
		return false
	}
	_, ok := agentByID[strings.TrimSpace(id)]
	return ok
}

// ReadSkillFile 读取内置技能包内文件（rel 为技能包内相对路径）。
func ReadSkillFile(slug, rel string) ([]byte, bool) {
	if ensure() != nil {
		return nil, false
	}
	item, ok := skillBySlug[strings.TrimSpace(slug)]
	if !ok {
		return nil, false
	}
	clean, ok := cleanRel(rel)
	if !ok {
		return nil, false
	}
	raw, err := fs.ReadFile(rootFS, embedPath("skills", item.Slug, clean))
	if err != nil {
		return nil, false
	}
	return raw, true
}

// ListSkillFiles 列出内置技能包文件树（跳过目录；按路径排序）。
func ListSkillFiles(slug string) ([]SkillFile, bool) {
	if ensure() != nil {
		return nil, false
	}
	item, ok := skillBySlug[strings.TrimSpace(slug)]
	if !ok {
		return nil, false
	}
	base := embedPath("skills", item.Slug)
	out := make([]SkillFile, 0, 32)
	err := fs.WalkDir(rootFS, base, func(full string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil
		}
		rel := strings.TrimPrefix(full, base+"/")
		out = append(out, SkillFile{Path: rel, Size: info.Size(), Kind: "file"})
		return nil
	})
	if err != nil {
		return nil, false
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, true
}

// BuiltinNodes 返回内置节点插件清单。
func BuiltinNodes() ([]BuiltinNode, error) {
	if err := ensure(); err != nil {
		return nil, err
	}
	return append([]BuiltinNode(nil), builtinNodes...), nil
}

// IsBuiltinNodeName 报告节点名是否与内置节点冲突。
func IsBuiltinNodeName(name string) bool {
	if ensure() != nil {
		return false
	}
	_, ok := nodeNames[strings.TrimSpace(name)]
	return ok
}

// IsBuiltinNodePluginID 报告插件 id 是否与内置节点插件冲突。
func IsBuiltinNodePluginID(id string) bool {
	if ensure() != nil {
		return false
	}
	_, ok := builtinNodeID[strings.TrimSpace(id)]
	return ok
}

// BuiltinToolPluginIDs 返回内置工具插件 id 集合（用于冲突校验）。
func BuiltinToolPluginIDs() map[string]struct{} {
	out := map[string]struct{}{}
	if ensure() != nil {
		return out
	}
	for key := range toolPluginIDs {
		out[key] = struct{}{}
	}
	return out
}

// BuiltinToolName 返回内置工具插件 id 对应的工具名（如 builtin-memory → memory）。
//
// 插件状态键是 `tool:<pluginId>`，而运行时按工具名判断启停；映射必须来自这份生成物，
// 否则 Web 端停用内置工具不会生效（或误停用）。
func BuiltinToolName(pluginID string) (string, bool) {
	if ensure() != nil {
		return "", false
	}
	name, ok := toolNamesByID[strings.TrimSpace(pluginID)]
	return name, ok && name != ""
}

// cleanRel 归一化包内相对路径；拒绝绝对路径与 `..`。
func cleanRel(raw string) (string, bool) {
	value := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if value == "" {
		return "", false
	}
	if strings.HasPrefix(value, "/") {
		return "", false
	}
	cleaned := path.Clean(value)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return cleaned, true
}

// embedPath 拼接后统一用 `/`（embed.FS 只认正斜杠）。
func embedPath(parts ...string) string {
	return strings.Join(parts, "/")
}
