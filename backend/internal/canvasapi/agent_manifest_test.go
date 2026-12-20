package canvasapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodeAgent(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("不是合法 JSON：%v", err)
	}
	return document
}

func TestMergeAgentManifestsOverrideReplacesBuiltin(t *testing.T) {
	builtin := [][]byte{
		[]byte(`{"id":"canvas-director","displayName":"出厂","source":"builtin","skills":["video-workflow"],"delegates":[],"instructions":"i","description":"d"}`),
		[]byte(`{"id":"canvas-writer","displayName":"编剧","source":"builtin","skills":[],"delegates":[],"instructions":"i","description":"d"}`),
	}
	user := [][]byte{
		[]byte(`{"id":"canvas-director","displayName":"我的导演","source":"builtin","overridden":false,"skills":["video-workflow"],"delegates":[],"instructions":"i","description":"d"}`),
		[]byte(`{"id":"my-agent","displayName":"自定义","source":"local","skills":[],"delegates":[],"instructions":"i","description":"d"}`),
	}
	merged := mergeAgentManifests(builtin, user)
	if len(merged) != 3 {
		t.Fatalf("合并后应有 3 条，得到 %d", len(merged))
	}
	first := decodeAgent(t, merged[0])
	if first["id"] != "canvas-director" || first["displayName"] != "我的导演" {
		t.Fatalf("覆盖应替换内置位置：%v", first)
	}
	if first["source"] != "local" || first["overridden"] != true {
		t.Fatalf("覆盖必须注入 source=local/overridden=true：%v", first)
	}
	if decodeAgent(t, merged[1])["id"] != "canvas-writer" {
		t.Fatalf("未覆盖内置应保留：%s", merged[1])
	}
	if decodeAgent(t, merged[2])["id"] != "my-agent" {
		t.Fatalf("自定义智能体应追加在末尾：%s", merged[2])
	}
}

func TestMergeAgentManifestsSkipsBrokenUserJSON(t *testing.T) {
	builtin := [][]byte{[]byte(`{"id":"canvas-director","displayName":"出厂"}`)}
	merged := mergeAgentManifests(builtin, [][]byte{[]byte(`{broken`)})
	if len(merged) != 1 || decodeAgent(t, merged[0])["displayName"] != "出厂" {
		t.Fatalf("损坏覆盖应回退内置：%s", merged)
	}
}

func TestNormalizeAgentForSave(t *testing.T) {
	raw := []byte(`{"id":"canvas-director","displayName":"我的导演","source":"builtin","overridden":true,"description":"d","instructions":"i","version":"1.0.0","skills":[],"delegates":[],"unknownField":"legacy"}`)
	normalized, err := normalizeAgentForSave(raw)
	if err != nil {
		t.Fatalf("规范化失败：%v", err)
	}
	document := decodeAgent(t, normalized)
	if document["source"] != "local" {
		t.Fatalf("保存必须把来源归一为 local：%v", document)
	}
	if _, exists := document["overridden"]; exists {
		t.Fatalf("派生字段不得落盘：%v", document)
	}
	if _, exists := document["unknownField"]; exists {
		t.Fatalf("未知字段必须按白名单剥离：%v", document)
	}
	if _, err := normalizeAgentForSave([]byte(`{broken`)); err == nil {
		t.Fatalf("非法 JSON 应被拒绝")
	}
	if _, err := normalizeAgentForSave([]byte(`null`)); err == nil {
		t.Fatalf("null 应被拒绝")
	}
}

func TestMergeAgentManifestsSkipsInvalidUserID(t *testing.T) {
	builtin := [][]byte{[]byte(`{"id":"canvas-director","displayName":"出厂"}`)}
	user := [][]byte{[]byte(`{"id":"../evil","displayName":"坏 id"}`)}
	merged := mergeAgentManifests(builtin, user)
	if len(merged) != 1 || decodeAgent(t, merged[0])["displayName"] != "出厂" {
		t.Fatalf("非法 id 的用户文件应被跳过：%s", merged)
	}
}

func TestAgentReferrerNames(t *testing.T) {
	agents := map[string]agentManifestWire{
		"canvas-director": {ID: "canvas-director", DisplayName: "导演", Delegates: []string{"canvas-writer", "helper"}},
		"helper":          {ID: "helper", DisplayName: "助手", Delegates: []string{"canvas-writer"}},
		"canvas-writer":   {ID: "canvas-writer", DisplayName: "编剧"},
	}
	if got := agentReferrerNames(agents, "canvas-writer"); len(got) != 2 || got[0] != "助手" || got[1] != "导演" {
		t.Fatalf("应列出全部引用者名称：%v", got)
	}
	if got := agentReferrerNames(agents, "canvas-writer"); len(got) == 0 {
		t.Fatalf("内置委派引用应被保留用于非内置校验")
	}
	if got := agentReferrerNames(agents, "nobody"); len(got) != 0 {
		t.Fatalf("无引用应为空：%v", got)
	}
}

func TestParseSkillFrontmatter(t *testing.T) {
	meta := parseSkillFrontmatter("---\nname: demo\ndescription: demo\ntags: [短剧, 分镜]\nmetadata:\n  agents: [storyboard]\n  kind: capability\n  category: 提示词\n---\n\n正文\n")
	if len(meta.Agents) != 1 || meta.Agents[0] != "storyboard" {
		t.Fatalf("metadata.agents 解析错误：%v", meta.Agents)
	}
	if meta.Kind != "capability" || meta.Category != "提示词" {
		t.Fatalf("kind/category 解析错误：%+v", meta)
	}
	if len(meta.Tags) != 2 || meta.Tags[0] != "短剧" {
		t.Fatalf("tags 解析错误：%v", meta.Tags)
	}
	flow := parseSkillFrontmatter("---\nname: flow\nmetadata: { agents: [canvas], kind: workflow }\n---\n")
	if len(flow.Agents) != 1 || flow.Agents[0] != "canvas" || flow.Kind != "workflow" {
		t.Fatalf("流式 metadata 解析错误：%+v", flow)
	}
}

func validAgentJSON(id, skills, delegates string) string {
	return `{"id":"` + id + `","displayName":"自测智能体","description":"用于自测","instructions":"按规则执行","version":"1.0.0","skills":[` +
		skills + `],"delegates":[` + delegates + `]}`
}

// 依赖 sync-canvas-builtin.mjs 生成的 canvasbuiltin 资产（agents.json / skills.json）。
func TestValidateAgentManifest(t *testing.T) {
	if err := validateAgentManifest(0, "agent-ok", []byte(validAgentJSON(
		"agent-ok", `"video-workflow"`, `"canvas-writer"`,
	))); err != nil {
		t.Fatalf("合法智能体应通过校验：%v", err)
	}
	if err := validateAgentManifest(0, "agent-ok", []byte(validAgentJSON("agent-ok", ``, ``))); err != nil {
		t.Fatalf("空技能与不可委派应允许：%v", err)
	}
	if err := validateAgentManifest(0, "agent-ok", []byte(validAgentJSON("agent-ok", `"canvas-foundation"`, ``))); err == nil ||
		!strings.Contains(err.Error(), "框架技能") {
		t.Fatalf("框架技能应被拒绝：%v", err)
	}
	if err := validateAgentManifest(0, "agent-ok", []byte(validAgentJSON("agent-ok", `"missing-skill"`, ``))); err == nil ||
		!strings.Contains(err.Error(), "技能不存在") {
		t.Fatalf("缺失技能应被拒绝：%v", err)
	}
	if err := validateAgentManifest(0, "agent-ok", []byte(validAgentJSON("agent-ok", ``, `"agent-ok"`))); err == nil ||
		!strings.Contains(err.Error(), "不能委派给自己") {
		t.Fatalf("自委派应被拒绝：%v", err)
	}
	if err := validateAgentManifest(0, "agent-ok", []byte(validAgentJSON("agent-ok", ``, `"missing-agent"`))); err == nil ||
		!strings.Contains(err.Error(), "可委派智能体不存在") {
		t.Fatalf("悬空委派应被拒绝：%v", err)
	}
	if err := validateAgentManifest(0, "other-id", []byte(validAgentJSON("agent-ok", ``, ``))); err == nil ||
		!strings.Contains(err.Error(), "路径不一致") {
		t.Fatalf("id 与路径不一致应被拒绝：%v", err)
	}
	if err := validateAgentManifest(0, "agent-ok", []byte(`{"id":"agent-ok","displayName":"x","description":"","instructions":"i","version":"1.0.0"}`)); err == nil {
		t.Fatalf("空描述应被拒绝")
	}
	if err := validateAgentManifest(0, "agent-ok", []byte(validAgentJSON("agent-ok", `"comfyui-graph-adapter"`, ``))); err == nil ||
		!strings.Contains(err.Error(), "不可用") {
		t.Fatalf("非 canvas 作用域的内置技能应被拒绝：%v", err)
	}
	if err := validateAgentManifest(0, "agent-ok", []byte(`{"id":"agent-ok","displayName":"x","description":"d","instructions":"i","skills":[],"delegates":[]}`)); err == nil ||
		!strings.Contains(err.Error(), "版本") {
		t.Fatalf("缺失版本应被拒绝：%v", err)
	}
}

func TestFindDelegateCycle(t *testing.T) {
	agents := map[string]agentManifestWire{
		"a": {ID: "a", Delegates: []string{"b"}},
		"b": {ID: "b", Delegates: []string{"c"}},
		"c": {ID: "c", Delegates: []string{"a"}},
	}
	if cycle := findDelegateCycle(agents); cycle == "" {
		t.Fatalf("应检测到委派环")
	}
	delete(agents, "c")
	agents["b"] = agentManifestWire{ID: "b", Delegates: []string{}}
	if cycle := findDelegateCycle(agents); cycle != "" {
		t.Fatalf("无环图不应报环：%s", cycle)
	}
}

func TestFilterAgentSkillPool(t *testing.T) {
	skills := []agentSkillContext{
		{Slug: "canvas-foundation", Kind: "framework"},
		{Slug: "video-workflow", DisplayName: "视频制作流程"},
		{Slug: "secret-skill", DisplayName: "池外"},
		{Slug: "market-skill", Source: "server", DisplayName: "市场技能"},
	}
	agent := agentManifestWire{ID: "agent-x", Skills: []string{"video-workflow", "market-skill", "canvas-foundation"}}
	out := filterAgentSkillPool(skills, agent)
	if len(out) != 2 {
		t.Fatalf("技能池应有 2 项，得到 %d：%v", len(out), out)
	}
	if out[0]["name"] != "video-workflow" || out[1]["name"] != "user:market-skill" {
		t.Fatalf("技能池身份或顺序不对：%v", out)
	}
	if empty := filterAgentSkillPool(skills, agentManifestWire{ID: "empty"}); len(empty) != 0 {
		t.Fatalf("空技能池应返回空数组：%v", empty)
	}
}
