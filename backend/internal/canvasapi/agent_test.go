package canvasapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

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

// 空正文仅允许 goalStart 合法且无附件/提及（恢复目标的隐藏续轮）。
func TestAgentPromptAllowed(t *testing.T) {
	validGoal := json.RawMessage(`{"id":"g1","revision":2}`)
	cases := []struct {
		name string
		in   agentRunInput
		want bool
	}{
		{name: "非空正文", in: agentRunInput{Prompt: "画一个太阳"}, want: true},
		{name: "空正文+合法goalStart", in: agentRunInput{Prompt: "  ", GoalStart: validGoal}, want: true},
		{name: "空正文+goalStart+空数组", in: agentRunInput{Prompt: "", GoalStart: validGoal, Attachments: json.RawMessage(`[]`), Mentions: json.RawMessage(`[]`)}, want: true},
		{name: "空正文无goalStart", in: agentRunInput{Prompt: "  "}, want: false},
		{name: "空正文+goalStart+附件", in: agentRunInput{Prompt: "", GoalStart: validGoal, Attachments: json.RawMessage(`[{"name":"a"}]`)}, want: false},
		{name: "空正文+goalStart+提及", in: agentRunInput{Prompt: "", GoalStart: validGoal, Mentions: json.RawMessage(`[{"id":"m1"}]`)}, want: false},
		{name: "goalStart为null", in: agentRunInput{Prompt: "", GoalStart: json.RawMessage(`null`)}, want: false},
		{name: "goalStart坏JSON", in: agentRunInput{Prompt: "", GoalStart: json.RawMessage(`{`)}, want: false},
		{name: "goalStart缺revision", in: agentRunInput{Prompt: "", GoalStart: json.RawMessage(`{"id":"g1"}`)}, want: false},
		{name: "goalStart空id", in: agentRunInput{Prompt: "", GoalStart: json.RawMessage(`{"id":" ","revision":1}`)}, want: false},
		{name: "goalStart非正revision", in: agentRunInput{Prompt: "", GoalStart: json.RawMessage(`{"id":"g1","revision":0}`)}, want: false},
		{name: "坏附件数据不算空", in: agentRunInput{Prompt: "", GoalStart: validGoal, Attachments: json.RawMessage(`{`)}, want: false},
	}
	for _, tc := range cases {
		if got := agentPromptAllowed(tc.in); got != tc.want {
			t.Fatalf("%s：agentPromptAllowed=%v want %v", tc.name, got, tc.want)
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

// token TTL 由环境变量控制，非法值必须回退默认 6h（不能变成 0 或负数）。
func TestAgentTokenTTL(t *testing.T) {
	t.Setenv("LD_CANVAS_AGENT_TOKEN_TTL", "2h")
	if got := agentTokenTTL(); got != 2*time.Hour {
		t.Fatalf("TTL=%v want 2h", got)
	}
	for _, value := range []string{"", "not-a-duration", "-1h", "0s"} {
		t.Setenv("LD_CANVAS_AGENT_TOKEN_TTL", value)
		if got := agentTokenTTL(); got != defaultAgentTokenTTL {
			t.Fatalf("%q 应回退默认值，得到 %v", value, got)
		}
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

// rawListLen 只认 JSON 数组：缺失/坏数据按 0，供「纯附件消息」入参校验使用。
func TestRawListLen(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want int
	}{
		{name: "缺失", raw: "", want: 0},
		{name: "空数组", raw: `[]`, want: 0},
		{name: "两项", raw: `[{"path":"a"},{"path":"b"}]`, want: 2},
		{name: "坏 JSON", raw: `{`, want: 0},
		{name: "非数组", raw: `{}`, want: 0},
	}
	for _, tc := range cases {
		if got := rawListLen(json.RawMessage(tc.raw)); got != tc.want {
			t.Fatalf("%s：rawListLen=%d want %d", tc.name, got, tc.want)
		}
	}
}
