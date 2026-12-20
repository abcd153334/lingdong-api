package service

import (
	"archive/zip"
	"bytes"
	"errors"
	"testing"
)

func buildZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, content := range files {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatalf("创建 zip 条目失败: %v", err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatalf("写入 zip 条目失败: %v", err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("关闭 zip 失败: %v", err)
	}
	return buf.Bytes()
}

const skillMD = `---
name: short-drama-director
version: 1.0.0
description: 短剧全流程导演
author: 灵动
---

# 短剧
`

func TestDetectSkillInNestedDir(t *testing.T) {
	body := buildZip(t, map[string]string{
		"short-drama-director/SKILL.md":    skillMD,
		"short-drama-director/agents/x.md": "# 参考",
	})
	got, err := DetectPackage(body)
	if err != nil {
		t.Fatalf("合法技能包应通过: %v", err)
	}
	if got.Kind != "skill" || got.Slug != "short-drama-director" || got.Version != "1.0.0" {
		t.Fatalf("检测结果不对: %+v", got)
	}
	if got.DisplayName != "short-drama-director" || got.Author != "灵动" {
		t.Fatalf("组级元数据不对: %+v", got)
	}
}

func TestDetectSkillFlatRoot(t *testing.T) {
	body := buildZip(t, map[string]string{"SKILL.md": skillMD})
	got, err := DetectPackage(body)
	if err != nil || got.Slug != "short-drama-director" {
		t.Fatalf("平铺技能包应识别，got=%+v err=%v", got, err)
	}
}

func TestDetectSkillMissingVersion(t *testing.T) {
	body := buildZip(t, map[string]string{
		"SKILL.md": "---\nname: demo\ndescription: x\n---\n",
	})
	if _, err := DetectPackage(body); !errors.Is(err, ErrPackageUnsupported) {
		t.Fatalf("缺版本应拒绝，实际 %v", err)
	}
}

func TestDetectNodePluginJSON(t *testing.T) {
	body := buildZip(t, map[string]string{
		"plugin.json": `{"schema":1,"kind":"node","id":"my-node","name":"myNode","displayName":"我的节点","version":"2.1.0"}`,
	})
	got, err := DetectPackage(body)
	if err != nil {
		t.Fatalf("合法节点包应通过: %v", err)
	}
	if got.Kind != "node" || got.Slug != "my-node" || got.Version != "2.1.0" || got.DisplayName != "我的节点" {
		t.Fatalf("检测结果不对: %+v", got)
	}
}

func TestDetectPluginJSONInvalidKind(t *testing.T) {
	body := buildZip(t, map[string]string{
		"plugin.json": `{"schema":1,"kind":"skill","id":"x","name":"x","version":"1.0.0"}`,
	})
	if _, err := DetectPackage(body); !errors.Is(err, ErrPackageUnsupported) {
		t.Fatalf("非法 kind 应拒绝，实际 %v", err)
	}
}

func TestDetectAgentMD(t *testing.T) {
	body := buildZip(t, map[string]string{
		"AGENT.md": "---\nname: crew\ndescription: 负责拆镜头\nmetadata:\n  displayName: 分镜组\n  version: 1.2.3\n---\n\n# 职责\n",
	})
	got, err := DetectPackage(body)
	if err != nil || got.Kind != "agent" || got.Slug != "crew" || got.DisplayName != "分镜组" || got.Version != "1.2.3" {
		t.Fatalf("智能体检测结果不对: %+v err=%v", got, err)
	}
}

func TestDetectRejectsLegacyTeamPackage(t *testing.T) {
	body := buildZip(t, map[string]string{
		"team.json": `{"id":"crew","name":"团队","version":"1.2.3"}`,
	})
	if _, err := DetectPackage(body); !errors.Is(err, ErrPackageUnsupported) {
		t.Fatalf("旧 team.json 包应明确拒绝，实际 %v", err)
	}
}

func TestDetectRejectsUnsafePath(t *testing.T) {
	body := buildZip(t, map[string]string{
		"../evil/SKILL.md": skillMD,
	})
	if _, err := DetectPackage(body); !errors.Is(err, ErrPackageUnsupported) {
		t.Fatalf("含 .. 的包应拒绝，实际 %v", err)
	}
}

func TestDetectSkipsMacOSX(t *testing.T) {
	body := buildZip(t, map[string]string{
		"SKILL.md":            skillMD,
		"__MACOSX/._SKILL.md": "junk",
		".DS_Store":           "junk",
	})
	if _, err := DetectPackage(body); err != nil {
		t.Fatalf("应忽略 __MACOSX 与点文件: %v", err)
	}
}

func TestNormalizeSkillSlug(t *testing.T) {
	// 与桌面 skill-library-service.slugOf 使用同一组用例，防止跨语言算法漂移。
	cases := map[string]string{
		"short-drama-director": "short-drama-director",
		"Short Drama Director": "short-drama-director",
		"  a__b  ":             "a-b",
		"A__B":                 "a-b",
		"a - b":                "a---b",
		"  a--b  ":             "a--b",
		"a__--__b":             "a----b",
		"中文":                   "",
	}
	for input, want := range cases {
		if got := normalizeSkillSlug(input); got != want {
			t.Fatalf("normalizeSkillSlug(%q)=%q，期望 %q", input, got, want)
		}
	}
}

func TestCleanPackageFileName(t *testing.T) {
	cases := map[string]string{
		`C:\tmp\canvas.zip`: "canvas.zip",
		"  demo.zip  ":      "demo.zip",
		"":                  "package.zip",
		"a\x00b.zip":        "ab.zip",
	}
	for input, want := range cases {
		if got := cleanPackageFileName(input); got != want {
			t.Fatalf("cleanPackageFileName(%q) = %q，期望 %q", input, got, want)
		}
	}
}
