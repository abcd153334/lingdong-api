package presets

import (
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/service/contractderive"
)

// TestQwenAudioPresetVoices 守内置千问 TTS 预设音色来自 voicecatalog：
// 数量、首项默认与 3.0 基础音色都已接入。
func TestQwenAudioPresetVoices(t *testing.T) {
	g := qwenAudioPreset()
	want := map[string]struct {
		total int
		first string
		base  int
	}{
		"qwen-audio-3.1-tts-plus":  {4, "longanlingxin_v3.1", 0},
		"qwen-audio-3.1-tts-flash": {153, "longanhuan_v3.1", 0},
		"qwen-audio-3.0-tts-plus":  {599, "longanlingxin", 597},
		"qwen-audio-3.0-tts-flash": {609, "longanfengyue", 597},
	}
	for _, model := range g.Models {
		expected, ok := want[model.ID]
		if !ok {
			continue
		}
		if model.Capability == nil || model.Capability.TTS == nil {
			t.Fatalf("%s 缺少 TTS 能力规则", model.ID)
		}
		for _, lang := range model.Capability.TTS.Languages {
			if lang.Label == "" {
				t.Fatalf("%s 语种 %s 缺少中文标签", model.ID, lang.Value)
			}
		}
		voices := model.Capability.TTS.Voices
		if len(voices) != expected.total {
			t.Fatalf("%s 音色数 = %d, want %d", model.ID, len(voices), expected.total)
		}
		if voices[0].Value != expected.first {
			t.Fatalf("%s 首项音色 = %q, want %q", model.ID, voices[0].Value, expected.first)
		}
		base := 0
		for _, voice := range voices {
			if voice.Source == "base" {
				base++
			}
			if voice.Label == "" {
				t.Fatalf("%s 音色 %s 缺少中文名", model.ID, voice.Value)
			}
		}
		if base != expected.base {
			t.Fatalf("%s 基础音色数 = %d, want %d", model.ID, base, expected.base)
		}
	}
	asr := qwenAudioModelSeeds()
	for _, model := range asr {
		if model.Capability == nil || model.Capability.ASR == nil {
			continue
		}
		for _, lang := range model.Capability.ASR.Languages {
			if lang.Label == "" {
				t.Fatalf("%s 语种 %s 缺少中文标签", model.ID, lang.Value)
			}
		}
		switch model.ID {
		case "qwen-audio-3.1-asr-flash":
			if !model.Capability.ASR.SpeakerDiarization || len(model.Capability.ASR.TimestampGranularities) == 0 {
				t.Fatalf("3.1 应声明说话人分离与分句时间戳: %+v", model.Capability.ASR)
			}
		case "qwen-audio-3.0-asr-flash":
			if model.Capability.ASR.SpeakerDiarization || len(model.Capability.ASR.TimestampGranularities) != 0 {
				t.Fatalf("3.0 不应声明说话人分离与分句时间戳: %+v", model.Capability.ASR)
			}
		}
	}
}

// TestQwenAudioContractSize 守全量音色契约可编译且体积在阈值内（<1.5MB），
// 并验证 capabilities 元数据与 params[voice] 镜像值集合一致。
func TestQwenAudioContractSize(t *testing.T) {
	g := qwenAudioPreset()
	for _, preset := range g.Models {
		if preset.Capability == nil || preset.Capability.TTS == nil {
			continue
		}
		rules := modelcap.Rules{Kind: "tts", TTS: preset.Capability.TTS}
		payload, issues := contractderive.Compile(model.Model{ID: preset.ID, Modality: "audio"}, rules, nil, nil)
		if len(issues) != 0 {
			t.Fatalf("%s 契约编译有 issue: %v", preset.ID, issues)
		}
		raw, err := payload.Marshal()
		if err != nil {
			t.Fatalf("%s 契约序列化失败: %v", preset.ID, err)
		}
		if len(raw) > 1_500_000 {
			t.Fatalf("%s 契约体积 = %d 字节，超过 1.5MB 阈值", preset.ID, len(raw))
		}
		t.Logf("%s 契约体积 %d 字节", preset.ID, len(raw))
		want := len(preset.Capability.TTS.Voices)
		if got := len(payload.Capabilities.TTS.Voices); got != want {
			t.Fatalf("%s 契约音色数 = %d, want %d", preset.ID, got, want)
		}
		var voiceParam *int
		for i := range payload.Params {
			if payload.Params[i].Key == "voice" {
				voiceParam = &i
				break
			}
		}
		if voiceParam == nil {
			t.Fatalf("%s 契约缺少 voice 参数", preset.ID)
		}
		if got := len(payload.Params[*voiceParam].Options); got != want {
			t.Fatalf("%s voice 参数选项数 = %d, want %d", preset.ID, got, want)
		}
		paramsByKey := map[string]int{}
		for i := range payload.Params {
			paramsByKey[payload.Params[i].Key] = i
		}
		for key, wantDefault := range map[string]float64{"pitch": 1, "volume": 50} {
			idx, ok := paramsByKey[key]
			if !ok {
				t.Fatalf("%s 契约缺少 %s 参数", preset.ID, key)
			}
			got, ok := payload.Params[idx].Default.(float64)
			if !ok || got != wantDefault {
				t.Fatalf("%s %s 默认值 = %#v, want %v", preset.ID, key, payload.Params[idx].Default, wantDefault)
			}
		}
		if idx, ok := paramsByKey["sample_rate"]; ok && payload.Params[idx].Default != nil {
			t.Fatalf("%s sample_rate 不应有默认值，实际 %#v", preset.ID, payload.Params[idx].Default)
		}
	}
}
