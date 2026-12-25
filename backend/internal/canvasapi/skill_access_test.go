package canvasapi

import "testing"

func TestSkillReadableAndVisible(t *testing.T) {
	cases := []struct {
		name     string
		enabled  bool
		kind     string
		agents   []string
		readable bool
		visible  bool
	}{
		{name: "framework readable not selectable", enabled: true, kind: "framework", agents: []string{"canvas"}, readable: true, visible: false},
		{name: "canvas skill readable and selectable", enabled: true, kind: "workflow", agents: []string{"canvas"}, readable: true, visible: true},
		{name: "agents empty full scope", enabled: true, kind: "capability", agents: nil, readable: true, visible: true},
		{name: "disabled never", enabled: false, kind: "workflow", agents: []string{"canvas"}, readable: false, visible: false},
		{name: "other scope never", enabled: true, kind: "capability", agents: []string{"storyboard"}, readable: false, visible: false},
		{name: "framework other scope never", enabled: true, kind: "framework", agents: []string{"storyboard"}, readable: false, visible: false},
	}
	for _, item := range cases {
		if got := skillReadableForCanvas(item.enabled, item.agents); got != item.readable {
			t.Fatalf("%s: readable=%v want %v", item.name, got, item.readable)
		}
		if got := skillVisibleForCanvas(item.enabled, item.kind, item.agents); got != item.visible {
			t.Fatalf("%s: visible=%v want %v", item.name, got, item.visible)
		}
	}
}

func TestCanvasSkillRowsDedupesSlugBuiltinFirstAndIgnoresAgent(t *testing.T) {
	skills := []agentSkillContext{
		{ID: "user:video-workflow", Slug: "video-workflow", Source: "server", DisplayName: "同名市场技能", Enabled: true, Agents: []string{"canvas"}},
		{ID: "builtin:video-workflow", Slug: "video-workflow", Source: "builtin", DisplayName: "视频制作流程", Enabled: true, Agents: []string{"canvas"}},
		{ID: "builtin:framework", Slug: "canvas-foundation", Source: "builtin", Kind: "framework", Enabled: true, Agents: []string{"canvas"}},
		{ID: "user:storyboard-only", Slug: "storyboard-only", Source: "server", Enabled: true, Agents: []string{"storyboard"}},
		{ID: "user:disabled", Slug: "disabled", Source: "server", Enabled: false, Agents: []string{"canvas"}},
	}
	out := canvasSkillRows(skills)
	if len(out) != 1 || out[0]["name"] != "video-workflow" || out[0]["displayName"] != "视频制作流程" {
		t.Fatalf("全局可用池应内置优先去重、排除框架/停用/非画布技能：%v", out)
	}
}

func TestEffectiveSkillAgents(t *testing.T) {
	if got := effectiveSkillAgents([]string{"storyboard"}, []string{"canvas"}); len(got) != 1 || got[0] != "storyboard" {
		t.Fatalf("安装覆盖应优先：%v", got)
	}
	if got := effectiveSkillAgents(nil, []string{"canvas"}); len(got) != 1 || got[0] != "canvas" {
		t.Fatalf("无覆盖应回退 frontmatter：%v", got)
	}
	if got := effectiveSkillAgents(nil, nil); len(got) != 0 {
		t.Fatalf("两者都未声明保持空（全作用域可见）：%v", got)
	}
}

func TestCanvasSkillEntriesSortedBySlug(t *testing.T) {
	entries := canvasSkillEntries([]agentSkillContext{
		{Slug: "zeta", Source: "server", Enabled: true},
		{Slug: "alpha", Source: "server", Enabled: true},
	})
	if len(entries) != 2 || entries[0].Slug != "alpha" || entries[1].Slug != "zeta" {
		t.Fatalf("技能池应按 slug 稳定排序：%v", entries)
	}
}
