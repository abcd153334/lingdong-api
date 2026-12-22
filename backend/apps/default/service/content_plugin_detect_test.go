package service

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	dm "lingdong-api/apps/default/model"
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

func TestDetectSkillStandardFrontmatter(t *testing.T) {
	body := buildZip(t, map[string]string{
		"SKILL.md": "---\nname: xiaoluo-film-screenwriting\ndisplay_name: \"影视编剧创作\"\ndisplay_name_en: \"Screenwriting Studio\"\ndescription: \"从模糊创意到剧本大纲\"\ndescription_zh: \"中文说明\"\ndescription_en: \"English description\"\nversion: \"1.0.0\"\nauthor: \"AI漫剧短剧技能包\"\nmetadata:\n  displayName: 旧名称\n  version: 0.1.0\n  agents: [canvas]\n  kind: capability\n---\n\n# 正文\n",
	})
	got, err := DetectPackage(body)
	if err != nil {
		t.Fatalf("标准技能应通过: %v", err)
	}
	if got.Kind != "skill" || got.Slug != "xiaoluo-film-screenwriting" || got.Version != "1.0.0" || got.DisplayName != "影视编剧创作" || got.Author != "AI漫剧短剧技能包" {
		t.Fatalf("标准顶层字段应优先于旧 metadata：%+v", got)
	}
	doc, err := ParseSkillDoc([]byte("---\nname: legacy-skill\ndescription: 旧包\nmetadata:\n  displayName: 旧展示名\n  version: 1.2.3\n---\n"))
	if err != nil {
		t.Fatalf("旧包解析失败: %v", err)
	}
	if doc.DisplayName != "旧展示名" || doc.Version != "1.2.3" {
		t.Fatalf("旧 metadata 兼容失败：%+v", doc)
	}
}

func TestGroupMetaUpdatesPreserveConfiguredDisplayName(t *testing.T) {
	now := time.Now().UTC()
	detected := PackageDetected{DisplayName: "包内新名称", Description: "包描述", Author: "包作者"}
	configured := groupMetaUpdates(&dm.ContentPlugin{DisplayName: "服务端配置名称"}, detected, now)
	if _, exists := configured["display_name"]; exists {
		t.Fatalf("已配置展示名不应被发布覆盖：%+v", configured)
	}
	empty := groupMetaUpdates(&dm.ContentPlugin{}, detected, now)
	if empty["display_name"] != "包内新名称" || empty["description"] != "包描述" || empty["author"] != "包作者" {
		t.Fatalf("空展示名应回退包内元数据：%+v", empty)
	}
}

func TestDetectSkillMetadataVersion(t *testing.T) {
	body := buildZip(t, map[string]string{
		"SKILL.md": "---\nname: std-skill\ndescription: 标准技能\nmetadata:\n  displayName: 标准技能\n  version: 1.2.3\n---\n\n# 正文\n",
	})
	got, err := DetectPackage(body)
	if err != nil {
		t.Fatalf("标准 metadata.version 技能应通过: %v", err)
	}
	if got.Kind != "skill" || got.Slug != "std-skill" || got.Version != "1.2.3" || got.DisplayName != "标准技能" {
		t.Fatalf("检测结果不对: %+v", got)
	}
}

func TestDetectAgentWithBundledSkills(t *testing.T) {
	body := buildZip(t, map[string]string{
		"AGENT.md":                 "---\nname: agent-bundled\ndescription: 带技能\nmetadata:\n  displayName: 带技能\n  version: 1.0.0\nskills:\n  - video-workflow\n  - my-skill\n  - ext-skill\n---\n\n# 职责\n",
		"skills/my-skill/SKILL.md": "---\nname: my-skill\ndescription: 用户技能\nmetadata:\n  version: 1.0.0\n---\n",
	})
	got, err := DetectPackage(body)
	if err != nil {
		t.Fatalf("带随包技能的智能体包应通过: %v", err)
	}
	want := []CanvasPluginDependency{
		{Slug: "video-workflow", Kind: "builtin"},
		{Slug: "my-skill", Kind: "bundled"},
		{Slug: "ext-skill", Kind: "user"},
	}
	if len(got.Dependencies) != len(want) {
		t.Fatalf("依赖数量不对: %+v", got.Dependencies)
	}
	for index := range want {
		if got.Dependencies[index] != want[index] {
			t.Fatalf("依赖[%d] 期望 %+v，实际 %+v", index, want[index], got.Dependencies[index])
		}
	}
}

func TestDetectAgentRejectsInvalidBundledSkills(t *testing.T) {
	cases := map[string]map[string]string{
		"undeclared": {
			"AGENT.md":              "---\nname: agent-bad\ndescription: x\nmetadata:\n  version: 1.0.0\nskills: []\n---\n\n# 职责\n",
			"skills/ghost/SKILL.md": "---\nname: ghost\nversion: 1.0.0\ndescription: x\n---\n",
		},
		"builtin": {
			"AGENT.md":                       "---\nname: agent-bad\ndescription: x\nmetadata:\n  version: 1.0.0\nskills:\n  - video-workflow\n---\n\n# 职责\n",
			"skills/video-workflow/SKILL.md": "---\nname: video-workflow\nversion: 1.0.0\ndescription: x\n---\n",
		},
		"mismatch": {
			"AGENT.md":                 "---\nname: agent-bad\ndescription: x\nmetadata:\n  version: 1.0.0\nskills:\n  - my-skill\n---\n\n# 职责\n",
			"skills/my-skill/SKILL.md": "---\nname: other-name\nversion: 1.0.0\ndescription: x\n---\n",
		},
	}
	for name, files := range cases {
		if _, err := DetectPackage(buildZip(t, files)); !errors.Is(err, ErrPackageUnsupported) {
			t.Fatalf("%s 应拒绝，实际 %v", name, err)
		}
	}
}

func TestResolveCanvasPluginUploadPreservesDetectDetail(t *testing.T) {
	body := buildZip(t, map[string]string{"AGENT.md": "---\nname: bad-agent\ndescription: x\nmetadata:\n  version: 1.2\n---\n\n# x\n"})
	_, err := ResolveCanvasPluginUpload(context.Background(), nil, 1, body, "")
	if err == nil || !strings.Contains(err.Error(), "版本号必须是 x.y.z") {
		t.Fatalf("用户直传应保留检测细节，实际 %v", err)
	}
}
