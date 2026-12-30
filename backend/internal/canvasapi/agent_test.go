package canvasapi

import (
	"encoding/json"
	"strings"
	"testing"

	"lingdong-api/internal/usermodel"
)

// runId/sessionFile 是邮箱与事件的路由键，字符集必须严格：
// 允许的文件名/ULID 通过，路径分隔符、上跳与超长一律拒绝。
func TestAgentRunIDValidation(t *testing.T) {
	ok := []string{
		"01HX0000000000000000000000",
		"run-1",
		"a.jsonl",
		"session_2026-12-12.v1",
	}
	for _, value := range ok {
		if !agentIDValid(value) {
			t.Fatalf("%q 应当合法", value)
		}
	}
	bad := []string{
		"",
		"a/b",
		`a\b`,
		"..",
		"a b",
		"会话.jsonl",
		strings.Repeat("a", 129),
	}
	for _, value := range bad {
		if agentIDValid(value) {
			t.Fatalf("%q 应当被拒绝", value)
		}
	}
}

// payload 里绝不能出现 token：token 只在执行前由 context 临时签发。
func TestAgentRunInputToMapHasNoToken(t *testing.T) {
	in := agentRunInput{
		Prompt: "画一个太阳", CanvasID: "c1", AgentID: "canvas-director",
		SkillID: "canvas", EntryID: "cloud:gpt", ProviderID: "v1", ModelID: "gpt",
		ThinkingLevel: "medium", StreamingBehavior: "steer",
	}
	got := in.toMap("run-1", "run-1.jsonl")
	if _, exists := got["token"]; exists {
		t.Fatalf("payload 不允许携带 token：%v", got)
	}
	if got["runId"] != "run-1" || got["sessionFile"] != "run-1.jsonl" || got["agentId"] != "canvas-director" {
		t.Fatalf("runId/sessionFile/agentId 必须落到 payload：%v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if strings.Contains(string(raw), `"token"`) {
		t.Fatalf("序列化后仍出现 token 字段：%s", raw)
	}
}

// goalStart 必须原样透传到 worker 入参；缺失/空值时按 null 传递。
func TestAgentRunInputToMapGoalStart(t *testing.T) {
	in := agentRunInput{Prompt: "", GoalStart: json.RawMessage(`{"id":"g1","revision":2}`)}
	got := in.toMap("run-1", "run-1.jsonl")
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if !strings.Contains(string(raw), `"goalStart":{"id":"g1","revision":2}`) {
		t.Fatalf("goalStart 未透传：%s", raw)
	}
	empty := agentRunInput{Prompt: "你好"}
	rawEmpty, err := json.Marshal(empty.toMap("run-1", "run-1.jsonl"))
	if err != nil {
		t.Fatalf("序列化失败：%v", err)
	}
	if !strings.Contains(string(rawEmpty), `"goalStart":null`) {
		t.Fatalf("缺省 goalStart 应为 null：%s", rawEmpty)
	}
}

// goalStart 边界只做形状校验；空正文/附件等消息语义由运行时单点判定。
func TestHasAgentGoalStart(t *testing.T) {
	valid := []string{`{"id":"g1","revision":2}`, `{"id":"  g1  ","revision":1}`}
	for _, raw := range valid {
		if !hasAgentGoalStart(json.RawMessage(raw)) {
			t.Fatalf("%s 应为合法 goalStart", raw)
		}
	}
	invalid := []string{"", "null", "{", `{"id":"g1"}`, `{"id":" ","revision":1}`, `{"id":"g1","revision":0}`, `{"id":"g1","revision":-1}`, `{"id":"g1","revision":1.5}`}
	for _, raw := range invalid {
		if hasAgentGoalStart(json.RawMessage(raw)) {
			t.Fatalf("%s 应被拒绝", raw)
		}
	}
}

// worker 结构化业务错误按状态映射，禁止统一压成 503；未知状态才按执行节点不可用。
func TestAgentSessionErrorDef(t *testing.T) {
	cases := []struct {
		status int
		code   string
		http   int
	}{
		{400, "canvas_agent_invalid", 400},
		{404, "canvas_agent_not_found", 404},
		{409, "canvas_agent_conflict", 409},
		{500, "canvas_worker_unavailable", 503},
		{0, "canvas_worker_unavailable", 503},
	}
	for _, tc := range cases {
		def := agentSessionErrorDef(tc.status)
		if def.Code != tc.code || def.HTTP != tc.http {
			t.Fatalf("status=%d 映射为 %s/%d，期望 %s/%d", tc.status, def.Code, def.HTTP, tc.code, tc.http)
		}
	}
}

// 模型可用性：必须启用、能力为 llm；需要图片输入时还必须由平台契约声明
// `capabilities.llm.inputs.image`。
//
// 自定义模型（BYOK）已清退：条目不再带 `Dialect`/`Capabilities`，
// 原「契约关闭 tools」「对话协议可用」判据对云端条目恒不生效，已删除。
func TestAgentEntryUsable(t *testing.T) {
	cases := []struct {
		name          string
		entry         usermodel.ModelEntry
		requireVision bool
		want          bool
	}{
		{name: "启用且 llm", entry: usermodel.ModelEntry{Enabled: true, Capability: "llm"}, want: true},
		{name: "未启用", entry: usermodel.ModelEntry{Enabled: false, Capability: "llm"}, want: false},
		{name: "非 llm", entry: usermodel.ModelEntry{Enabled: true, Capability: "image"}, want: false},
		{
			name:          "需要图片输入但契约不可用",
			entry:         usermodel.ModelEntry{Enabled: true, Capability: "llm"},
			requireVision: true,
			want:          false,
		},
	}
	for _, tc := range cases {
		if got := agentEntryUsable(tc.entry, tc.requireVision); got != tc.want {
			t.Fatalf("%s：agentEntryUsable=%v want %v", tc.name, got, tc.want)
		}
	}
}

// 聊天路径在既有助手可用性上叠加音频输入要求；无契约/DB 时不放行音频能力。
func TestChatEntryUsableRequireAudio(t *testing.T) {
	entry := usermodel.ModelEntry{Enabled: true, Capability: "llm"}
	if !chatEntryUsable(entry, false, false) {
		t.Fatal("普通 llm 条目应可用于聊天")
	}
	if chatEntryUsable(entry, false, true) {
		t.Fatal("缺少平台契约音频输入能力时不应放行 requireAudio")
	}
	if chatEntryUsable(usermodel.ModelEntry{Enabled: false, Capability: "llm"}, false, false) {
		t.Fatal("未启用条目不可用")
	}
	if chatEntryUsable(usermodel.ModelEntry{Enabled: true, Capability: "image"}, false, false) {
		t.Fatal("非 llm 条目不可用")
	}
}

// token TTL 固定为默认 6h（原环境变量覆盖已移除）。
func TestAgentTokenTTL(t *testing.T) {
	if got := agentTokenTTL(); got != defaultAgentTokenTTL {
		t.Fatalf("TTL=%v want %v", got, defaultAgentTokenTTL)
	}
}

// 项目设置投影：只取 settings.canvas；缺失/坏数据返回空对象，不能把整份设置当成画布设置。
func TestCanvasSettingsOf(t *testing.T) {
	raw := []byte(`{"aspectRatio":"9:16","canvas":{"assistant":{"modelEntryId":"m1"},"image":{"modelEntryId":"img"}}}`)
	canvas := canvasSettingsOf(raw)
	assistant, ok := canvas["assistant"].(map[string]any)
	if !ok || assistant["modelEntryId"] != "m1" {
		t.Fatalf("canvas.assistant 读取失败：%v", canvas)
	}
	if _, exists := canvas["aspectRatio"]; exists {
		t.Fatalf("顶层字段不应进入 canvas：%v", canvas)
	}
	if got := canvasSettingsOf([]byte(`{"aspectRatio":"9:16"}`)); len(got) != 0 {
		t.Fatalf("无 canvas 时应返回空对象：%v", got)
	}
	if got := canvasSettingsOf(nil); len(got) != 0 {
		t.Fatalf("空数据应返回空对象：%v", got)
	}
}
