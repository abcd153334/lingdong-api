package service

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

type bundledSkillMeta struct {
	Slug        string
	EntryRel    string
	DisplayName string
	Description string
	Author      string
	Version     string
}

// scanBundledSkillMetas 从已解压对象目录扫描 skills/<slug>/SKILL.md，与 AGENT.md#skills 对齐校验。
func scanBundledSkillMetas(objectDir, root string, declared []string) ([]bundledSkillMeta, error) {
	skillsRoot := filepath.Join(objectDir, filepath.FromSlash(root), "skills")
	entries, err := os.ReadDir(skillsRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, errs.CanvasPluginPackageInvalid
	}
	declaredSet := map[string]bool{}
	for _, item := range declared {
		if slug := strings.TrimSpace(item); slug != "" {
			declaredSet[slug] = true
		}
	}
	out := make([]bundledSkillMeta, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		slug := entry.Name()
		if !declaredSet[slug] {
			return nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体包包含未声明的技能：skills/" + slug)
		}
		rel := path.Join(strings.ReplaceAll(root, "\\", "/"), "skills", slug, "SKILL.md")
		raw, readErr := os.ReadFile(filepath.Join(objectDir, filepath.FromSlash(rel)))
		if readErr != nil {
			return nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体包技能缺少 SKILL.md：skills/" + slug)
		}
		doc, parseErr := ParseSkillDoc(raw)
		if parseErr != nil {
			return nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体包技能无效（" + slug + "）：" + parseErr.Error())
		}
		if strings.TrimSpace(doc.Name) == "" || normalizeSkillSlug(doc.Name) != slug {
			return nil, errs.CanvasPluginPackageInvalid.WithMessage("技能目录名与 SKILL.md name 不一致：skills/" + slug)
		}
		if strings.TrimSpace(doc.Version) == "" {
			return nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体包技能缺少 version：skills/" + slug)
		}
		if versionErr := validVersion(strings.TrimSpace(doc.Version)); versionErr != nil {
			return nil, errs.CanvasPluginPackageInvalid.WithMessage("智能体包技能 " + slug + "：" + versionErr.Error())
		}
		display := strings.TrimSpace(doc.DisplayName)
		if display == "" {
			display = strings.TrimSpace(doc.Name)
		}
		if runes := []rune(display); len(runes) > 200 {
			display = string(runes[:200])
		}
		description := strings.TrimSpace(doc.Description)
		if runes := []rune(description); len(runes) > 2000 {
			description = string(runes[:2000])
		}
		author := strings.TrimSpace(doc.Author)
		if runes := []rune(author); len(runes) > 120 {
			author = string(runes[:120])
		}
		out = append(out, bundledSkillMeta{
			Slug:        slug,
			EntryRel:    rel,
			DisplayName: display,
			Description: description,
			Author:      author,
			Version:     strings.TrimSpace(doc.Version),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

// materializeBundledSkills 把智能体包内 skills/ 物化为用户已安装技能行（同一 sha256，entry_rel 指向子目录）。
// 已装同名技能保留（与桌面 ensureLocalSkill 语义一致）；返回本次新增的插件键用于失败回滚。
func materializeBundledSkills(
	gdb *gorm.DB,
	userID uint64,
	meta canvasPluginStagingMeta,
	objectDir string,
) ([]string, error) {
	if meta.Kind != dm.ContentKindAgent {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(objectDir, filepath.FromSlash(meta.EntryRel)))
	if err != nil {
		return nil, errs.CanvasPluginPackageInvalid
	}
	doc, err := parseAgentPackage(raw)
	if err != nil {
		return nil, errs.CanvasPluginPackageInvalid
	}
	root := path.Dir(path.Clean(meta.EntryRel))
	if root == "." || root == "/" {
		root = ""
	}
	bundles, err := scanBundledSkillMetas(objectDir, root, doc.Skills)
	if err != nil || len(bundles) == 0 {
		return nil, err
	}
	existing := map[string]bool{}
	var rows []struct {
		PluginKey string `gorm:"column:plugin_key"`
	}
	if err := gdb.Model(&model.CanvasPluginInstall{}).
		Select("plugin_key").
		Where("user_id = ? AND app_id = 0 AND plugin_key LIKE 'skill:%'", userID).
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		existing[row.PluginKey] = true
	}
	pending := make([]bundledSkillMeta, 0, len(bundles))
	for _, bundle := range bundles {
		if existing["skill:"+bundle.Slug] {
			continue
		}
		pending = append(pending, bundle)
	}
	if len(pending) == 0 {
		return nil, nil
	}
	var count int64
	if err := gdb.Model(&model.CanvasPluginInstall{}).
		Where("user_id = ? AND app_id = 0", userID).Count(&count).Error; err != nil {
		return nil, err
	}
	agentRow, lookErr := findCanvasPluginInstall(gdb, userID, dm.ContentKindAgent+":"+meta.Slug)
	if lookErr != nil {
		return nil, lookErr
	}
	extra := int64(len(pending))
	if agentRow == nil {
		extra++
	}
	if count+extra > canvasPluginMaxPerUser {
		return nil, errs.CanvasPluginQuotaExceeded
	}
	now := time.Now()
	added := make([]string, 0, len(pending))
	for _, bundle := range pending {
		row := model.CanvasPluginInstall{
			UserID: userID, AppID: 0, PluginKey: "skill:" + bundle.Slug, VersionID: "",
			Sha256: meta.Sha256, EntryRel: bundle.EntryRel,
			DisplayName: bundle.DisplayName, Description: bundle.Description,
			Author: bundle.Author, Version: bundle.Version, CreatedAt: now,
		}
		if err := gdb.Create(&row).Error; err != nil {
			rollbackBundledSkillRows(gdb, userID, added)
			return nil, err
		}
		if err := saveInstalledSkillAgents(gdb, gdb.Statement.Context, userID, bundle.Slug, []string{"canvas"}); err != nil {
			added = append(added, row.PluginKey)
			rollbackBundledSkillRows(gdb, userID, added)
			return nil, err
		}
		added = append(added, row.PluginKey)
	}
	return added, nil
}

func rollbackBundledSkillRows(gdb *gorm.DB, userID uint64, keys []string) {
	if len(keys) == 0 {
		return
	}
	_ = gdb.Where("user_id = ? AND app_id = 0 AND plugin_key IN ?", userID, keys).
		Delete(&model.CanvasPluginInstall{}).Error
}
