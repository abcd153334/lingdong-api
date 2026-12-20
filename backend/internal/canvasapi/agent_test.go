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
