package canvasapi

import (
	"encoding/json"
	"testing"

	"lingdong-api/internal/usermodel"
)

func TestBuildUserChatBody(t *testing.T) {
	entry := usermodel.ModelEntry{ModelID: "m"}
	history := []userChatMessage{
		{Role: "user", Content: "你好"},
		{Role: "assistant", Content: "你好，有什么可以帮你"},
	}
	content := []any{map[string]any{"type": "text", "text": "附件内容"}}
	raw, err := buildUserChatBody(entry, history, "看看这个", content)
	if err != nil {
		t.Fatalf("buildUserChatBody: %v", err)
	}
	var body struct {
		Model    string           `json:"model"`
		Messages []map[string]any `json:"messages"`
		Stream   bool             `json:"stream"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Model != "m" || !body.Stream {
		t.Fatalf("model/stream 不正确: %+v", body)
	}
	if len(body.Messages) != 3 {
		t.Fatalf("应包含 2 条历史 + 1 条当前，实际 %d", len(body.Messages))
	}
	last := body.Messages[2]
	if last["role"] != "user" {
		t.Fatalf("最后一条应为 user: %+v", last)
	}
	blocks, ok := last["content"].([]any)
	if !ok || len(blocks) != 2 {
		t.Fatalf("content 应为 text + 附件 blocks: %+v", last["content"])
	}
	first, _ := blocks[0].(map[string]any)
	if first["text"] != "看看这个" {
		t.Fatalf("首个 block 应为提示词: %+v", first)
	}
}

func TestBuildUserChatBodyHistoryLimit(t *testing.T) {
	entry := usermodel.ModelEntry{ModelID: "m"}
	history := make([]userChatMessage, 0, 30)
	for i := 0; i < 30; i++ {
		history = append(history, userChatMessage{Role: "user", Content: "x"})
	}
	raw, err := buildUserChatBody(entry, history, "now", nil)
	if err != nil {
		t.Fatalf("buildUserChatBody: %v", err)
	}
	var body struct {
		Messages []map[string]any `json:"messages"`
	}
	_ = json.Unmarshal(raw, &body)
	if len(body.Messages) != userChatContextLimit+1 {
		t.Fatalf("历史应裁剪到 %d，实际 %d", userChatContextLimit, len(body.Messages)-1)
	}
}
