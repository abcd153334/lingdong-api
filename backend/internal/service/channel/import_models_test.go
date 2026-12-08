package channel

import (
	"errors"
	"strings"
	"testing"

	"lingdong-api/internal/model"
)

func TestSafeModelID(t *testing.T) {
	cases := map[string]string{
		"gpt-4o":            "gpt-4o",
		"openai/gpt-4o":     "openai-gpt-4o",
		" a b ":             "a-b",
		"provider/model:v1": "provider-model:v1",
		"a\rb":              "a-b",
	}
	for in, want := range cases {
		if got := safeModelID(in); got != want {
			t.Fatalf("safeModelID(%q)=%q want %q", in, got, want)
		}
	}
}

func TestValidPlatformModelID(t *testing.T) {
	for _, id := range []string{"gpt-4o", "provider:model", "模型-1"} {
		if !validPlatformModelID(id) {
			t.Fatalf("%q 应合法", id)
		}
	}
	for _, id := range []string{"", "a/b", "a b", "a?b", "a#b", "a%b", "a\rb"} {
		if validPlatformModelID(id) {
			t.Fatalf("%q 应非法", id)
		}
	}
}

// TestEnsureImportChannelEnabled 守住「停用渠道整批拒绝」的导入契约。
func TestEnsureImportChannelEnabled(t *testing.T) {
	if err := ensureImportChannelEnabled(&model.Channel{Status: model.ChannelStatusEnabled}); err != nil {
		t.Fatalf("启用渠道不应被拒: %v", err)
	}
	err := ensureImportChannelEnabled(&model.Channel{Status: model.ChannelStatusDisabled})
	var re *ImportRequestError
	if !errors.As(err, &re) || !strings.Contains(re.Message, "已停用") {
		t.Fatalf("停用渠道应返回可读的 ImportRequestError，实际 %v", err)
	}
}
