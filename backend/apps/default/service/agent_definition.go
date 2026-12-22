package service

import (
	"sort"
	"strings"

	"lingdong-api/internal/canvasbuiltin"
	"lingdong-api/internal/pkg/canvasstore"
	"lingdong-api/internal/pkg/agentgraph"
	"lingdong-api/internal/pkg/errs"
)

// agentDefinitionDeps 是智能体校验所需的依赖视图：安装用“当前用户已装技能/已有智能体”，
// 上架校验用“内置 + 已发布技能包 / 内置 + 已发布智能体包 + 包内技能”。
type agentDefinitionDeps struct {
	skillScopes       map[string]installedSkillScope
	knownAgents       map[string]struct{}
	existingDelegates map[string][]string
}

// validateAgentDefinition 是智能体包语义校验的唯一实现（安装与上架共用）。
func validateAgentDefinition(doc AgentPackageDoc, deps agentDefinitionDeps) (installedAgentManifest, error) {
	var manifest installedAgentManifest
	id := strings.TrimSpace(doc.Name)
	if id == "" || !canvasstore.ValidAgentID(id) {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体 ID 不合法")
	}
	if len(doc.Skills) > 64 {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体技能数量超过 64")
	}
	skills := make([]string, 0, len(doc.Skills))
	seenSkill := map[string]struct{}{}
	missing := map[string]struct{}{}
	for _, item := range doc.Skills {
		slug := strings.TrimSpace(item)
		if slug == "" || !validSlug(slug) {
			return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体技能标识不合法：" + slug)
		}
		if _, dup := seenSkill[slug]; dup {
			return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体技能引用不能重复：" + slug)
		}
		seenSkill[slug] = struct{}{}
		if meta, ok := canvasbuiltin.Skill(slug); ok {
			if strings.TrimSpace(meta.Kind) == "framework" {
				return manifest, errs.CanvasPluginPackageInvalid.WithMessage("框架技能不能绑定：" + slug)
			}
			if !pluginSkillVisibleForCanvas(true, meta.Kind, meta.Agents) {
				return manifest, errs.CanvasPluginPackageInvalid.WithMessage("技能当前不可用（未作用于画布）：" + slug)
			}
			skills = append(skills, slug)
			continue
		}
		if scope, ok := deps.skillScopes[slug]; ok {
			if !pluginSkillVisibleForCanvas(scope.enabled, scope.kind, scope.agents) {
				return manifest, errs.CanvasPluginPackageInvalid.WithMessage("技能当前不可用（已停用或未作用于画布）：" + slug)
			}
			skills = append(skills, slug)
			continue
		}
		missing[slug] = struct{}{}
	}
	if len(missing) > 0 {
		names := make([]string, 0, len(missing))
		for slug := range missing {
			names = append(names, slug)
		}
		sort.Strings(names)
		return manifest, errs.CanvasPluginDependencyMissing.WithMessage("智能体依赖技能未安装：" + strings.Join(names, "、"))
	}

	if len(doc.Delegates) > 32 {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体可委派数量超过 32")
	}
	delegates := make([]string, 0, len(doc.Delegates))
	seenDelegate := map[string]struct{}{}
	for _, item := range doc.Delegates {
		target := strings.TrimSpace(item)
		if target == "" {
			continue
		}
		if target == id {
			return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体不能委派给自己")
		}
		if _, dup := seenDelegate[target]; dup {
			return manifest, errs.CanvasPluginPackageInvalid.WithMessage("可委派智能体不能重复：" + target)
		}
		if _, exists := deps.knownAgents[target]; !exists {
			return manifest, errs.CanvasPluginPackageInvalid.WithMessage("可委派智能体不存在：" + target)
		}
		seenDelegate[target] = struct{}{}
		delegates = append(delegates, target)
	}
	graph := make(map[string][]string, len(deps.existingDelegates)+1)
	for key, value := range deps.existingDelegates {
		graph[key] = value
	}
	graph[id] = delegates
	if cycle := agentgraph.FindCycle(graph); cycle != "" {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体委派存在环：" + cycle)
	}

	displayName := strings.TrimSpace(doc.Metadata.DisplayName)
	if displayName == "" {
		displayName = id
	}
	if len([]rune(displayName)) > 80 {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体名称超过 80 字")
	}
	description := strings.TrimSpace(doc.Description)
	if description == "" {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体描述不能为空")
	}
	if len([]rune(description)) > 500 {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体描述超过 500 字")
	}
	instructions := strings.TrimSpace(doc.Instructions)
	if instructions == "" {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体职责指令不能为空")
	}
	if len([]rune(instructions)) > 40000 {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体职责指令超过 40000 字")
	}
	version := strings.TrimSpace(doc.Metadata.Version)
	if version == "" {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体缺少 metadata.version")
	}
	if len([]rune(version)) > 32 {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体版本超过 32 字")
	}
	if !pluginVersionRE.MatchString(version) {
		return manifest, errs.CanvasPluginPackageInvalid.WithMessage("智能体版本号必须是 x.y.z（当前 " + version + "）")
	}
	manifest = installedAgentManifest{
		ID: id, DisplayName: displayName, Description: description, Version: version,
		Skills: skills, Delegates: delegates, Instructions: instructions, Source: "server",
	}
	return manifest, nil
}
