package service

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/pluginstore"
	"lingdong-api/internal/testutil"

	"gorm.io/gorm"
)

func withAgentTestStorage(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("STORAGE_DIR", dir)
	conf.Load()
	return dir
}

func resetAgentTestInstalls(t *testing.T, gdb *gorm.DB, userID uint64) {
	t.Helper()
	if err := gdb.Where("user_id = ? AND app_id = 0", userID).
		Delete(&model.CanvasPluginInstall{}).Error; err != nil {
		t.Fatalf("清理安装行失败: %v", err)
	}
}

func writeAgentPackage(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "AGENT.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("写 AGENT.md 失败: %v", err)
	}
}

const agentPackageMD = `---
name: agent-a
description: 智能体 A
metadata:
  displayName: 智能体 A
  version: 1.0.0
skills:
  - skill-a
delegates: []
---

你是智能体 A。`

func TestBuildInstalledAgentKeepsSkillsAndInlinesInstructions(t *testing.T) {
	withAgentTestStorage(t)
	gdb := testutil.Open(t)
	if err := gdb.AutoMigrate(&model.CanvasPluginInstall{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	resetAgentTestInstalls(t, gdb, 201)
	if err := gdb.Create(&model.CanvasPluginInstall{
		UserID: 201, AppID: 0, PluginKey: "skill:skill-a", VersionID: "v1",
		Sha256: strings.Repeat("a", 64), EntryRel: "SKILL.md", CreatedAt: time.Now(),
	}).Error; err != nil {
		t.Fatalf("写入技能安装失败: %v", err)
	}
	dir := t.TempDir()
	writeAgentPackage(t, dir, agentPackageMD)
	id, body, err := buildInstalledAgent(gdb, 201, canvasPluginStagingMeta{
		Kind: "agent", Slug: "agent-a", Version: "1.0.0", EntryRel: "AGENT.md",
	}, dir, false)
	if err != nil {
		t.Fatalf("物化智能体失败: %v", err)
	}
	if id != "agent-a" {
		t.Fatalf("智能体 id 异常: %s", id)
	}
	var manifest installedAgentManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatalf("智能体 JSON 不合法: %v", err)
	}
	if manifest.Source != "server" || manifest.DisplayName != "智能体 A" {
		t.Fatalf("manifest 元数据异常: %+v", manifest)
	}
	if len(manifest.Skills) != 1 || manifest.Skills[0] != "skill-a" {
		t.Fatalf("技能应保持 slug: %v", manifest.Skills)
	}
	if manifest.Instructions != "你是智能体 A。" {
		t.Fatalf("职责正文未内联: %q", manifest.Instructions)
	}
}

func TestBuildInstalledAgentRejectsMissingSkillAndFramework(t *testing.T) {
	withAgentTestStorage(t)
	gdb := testutil.Open(t)
	if err := gdb.AutoMigrate(&model.CanvasPluginInstall{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	resetAgentTestInstalls(t, gdb, 202)
	dir := t.TempDir()
	writeAgentPackage(t, dir, agentPackageMD)
	_, _, err := buildInstalledAgent(gdb, 202, canvasPluginStagingMeta{
		Kind: "agent", Slug: "agent-a", Version: "1.0.0", EntryRel: "AGENT.md",
	}, dir, false)
	var def errs.Def
	if !errors.As(err, &def) || def.Code != errs.CodeCanvasPluginDependencyMissing {
		t.Fatalf("期望依赖缺失，得到 %v", err)
	}

	frameworkDir := t.TempDir()
	writeAgentPackage(t, frameworkDir, strings.Replace(agentPackageMD, "  - skill-a", "  - canvas-foundation", 1))
	if _, _, err := buildInstalledAgent(gdb, 202, canvasPluginStagingMeta{
		Kind: "agent", Slug: "agent-a", Version: "1.0.0", EntryRel: "AGENT.md",
	}, frameworkDir, false); err == nil {
		t.Fatalf("框架技能不应允许绑定进技能池")
	}
}

func TestBuildInstalledAgentRejectsBuiltinConflict(t *testing.T) {
	withAgentTestStorage(t)
	gdb := testutil.Open(t)
	if err := gdb.AutoMigrate(&model.CanvasPluginInstall{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	dir := t.TempDir()
	writeAgentPackage(t, dir, strings.Replace(agentPackageMD, "name: agent-a", "name: canvas-director", 1))
	_, _, err := buildInstalledAgent(gdb, 203, canvasPluginStagingMeta{
		Kind: "agent", Slug: "canvas-director", Version: "1.0.0", EntryRel: "AGENT.md",
	}, dir, false)
	var def errs.Def
	if !errors.As(err, &def) || def.Code != errs.CodeCanvasPluginConflict {
		t.Fatalf("期望冲突错误，得到 %v", err)
	}
}

func TestPluginstoreObjectDir(t *testing.T) {
	root := withAgentTestStorage(t)
	sha := strings.Repeat("b", 64)
	want := filepath.Join(root, pluginstore.ObjectsDirName, sha)
	if got := pluginstore.ObjectDir(sha); got != want {
		t.Fatalf("对象目录异常: %s != %s", got, want)
	}
}

func TestValidateAgentDefinitionRejectsDelegateCycle(t *testing.T) {
	doc, err := parseAgentPackage([]byte("---\nname: agent-a\ndescription: A\nmetadata:\n  version: 1.0.0\ndelegates:\n  - agent-b\n---\n\n# 职责\n"))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	_, err = validateAgentDefinition(doc, agentDefinitionDeps{
		skillScopes:       map[string]installedSkillScope{},
		knownAgents:       map[string]struct{}{"agent-b": {}},
		existingDelegates: map[string][]string{"agent-b": {"agent-a"}},
	})
	if err == nil || !strings.Contains(err.Error(), "委派存在环") {
		t.Fatalf("应检测到委派环，实际 %v", err)
	}
}

func TestMaterializeBundledSkillsAndBuildAgent(t *testing.T) {
	withAgentTestStorage(t)
	gdb := testutil.Open(t)
	if err := gdb.AutoMigrate(&model.CanvasPluginInstall{}, &model.UserData{}, &model.UserDataClock{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	resetAgentTestInstalls(t, gdb, 301)
	cleanupUserState := func() {
		gdb.Where("user_id = ? AND app_id = 0", 301).Delete(&model.UserData{})
		gdb.Where("user_id = ? AND app_id = 0", 301).Delete(&model.UserDataClock{})
	}
	cleanupUserState()
	t.Cleanup(cleanupUserState)
	sha := strings.Repeat("c", 64)
	objectDir := pluginstore.ObjectDir(sha)
	if err := os.MkdirAll(filepath.Join(objectDir, "skills", "my-skill"), 0o755); err != nil {
		t.Fatalf("创建对象目录失败: %v", err)
	}
	writeAgentPackage(t, objectDir, "---\nname: agent-bundled\ndescription: 带技能\nmetadata:\n  displayName: 带技能\n  version: 1.0.0\nskills:\n  - my-skill\n---\n\n# 职责\n")
	if err := os.WriteFile(filepath.Join(objectDir, "skills", "my-skill", "SKILL.md"), []byte("---\nname: my-skill\ndescription: 技能说明\nmetadata:\n  displayName: 我的技能\n  version: 1.2.0\n---\n"), 0o644); err != nil {
		t.Fatalf("写技能失败: %v", err)
	}
	meta := canvasPluginStagingMeta{Kind: "agent", Slug: "agent-bundled", Version: "1.0.0", Sha256: sha, EntryRel: "AGENT.md"}
	keys, err := materializeBundledSkills(gdb, 301, meta, objectDir)
	if err != nil {
		t.Fatalf("物化技能失败: %v", err)
	}
	if len(keys) != 1 || keys[0] != "skill:my-skill" {
		t.Fatalf("应新增一条技能行: %v", keys)
	}
	var stateRow model.UserData
	if err := gdb.Where("user_id = ? AND app_id = 0 AND namespace = 'plugin.state' AND item_key = ?", 301, "skill:my-skill").First(&stateRow).Error; err != nil {
		t.Fatalf("技能物化应在同一数据源写入 plugin.state: %v", err)
	}
	var stateVal struct {
		Enabled *bool    `json:"enabled"`
		Agents  []string `json:"agents"`
	}
	if err := json.Unmarshal(stateRow.Value, &stateVal); err != nil || stateVal.Enabled == nil || !*stateVal.Enabled || len(stateVal.Agents) != 1 || stateVal.Agents[0] != "canvas" {
		t.Fatalf("plugin.state 作用域内容异常: %+v err=%v", stateVal, err)
	}
	var row model.CanvasPluginInstall
	if err := gdb.Where("user_id = ? AND app_id = 0 AND plugin_key = ?", 301, "skill:my-skill").First(&row).Error; err != nil {
		t.Fatalf("读取技能行失败: %v", err)
	}
	if row.EntryRel != "skills/my-skill/SKILL.md" || row.Sha256 != sha || row.Version != "1.2.0" || row.DisplayName != "我的技能" {
		t.Fatalf("技能行内容异常: %+v", row)
	}
	id, body, err := buildInstalledAgent(gdb, 301, meta, objectDir, false)
	if err != nil {
		t.Fatalf("智能体物化失败: %v", err)
	}
	if id != "agent-bundled" {
		t.Fatalf("智能体 id 异常: %s", id)
	}
	var manifest installedAgentManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatalf("智能体 JSON 不合法: %v", err)
	}
	if len(manifest.Skills) != 1 || manifest.Skills[0] != "my-skill" {
		t.Fatalf("随包技能未保留: %v", manifest.Skills)
	}
}

func TestMaterializeBundledSkillsKeepsExisting(t *testing.T) {
	withAgentTestStorage(t)
	gdb := testutil.Open(t)
	if err := gdb.AutoMigrate(&model.CanvasPluginInstall{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	resetAgentTestInstalls(t, gdb, 302)
	if err := gdb.Create(&model.CanvasPluginInstall{
		UserID: 302, AppID: 0, PluginKey: "skill:my-skill", Sha256: strings.Repeat("d", 64),
		EntryRel: "SKILL.md", DisplayName: "已有技能", Version: "0.1.0", CreatedAt: time.Now(),
	}).Error; err != nil {
		t.Fatalf("写入已有技能失败: %v", err)
	}
	sha := strings.Repeat("e", 64)
	objectDir := pluginstore.ObjectDir(sha)
	if err := os.MkdirAll(filepath.Join(objectDir, "skills", "my-skill"), 0o755); err != nil {
		t.Fatalf("创建对象目录失败: %v", err)
	}
	writeAgentPackage(t, objectDir, "---\nname: agent-keep\ndescription: x\nmetadata:\n  version: 1.0.0\nskills:\n  - my-skill\n---\n\n# 职责\n")
	if err := os.WriteFile(filepath.Join(objectDir, "skills", "my-skill", "SKILL.md"), []byte("---\nname: my-skill\nversion: 2.0.0\ndescription: new\n---\n"), 0o644); err != nil {
		t.Fatalf("写技能失败: %v", err)
	}
	meta := canvasPluginStagingMeta{Kind: "agent", Slug: "agent-keep", Version: "1.0.0", Sha256: sha, EntryRel: "AGENT.md"}
	keys, err := materializeBundledSkills(gdb, 302, meta, objectDir)
	if err != nil || len(keys) != 0 {
		t.Fatalf("已装同名技能应保留且不新增行: keys=%v err=%v", keys, err)
	}
	var row model.CanvasPluginInstall
	if err := gdb.Where("user_id = ? AND app_id = 0 AND plugin_key = ?", 302, "skill:my-skill").First(&row).Error; err != nil {
		t.Fatalf("读取已有技能失败: %v", err)
	}
	if row.DisplayName != "已有技能" || row.Version != "0.1.0" {
		t.Fatalf("已有技能不应被覆盖: %+v", row)
	}
}

func TestValidateCanvasPluginConflictsRejectsBuiltinAgentID(t *testing.T) {
	err := validateCanvasPluginConflicts(nil, 1, "agent", "agent:canvas-director", "canvas-director", "", nil)
	var def errs.Def
	if !errors.As(err, &def) || def.Code != errs.CodeCanvasPluginConflict {
		t.Fatalf("内置智能体 ID 应返回冲突：%v", err)
	}
	if !strings.Contains(def.Message, "内置智能体冲突") {
		t.Fatalf("冲突文案异常：%q", def.Message)
	}
}
