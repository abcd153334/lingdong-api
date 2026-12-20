package canvasapi

import (
	"encoding/json"
	"testing"
	"time"

	"lingdong-api/internal/model"
)

func TestNormalizeRel(t *testing.T) {
	ok := map[string]string{
		"":                       "",
		"画布1.json":               "画布1.json",
		"assets/a.png":           "assets/a.png",
		"assets\\a.png":          "assets/a.png",
		"assets/./a.png":         "assets/a.png",
		"assets/node/../a.png":   "assets/a.png",
		"assets/trumanMap/x.glb": "assets/trumanMap/x.glb",
	}
	for input, want := range ok {
		got, err := normalizeRel(input)
		if err != nil {
			t.Fatalf("normalizeRel(%q) 期望合法，得到错误 %v", input, err)
		}
		if got != want {
			t.Fatalf("normalizeRel(%q) = %q，期望 %q", input, got, want)
		}
	}

	bad := []string{
		"/etc/passwd",
		"../escape",
		"assets/../../escape",
		"C:/windows/system32",
		"assets/a.png:stream",
		"con",
		"assets/con.txt",
		"assets/a.png.",
		"assets/a.png ",
		"assets/a\x00.png",
		"assets/a\n.png",
	}
	for _, input := range bad {
		if _, err := normalizeRel(input); err == nil {
			t.Fatalf("normalizeRel(%q) 期望被拒绝，实际通过", input)
		}
	}
}

func TestRevisionOf(t *testing.T) {
	a := revisionOf([]byte("hello"))
	b := revisionOf([]byte("hello"))
	c := revisionOf([]byte("hello!"))
	if len(a) != 32 {
		t.Fatalf("revision 长度应为 32，得到 %d", len(a))
	}
	if a != b {
		t.Fatalf("相同内容必须得到相同 revision")
	}
	if a == c {
		t.Fatalf("不同内容必须得到不同 revision")
	}
	// 与桌面 `sha256(bytes)[:32]` 对齐的固定向量（防止有人改成 16 位或换算法）。
	if a != "2cf24dba5fb0a30e26e83b2ac5b9e29e" {
		t.Fatalf("revision 算法与桌面不一致：%s", a)
	}
}

func TestTextEncodingRoundTrip(t *testing.T) {
	cases := []string{encUTF8, encUTF8BOM, encUTF16LE, encUTF16BE}
	const text = "画布 canvas 1\n第二行"
	for _, enc := range cases {
		raw := encodeText(text, enc)
		decoded := decodeText(raw)
		if decoded.Text != text {
			t.Fatalf("%s 往返失败：%q", enc, decoded.Text)
		}
		if decoded.Encoding != enc {
			t.Fatalf("%s 往返编码识别错误：%s", enc, decoded.Encoding)
		}
	}
	// 未知编码按 UTF-8 写出，且不擅自加 BOM。
	if got := encodeText("x", "gbk"); string(got) != "x" {
		t.Fatalf("未知编码应按 UTF-8 写出，得到 %q", got)
	}
}

func TestParseRange(t *testing.T) {
	start, length, ok := parseRange("bytes=0-99")
	if !ok || start != 0 || length != 100 {
		t.Fatalf("bytes=0-99 → %d,%d,%v", start, length, ok)
	}
	start, length, ok = parseRange("bytes=100-")
	if !ok || start != 100 || length != 0 {
		t.Fatalf("bytes=100- → %d,%d,%v", start, length, ok)
	}
	for _, raw := range []string{"", "bytes=", "bytes=abc-def", "bytes=5-1", "items=0-1", "bytes=0-1,2-3"} {
		if _, _, ok := parseRange(raw); ok {
			t.Fatalf("非法 Range %q 应被忽略", raw)
		}
	}
}

func TestMaterializeProjectJSON(t *testing.T) {
	settings, err := model.NewJSON(map[string]any{
		"canvas":      map[string]any{"canvasLayoutMode": "grid"},
		"aspectRatio": "9:16",
		"styleName":   "写实",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	row := projectRow{
		ID:        "01JABCDEFGHJKMNPQRSTVWXYZ0",
		Name:      "云端画布",
		Settings:  settings,
		Revision:  3,
		CreatedAt: now,
		UpdatedAt: now,
	}
	body, err := materializeProjectJSON(&row)
	if err != nil {
		t.Fatal(err)
	}
	var view projectJSONView
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatal(err)
	}
	if view.Origin != "cloud" || view.CloudID != row.ID || view.Mode != "canvas" {
		t.Fatalf("投影的 origin/mode 不正确：%+v", view)
	}
	if view.EpisodeCount != 0 {
		t.Fatalf("云端画布项目 episode_count 必须为 0")
	}
	if view.AspectRatio != "9:16" || view.StyleName != "写实" {
		t.Fatalf("设置投影缺失：%+v", view)
	}
	if _, ok := view.Settings["canvas"]; !ok {
		t.Fatalf("settings.canvas 必须原样透传")
	}
	if view.UpdatedAt != "2026-12-11T10:00:00Z" {
		t.Fatalf("updated_at 格式应为 RFC3339：%s", view.UpdatedAt)
	}
}

func TestAgentPathRejectsTraversal(t *testing.T) {
	if _, err := agentPath(1, "../x"); err == nil {
		t.Fatal("智能体 id 不得允许路径穿越")
	}
	if _, err := agentPath(1, "a/b"); err == nil {
		t.Fatal("智能体 id 不得允许分隔符")
	}
	if _, err := agentPath(1, ""); err == nil {
		t.Fatal("智能体 id 不得为空")
	}
	if _, err := agentPath(1, "agent-01"); err != nil {
		t.Fatalf("合法智能体 id 被拒：%v", err)
	}
}
