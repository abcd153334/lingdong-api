package contractderive

import (
	"testing"

	"lingdong-api/internal/modelcap"
)

func TestNormalizeLanguageLabels(t *testing.T) {
	rules := modelcap.Rules{
		TTS: &modelcap.TtsRules{
			Languages: []modelcap.Option{{Value: "zh"}, {Value: "zh-yue"}, {Value: "custom", Label: "自定义"}},
			VoiceDesign: &modelcap.VoiceDesignRules{
				Enabled:   true,
				Languages: []modelcap.Option{{Value: "en"}},
			},
			VoiceClone: &modelcap.VoiceCloneRules{
				Enabled:   true,
				Languages: []modelcap.Option{{Value: "fil"}},
			},
			Voices: []modelcap.VoiceOption{{
				Value:     "v1",
				Languages: []modelcap.Option{{Value: "tl"}, {Value: "ja", Label: "既有标签"}},
			}},
		},
		ASR: &modelcap.AsrRules{
			ResponseFormats: []modelcap.Option{{Value: "json"}},
			Languages:       []modelcap.Option{{Value: "kmr"}, {Value: "mhr"}},
		},
	}
	got := NormalizeLanguageLabels(rules)
	if got.TTS.Languages[0].Label != "中文（普通话）" || got.TTS.Languages[1].Label != "广东话" {
		t.Fatalf("tts languages labels = %+v", got.TTS.Languages)
	}
	if got.TTS.Languages[2].Label != "自定义" {
		t.Fatalf("unknown language label should be preserved: %+v", got.TTS.Languages[2])
	}
	if got.TTS.VoiceDesign.Languages[0].Label != "英语" {
		t.Fatalf("design languages labels = %+v", got.TTS.VoiceDesign.Languages)
	}
	if got.TTS.VoiceClone.Languages[0].Label != "菲律宾语" {
		t.Fatalf("clone languages labels = %+v", got.TTS.VoiceClone.Languages)
	}
	if got.TTS.Voices[0].Languages[0].Label != "菲律宾语（他加禄语）" {
		t.Fatalf("voice languages missing label should be filled: %+v", got.TTS.Voices[0].Languages)
	}
	if got.TTS.Voices[0].Languages[1].Label != "既有标签" {
		t.Fatalf("existing voice language label should be preserved: %+v", got.TTS.Voices[0].Languages)
	}
	if got.ASR.Languages[0].Label != "北库尔德语" || got.ASR.Languages[1].Label != "草原马里语" {
		t.Fatalf("asr languages labels = %+v", got.ASR.Languages)
	}
	if rules.TTS.Languages[0].Label != "" {
		t.Fatal("NormalizeLanguageLabels must not mutate input slices")
	}
}
