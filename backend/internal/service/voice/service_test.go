package voice

import (
	"strings"
	"testing"

	"lingdong-api/internal/model"
)

func TestUpstreamPrefix(t *testing.T) {
	id := newVoiceID()
	if !strings.HasPrefix(id, "ldv_") {
		t.Fatalf("音色 ID 应以 ldv_ 开头: %q", id)
	}
	prefix := upstreamPrefix(id)
	if len(prefix) == 0 || len(prefix) > 10 {
		t.Fatalf("prefix 长度非法: %q", prefix)
	}
	for _, r := range prefix {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			t.Fatalf("prefix 只允许字母数字: %q", prefix)
		}
	}
}

func TestMapUpstreamStatus(t *testing.T) {
	cases := map[string]string{
		"OK":         StatusReady,
		"DEPLOYING":  StatusProcessing,
		"UNDEPLOYED": StatusFailed,
		"":           StatusProcessing,
	}
	for in, want := range cases {
		if got := mapUpstreamStatus(in); got != want {
			t.Fatalf("mapUpstreamStatus(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestViewOfHidesUpstreamFields(t *testing.T) {
	rec := &model.AudioVoice{
		ID: "ldv_abc", ModelID: "m", Type: TypeDesign, Name: "n", Status: StatusReady,
		ChannelID: 9, AdapterID: "qwen-audio", UpstreamVoiceID: "secret-upstream",
		PreviewKey: "audio-voices/ldv_abc/preview",
	}
	v := viewOf(rec)
	if v.PreviewURL != "/v1/audio/voices/ldv_abc/preview" || !v.PreviewAvailable {
		t.Fatalf("预览字段错误: %+v", v)
	}
	if strings.Contains(v.PreviewURL, "secret-upstream") || strings.Contains(v.Name, "secret-upstream") {
		t.Fatal("对外视图不得暴露上游音色 ID")
	}
}
