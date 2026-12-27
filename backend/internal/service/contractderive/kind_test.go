package contractderive

import (
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
)

func TestNormalizeRuleKindUsesModality(t *testing.T) {
	cases := []struct {
		name     string
		modality string
		kind     string
		want     string
	}{
		{name: "audio 空 kind 回填 tts", modality: "audio", kind: "", want: "tts"},
		{name: "audio 错误 kind 纠正 tts", modality: "audio", kind: "asr", want: "tts"},
		{name: "asr 空 kind 回填 asr", modality: "asr", kind: "", want: "asr"},
		{name: "chat 映射 llm", modality: "chat", kind: "llm", want: "llm"},
		{name: "video 保持 video", modality: "video", kind: "video", want: "video"},
		{name: "未知模态保持原 kind", modality: "embedding", kind: "custom", want: "custom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeRuleKind(model.Model{Modality: tc.modality}, modelcap.Rules{Kind: tc.kind})
			if got.Kind != tc.want {
				t.Fatalf("NormalizeRuleKind(%s, %q) = %q, want %q", tc.modality, tc.kind, got.Kind, tc.want)
			}
		})
	}
}
