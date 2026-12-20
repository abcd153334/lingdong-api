package service

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	dm "lingdong-api/apps/default/model"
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
