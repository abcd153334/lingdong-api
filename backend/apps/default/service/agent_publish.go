package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"gorm.io/gorm"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/internal/canvasbuiltin"
	"lingdong-api/internal/pkg/errs"
)

// readAgentDocFromPackage 从 zip 包体解析根 AGENT.md 与条目表（root 为统一前缀）。
func readAgentDocFromPackage(body []byte) (AgentPackageDoc, map[string]*zip.File, string, error) {
	var doc AgentPackageDoc
	reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return doc, nil, "", errors.New("不是有效的 zip")
	}
	entries := make(map[string]*zip.File, len(reader.File))
	for _, file := range reader.File {
		name, ok := cleanZipEntryName(file.Name)
		if !ok {
			return doc, nil, "", errors.New("包含不安全的路径")
		}
		if name == "" || file.FileInfo().IsDir() {
			continue
		}
		entries[name] = file
	}
	root := commonRoot(entries)
	agentFile := entries[root+"AGENT.md"]
	if agentFile == nil {
		return doc, nil, "", errors.New("AGENT.md missing")
	}
	raw, err := readManifest(agentFile)
	if err != nil {
		return doc, nil, "", err
	}
	doc, err = parseAgentPackage(raw)
	if err != nil {
		return doc, nil, "", err
	}
	return doc, entries, root, nil
}

func bundledSkillScopesFromEntries(
	entries map[string]*zip.File,
	root string,
	declared []string,
) map[string]installedSkillScope {
	declaredSet := map[string]bool{}
	for _, item := range declared {
		if slug := strings.TrimSpace(item); slug != "" {
			declaredSet[slug] = true
		}
	}
	out := map[string]installedSkillScope{}
	prefix := root + "skills/"
	seen := map[string]bool{}
	for name := range entries {
		if !strings.HasPrefix(name, prefix) || seen[name] {
			continue
		}
		rest := strings.TrimPrefix(name, prefix)
		index := strings.IndexByte(rest, '/')
		if index <= 0 {
			continue
		}
		slug := rest[:index]
		if seen[slug] {
			continue
		}
		seen[slug] = true
		if !declaredSet[slug] {
			continue
		}
		file := entries[prefix+slug+"/SKILL.md"]
		if file == nil {
			continue
		}
		raw, err := readManifest(file)
		if err != nil {
			continue
		}
		doc, err := ParseSkillDoc(raw)
		if err != nil {
			continue
		}
		out[slug] = installedSkillScope{enabled: true, kind: strings.TrimSpace(doc.Kind), agents: doc.Agents}
	}
	return out
}

// publishedSkillScopes 汇总本应用已发布技能包的 frontmatter 作用域（每个 slug 取最新已发布版本）。
func publishedSkillScopes(ctx context.Context, gdb *gorm.DB, appID uint64) (map[string]installedSkillScope, error) {
	out := map[string]installedSkillScope{}
	var rows []struct {
		Slug    string `gorm:"column:slug"`
		MediaID string `gorm:"column:media_id"`
	}
	if err := gdb.WithContext(ctx).Table("app_default_content_plugins AS p").
		Select("p.slug AS slug, v.media_id AS media_id").
		Joins("JOIN app_default_content_plugin_versions AS v ON v.package_id = p.id").
		Where("p.app_id = ? AND p.kind = ? AND v.status = ?", appID, dm.ContentKindSkill, dm.ContentPluginStatusPublished).
		Order("v.created_at DESC").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, row := range rows {
		slug := strings.TrimSpace(row.Slug)
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		var media dm.Media
		if err := gdb.WithContext(ctx).Where("id = ?", row.MediaID).First(&media).Error; err != nil {
			continue
		}
		body, err := readPackageBody(ctx, &media)
		if err != nil {
			continue
		}
		reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
		if err != nil {
			continue
		}
		entries := make(map[string]*zip.File, len(reader.File))
		for _, file := range reader.File {
			name, ok := cleanZipEntryName(file.Name)
			if !ok || name == "" || file.FileInfo().IsDir() {
				continue
			}
			entries[name] = file
		}
		root := commonRoot(entries)
		skillFile := entries[root+"SKILL.md"]
		if skillFile == nil {
			continue
		}
		raw, err := readManifest(skillFile)
		if err != nil {
			continue
		}
		doc, err := ParseSkillDoc(raw)
		if err != nil {
			continue
		}
		out[slug] = installedSkillScope{enabled: true, kind: strings.TrimSpace(doc.Kind), agents: doc.Agents}
	}
	return out, nil
}

// publishedAgentGraph 汇总内置 + 本应用已发布智能体包的 id 与委派图（每个 slug 取最新已发布版本）。
func publishedAgentGraph(ctx context.Context, gdb *gorm.DB, appID uint64) (map[string]struct{}, map[string][]string, error) {
	known := map[string]struct{}{}
	graph := map[string][]string{}
	if builtin, err := canvasbuiltin.Agents(); err == nil {
		for _, raw := range builtin {
			var probe struct {
				ID        string   `json:"id"`
				Delegates []string `json:"delegates"`
			}
			if json.Unmarshal(raw, &probe) == nil && strings.TrimSpace(probe.ID) != "" {
				known[strings.TrimSpace(probe.ID)] = struct{}{}
				graph[strings.TrimSpace(probe.ID)] = probe.Delegates
			}
		}
	}
	var rows []struct {
		Slug    string `gorm:"column:slug"`
		MediaID string `gorm:"column:media_id"`
	}
	if err := gdb.WithContext(ctx).Table("app_default_content_plugins AS p").
		Select("p.slug AS slug, v.media_id AS media_id").
		Joins("JOIN app_default_content_plugin_versions AS v ON v.package_id = p.id").
		Where("p.app_id = ? AND p.kind = ? AND v.status = ?", appID, dm.ContentKindAgent, dm.ContentPluginStatusPublished).
		Order("v.created_at DESC").
		Scan(&rows).Error; err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	for _, row := range rows {
		slug := strings.TrimSpace(row.Slug)
		if slug == "" || seen[slug] {
			continue
		}
		seen[slug] = true
		var media dm.Media
		if err := gdb.WithContext(ctx).Where("id = ?", row.MediaID).First(&media).Error; err != nil {
			continue
		}
		body, err := readPackageBody(ctx, &media)
		if err != nil {
			continue
		}
		doc, _, _, err := readAgentDocFromPackage(body)
		if err != nil {
			continue
		}
		id := strings.TrimSpace(doc.Name)
		if id == "" {
			id = slug
		}
		known[id] = struct{}{}
		graph[id] = doc.Delegates
	}
	return known, graph, nil
}

// validateAgentPackageForPublish 上架前语义校验：面向所有用户（内置 + 已发布包 + 包内技能）。
func validateAgentPackageForPublish(
	ctx context.Context,
	gdb *gorm.DB,
	appID uint64,
	media *dm.Media,
	detected PackageDetected,
) error {
	if detected.Kind != dm.ContentKindAgent {
		return nil
	}
	body, err := readPackageBody(ctx, media)
	if err != nil {
		return invalid("asset_id", "读取智能体包失败")
	}
	doc, entries, root, err := readAgentDocFromPackage(body)
	if err != nil {
		return invalid("asset_id", "智能体包无效："+err.Error())
	}
	id := strings.TrimSpace(doc.Name)
	if id == "" {
		id = strings.TrimSpace(detected.Slug)
	}
	// 内置智能体 ID 属于出厂模板，不可作为可分发包上架，否则用户安装阶段必然冲突。
	if canvasbuiltin.IsBuiltinAgentID(id) {
		return invalid("asset_id", "智能体 ID 与内置智能体冲突："+id)
	}
	if strings.TrimSpace(doc.Metadata.Version) == "" {
		doc.Metadata.Version = detected.Version
	}
	skillScopes, err := publishedSkillScopes(ctx, gdb, appID)
	if err != nil {
		return invalid("asset_id", "读取已发布技能失败")
	}
	for slug, scope := range bundledSkillScopesFromEntries(entries, root, doc.Skills) {
		skillScopes[slug] = scope
	}
	knownAgents, graph, err := publishedAgentGraph(ctx, gdb, appID)
	if err != nil {
		return invalid("asset_id", "读取已发布智能体失败")
	}
	if _, err := validateAgentDefinition(doc, agentDefinitionDeps{
		skillScopes:       skillScopes,
		knownAgents:       knownAgents,
		existingDelegates: graph,
	}); err != nil {
		var def errs.Def
		if errors.As(err, &def) {
			return invalid("asset_id", def.Error())
		}
		return invalid("asset_id", err.Error())
	}
	return nil
}
