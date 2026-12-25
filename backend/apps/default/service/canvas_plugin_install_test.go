package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/testutil"
)

// 工具插件的可执行性由 runner 基质决定；其它类型恒可执行。
func TestCanvasPluginExecutable(t *testing.T) {
	prev := toolExecutionAvailable
	t.Cleanup(func() { toolExecutionAvailable = prev })

	toolExecutionAvailable = func() bool { return false }
	if canvasPluginExecutable(dm.ContentKindTool) {
		t.Fatal("runner 不可用时工具插件必须标记为不可执行")
	}
	for _, kind := range []string{dm.ContentKindNode, dm.ContentKindSkill, dm.ContentKindAgent} {
		if !canvasPluginExecutable(kind) {
			t.Fatalf("%s 不应受 runner 影响", kind)
		}
	}

	toolExecutionAvailable = func() bool { return true }
	if !canvasPluginExecutable(dm.ContentKindTool) {
		t.Fatal("runner 可用时工具插件必须可执行")
	}
}

func zipWith(t *testing.T, build func(*zip.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	build(writer)
	if err := writer.Close(); err != nil {
		t.Fatalf("构造 zip 失败: %v", err)
	}
	return buf.Bytes()
}

func TestExtractCanvasPluginRejectsTraversal(t *testing.T) {
	body := zipWith(t, func(writer *zip.Writer) {
		entry, _ := writer.Create("../escape.js")
		_, _ = entry.Write([]byte("x"))
	})
	target := filepath.Join(t.TempDir(), "pkg")
	if err := extractCanvasPluginPackage(body, target); err == nil {
		t.Fatal("路径穿越必须被拒绝")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(target), "escape.js")); err == nil {
		t.Fatal("穿越文件不应落盘")
	}
}

func TestExtractCanvasPluginRejectsSymlink(t *testing.T) {
	body := zipWith(t, func(writer *zip.Writer) {
		header := &zip.FileHeader{Name: "link.js"}
		header.SetMode(os.ModeSymlink | 0o777)
		entry, _ := writer.CreateHeader(header)
		_, _ = entry.Write([]byte("/etc/passwd"))
	})
	if err := extractCanvasPluginPackage(body, filepath.Join(t.TempDir(), "pkg")); err == nil {
		t.Fatal("符号链接必须被拒绝")
	}
}

func TestExtractCanvasPluginWritesNestedFiles(t *testing.T) {
	body := zipWith(t, func(writer *zip.Writer) {
		entry, _ := writer.Create("pkg/entry.js")
		_, _ = entry.Write([]byte("window.pluginNodes = {}"))
	})
	target := filepath.Join(t.TempDir(), "pkg")
	if err := extractCanvasPluginPackage(body, target); err != nil {
		t.Fatalf("合法包解压失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "pkg", "entry.js")); err != nil {
		t.Fatalf("嵌套入口未落盘: %v", err)
	}
}

func TestCompareCanvasPluginVersion(t *testing.T) {
	cases := []struct {
		left, right string
		want        int
	}{
		{"1.0.0", "1.0.0", 0},
		{"1.0.1", "1.0.0", 1},
		{"0.9.9", "1.0.0", -1},
		{"2.0", "1.9.9", 1},
	}
	for _, tc := range cases {
		if got := compareCanvasPluginVersion(tc.left, tc.right); got != tc.want {
			t.Fatalf("compare(%s,%s)=%d，期望 %d", tc.left, tc.right, got, tc.want)
		}
	}
}

func TestSplitPluginKey(t *testing.T) {
	kind, id := splitPluginKey("node:myNode")
	if kind != "node" || id != "myNode" {
		t.Fatalf("split 结果异常: %q %q", kind, id)
	}
	if kind, id := splitPluginKey("bad"); kind != "" || id != "" {
		t.Fatal("非法 key 必须返回空")
	}
}

func TestNormalizeInstallSkillAgents(t *testing.T) {
	got, err := normalizeInstallSkillAgents(dm.ContentKindSkill, []string{" CANVAS ", "storyboard", "canvas", "bad"})
	if err == nil {
		t.Fatal("未知作用域必须拒绝")
	}
	got, err = normalizeInstallSkillAgents(dm.ContentKindSkill, []string{" CANVAS ", "storyboard", "canvas"})
	if err != nil || len(got) != 2 || got[0] != "canvas" || got[1] != "storyboard" {
		t.Fatalf("作用域应归一、去重：%v %v", got, err)
	}
	if got, err := normalizeInstallSkillAgents(dm.ContentKindSkill, nil); err != nil || len(got) != 0 {
		t.Fatalf("未传作用域不应产生覆盖：%v %v", got, err)
	}
	if _, err := normalizeInstallSkillAgents(dm.ContentKindAgent, []string{"canvas"}); err == nil {
		t.Fatal("非技能包不得设置技能作用域")
	}
}

func TestSaveInstalledSkillAgentsUsesGivenDB(t *testing.T) {
	gdb := testutil.Open(t)
	if err := gdb.AutoMigrate(&model.UserData{}, &model.UserDataClock{}); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	cleanup := func() {
		gdb.Where("user_id = ? AND app_id = 0", 305).Delete(&model.UserData{})
		gdb.Where("user_id = ? AND app_id = 0", 305).Delete(&model.UserDataClock{})
	}
	cleanup()
	t.Cleanup(cleanup)

	// 显式置空全局 db.DB，验证不再依赖包级全局连接。
	prev := db.DB
	db.DB = nil
	t.Cleanup(func() { db.DB = prev })

	if err := saveInstalledSkillAgents(gdb, context.Background(), 305, "scope-guard", []string{"storyboard", "canvas"}); err != nil {
		t.Fatalf("写入 plugin.state 失败: %v", err)
	}
	var row model.UserData
	if err := gdb.Where("user_id = ? AND app_id = 0 AND namespace = 'plugin.state' AND item_key = ?", 305, "skill:scope-guard").First(&row).Error; err != nil {
		t.Fatalf("读取 plugin.state 失败: %v", err)
	}
	var val struct {
		Enabled *bool    `json:"enabled"`
		Agents  []string `json:"agents"`
	}
	if err := json.Unmarshal(row.Value, &val); err != nil || val.Enabled == nil || !*val.Enabled || len(val.Agents) != 2 || val.Agents[0] != "storyboard" || val.Agents[1] != "canvas" {
		t.Fatalf("plugin.state 内容异常: %+v err=%v", val, err)
	}
}
