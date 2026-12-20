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
