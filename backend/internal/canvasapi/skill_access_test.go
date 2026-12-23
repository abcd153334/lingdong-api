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

func TestFilterAgentSkillPoolDedupesSlugBuiltinFirst(t *testing.T) {
	skills := []agentSkillContext{
		{Slug: "video-workflow", Source: "builtin", DisplayName: "视频制作流程"},
		{Slug: "video-workflow", Source: "server", DisplayName: "同名市场技能"},
	}
	agent := agentManifestWire{ID: "agent-x", Skills: []string{"video-workflow"}}
	out := filterAgentSkillPool(skills, agent)
	if len(out) != 1 || out[0]["name"] != "video-workflow" {
		t.Fatalf("同名技能应内置优先且只投影一条：%v", out)
	}
}
