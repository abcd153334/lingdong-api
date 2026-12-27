package contractderive

import (
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelcontract"
)

func TestCompileTTSVoiceOperationsAndParams(t *testing.T) {
	rules := modelcap.Rules{
		Kind: "tts",
		TTS: &modelcap.TtsRules{
			// 故意不声明系统音色：只有自定义音色时 voice 参数仍须保留（可传平台音色 ID）。
			Voices:              nil,
			Formats:             []modelcap.Option{{Value: "mp3"}},
			SampleRates:         []modelcap.Option{{Value: "24000"}},
			SpeedRange:          &modelcap.SpeedRange{Min: 0.5, Max: 2},
			PitchRange:          &modelcap.SpeedRange{Min: 0.5, Max: 2},
			VolumeRange:         &modelcap.SpeedRange{Min: 0, Max: 100},
			Instruction:         true,
			InstructionMaxChars: 500,
			Languages:           []modelcap.Option{{Value: "zh"}},
			Ssml:                true,
			VoiceDesign: &modelcap.VoiceDesignRules{
				Enabled: true, MaxPromptChars: 500, MinPreviewChars: 15, MaxPreviewChars: 200,
				Languages: []modelcap.Option{{Value: "zh"}}, PreviewFormats: []modelcap.Option{{Value: "wav"}},
				SampleRates: []modelcap.Option{{Value: "24000"}},
			},
			VoiceClone: &modelcap.VoiceCloneRules{
				Enabled: true, MinAudioSeconds: 3, MaxAudioSeconds: 30,
				AudioFormats: []modelcap.Option{{Value: "wav"}},
			},
		},
	}
	payload, issues := Compile(model.Model{ID: "qwen-tts", Modality: "audio"}, rules, nil, nil)
	if len(issues) != 0 {
		t.Fatalf("不应有 issue: %v", issues)
	}
	ops := map[modelcontract.ShapeID]bool{}
	for _, op := range payload.Operations {
		ops[op.Shape] = true
	}
	if !ops[modelcontract.AudioSpeech] || !ops[modelcontract.AudioVoiceDesign] || !ops[modelcontract.AudioVoiceClone] {
		t.Fatalf("operations 应含 speech/design/clone: %+v", payload.Operations)
	}
	if payload.Capabilities.TTS == nil || payload.Capabilities.TTS.VoiceDesign == nil || payload.Capabilities.TTS.VoiceClone == nil {
		t.Fatalf("能力未投影 voiceDesign/voiceClone: %+v", payload.Capabilities.TTS)
	}
	if paramByKey(payload.Params, "voice") == nil {
		t.Fatal("只有自定义音色时 voice 参数仍必须保留")
	}
	checkApplies := func(key string, want ...modelcontract.ShapeID) {
		t.Helper()
		p := paramByKey(payload.Params, key)
		if p == nil {
			t.Fatalf("缺少参数 %s", key)
		}
		got := map[modelcontract.ShapeID]bool{}
		for _, s := range p.AppliesTo {
			got[s] = true
		}
		if len(got) != len(want) {
			t.Fatalf("%s appliesTo = %v, want %v", key, p.AppliesTo, want)
		}
		for _, w := range want {
			if !got[w] {
				t.Fatalf("%s appliesTo = %v, want %v", key, p.AppliesTo, want)
			}
		}
	}
	checkApplies("input", modelcontract.AudioSpeech)
	checkApplies("voice", modelcontract.AudioSpeech)
	checkApplies("speed", modelcontract.AudioSpeech)
	checkApplies("prompt", modelcontract.AudioVoiceDesign)
	checkApplies("audio", modelcontract.AudioVoiceClone)
	checkApplies("format", modelcontract.AudioSpeech, modelcontract.AudioVoiceDesign)
	checkApplies("language", modelcontract.AudioSpeech, modelcontract.AudioVoiceDesign, modelcontract.AudioVoiceClone)
	if paramByKey(payload.Params, "emotion") != nil {
		t.Fatal("未声明 emotionModes 时不应出现 emotion 参数")
	}
}

func TestCompileTTSVoiceMetadata(t *testing.T) {
	disabled := false
	rules := modelcap.Rules{
		Kind: "tts",
		TTS: &modelcap.TtsRules{
			Voices: []modelcap.VoiceOption{
				{
					Value: "longanlingxin_v3.1", Label: "龙安灵心·旗舰多语种女声", Gender: "female",
					Traits: []string{"知心"}, Scenes: []string{"社交陪伴"},
					Languages: []modelcap.Option{{Value: "zh", Label: "中文（普通话）"}},
					Source:    "system", Category: "旗舰",
					Features: &modelcap.VoiceFeatures{Ssml: true, Instruction: true, Timestamp: true},
					Previews: []modelcap.VoicePreview{{Label: "试听1", URL: "https://example.com/a.wav"}},
				},
				{Value: "disabled", Label: "停用音色", Enabled: &disabled},
				{Value: "custom"},
			},
			Formats: []modelcap.Option{{Value: "mp3"}},
		},
	}
	payload, issues := Compile(model.Model{ID: "tts-meta", Modality: "tts"}, rules, nil, nil)
	if len(issues) != 0 {
		t.Fatalf("不应有 issue: %v", issues)
	}
	tts := payload.Capabilities.TTS
	if tts == nil || len(tts.Voices) != 2 {
		t.Fatalf("契约音色应过滤停用项: %+v", tts)
	}
	first := tts.Voices[0]
	if first.Value != "longanlingxin_v3.1" || first.Label == nil || *first.Label != "龙安灵心·旗舰多语种女声" {
		t.Fatalf("音色元数据未投影: %+v", first)
	}
	if first.Gender == nil || *first.Gender != modelcontract.Female {
		t.Fatalf("gender 未投影: %+v", first.Gender)
	}
	if first.Category == nil || *first.Category != "旗舰" || first.Source == nil || *first.Source != modelcontract.System {
		t.Fatalf("category/source 未投影: %+v", first)
	}
	if first.Features == nil || first.Features.Ssml == nil || !*first.Features.Ssml {
		t.Fatalf("features 未投影: %+v", first.Features)
	}
	if len(first.Previews) != 1 || first.Previews[0].URL != "https://example.com/a.wav" {
		t.Fatalf("previews 未投影: %+v", first.Previews)
	}
	param := paramByKey(payload.Params, "voice")
	if param == nil || len(param.Options) != 2 {
		t.Fatalf("voice 参数应只镜像启用音色: %+v", param)
	}
	if got := optionValues(param); len(got) != 2 || got[0] != "longanlingxin_v3.1" || got[1] != "custom" {
		t.Fatalf("voice 参数值集合不一致: %v", got)
	}
	if param.Options[0].Label == nil || *param.Options[0].Label != "龙安灵心·旗舰多语种女声" {
		t.Fatalf("voice 参数应带 label 镜像: %+v", param.Options[0])
	}
}

func TestCompileRejectsInvalidVoice(t *testing.T) {
	rules := modelcap.Rules{Kind: "tts", TTS: &modelcap.TtsRules{
		Voices:  []modelcap.VoiceOption{{Value: "dup"}, {Value: "dup"}},
		Formats: []modelcap.Option{{Value: "mp3"}},
	}}
	_, issues := Compile(model.Model{ID: "tts-bad", Modality: "tts"}, rules, nil, nil)
	if len(issues) == 0 {
		t.Fatal("重复音色应报 issue")
	}
}

func TestCompileASROperationsAndParams(t *testing.T) {
	rules := modelcap.Rules{
		Kind: "asr",
		ASR: &modelcap.AsrRules{
			Languages:              []modelcap.Option{{Value: "zh"}},
			Formats:                []modelcap.Option{{Value: "wav"}},
			ResponseFormats:        []modelcap.Option{{Value: "json"}, {Value: "text"}},
			TimestampGranularities: []modelcap.Option{{Value: "segment"}},
			MaxLanguageHints:       4,
			AudioURL:               false,
			Vocabulary:             false,
			KeepDialect:            false,
			SpeakerDiarization:     false,
			Translate:              false,
		},
	}
	payload, issues := Compile(model.Model{ID: "qwen-asr", Modality: "asr"}, rules, nil, nil)
	if len(issues) != 0 {
		t.Fatalf("不应有 issue: %v", issues)
	}
	if payload.Capability != modelcontract.ModelCapabilityASR || payload.Capabilities.ASR == nil {
		t.Fatalf("ASR 能力未投影: %+v", payload.Capabilities)
	}
	if len(payload.Operations) != 1 || payload.Operations[0].Shape != modelcontract.AudioTranscriptions {
		t.Fatalf("operations = %+v", payload.Operations)
	}
	if paramByKey(payload.Params, "file") == nil || paramByKey(payload.Params, "response_format") == nil {
		t.Fatalf("缺少基础 ASR 参数: %+v", payload.Params)
	}
	for _, dropped := range []string{"audio", "hotwords", "vocabulary_id", "keep_dialect", "speaker_diarization"} {
		if paramByKey(payload.Params, dropped) != nil {
			t.Fatalf("未声明能力时不应出现参数 %s", dropped)
		}
	}
	if p := paramByKey(payload.Params, "language_hints"); p == nil || p.MaxItems == nil || *p.MaxItems != 4 {
		t.Fatalf("language_hints 选项/上限错误: %+v", p)
	}

	rules.ASR.Translate = true
	rules.ASR.AudioURL = true
	payload2, issues2 := Compile(model.Model{ID: "qwen-asr-2", Modality: "asr"}, rules, nil, nil)
	if len(issues2) != 0 {
		t.Fatalf("translate 模式不应有 issue: %v", issues2)
	}
	if len(payload2.Operations) != 2 || payload2.Operations[1].Shape != modelcontract.AudioTranslations {
		t.Fatalf("translate=true 应追加 translations: %+v", payload2.Operations)
	}
	if paramByKey(payload2.Params, "audio") == nil {
		t.Fatal("audioUrl=true 时应保留 audio 参数")
	}
	if p := paramByKey(payload2.Params, "audio"); p != nil && len(p.AppliesTo) != 1 {
		t.Fatalf("audio 参数只应适用于 transcriptions: %+v", p.AppliesTo)
	}
	if p := paramByKey(payload2.Params, "prompt"); p == nil || len(p.AppliesTo) != 2 {
		t.Fatalf("prompt 应同时适用于 transcribe/translate: %+v", p)
	}
}
