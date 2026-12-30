package apidoc

import "testing"

// TestQwenAudioFamilyDeclaration 守「阿里千问语音模型归 audio-qwen 族」：
// qwen-audio-* 同时含 tts/asr 子串，若新族声明顺序不对会先命中通用族。
func TestQwenAudioFamilyDeclaration(t *testing.T) {
	cases := map[string]string{
		"qwen-audio-3.1-tts-flash": FamilyAudioQwen,
		"qwen-audio-3.1-tts-plus":  FamilyAudioQwen,
		"qwen-audio-3.1-asr-flash": FamilyAudioQwen,
		"qwen-audio-3.1-captioner": FamilyAudioQwen,
		"tts-1":                    FamilyAudioIndexTTS,
		"whisper-1":                FamilyAudioWhisper,
	}
	for id, want := range cases {
		f, ok := FamilyDocOfModelID(id)
		if !ok || f.Key != want {
			t.Fatalf("模型 %q 应归属 %q，实际 %q（%v）", id, want, f.Key, ok)
		}
	}
	qwen, ok := FamilyDocOf(FamilyAudioQwen)
	if !ok || qwen.Title != "阿里千问" || qwen.Section != "audio" {
		t.Fatalf("audio-qwen 声明错误: %+v", qwen)
	}
	tts, _ := FamilyDocOf(FamilyAudioIndexTTS)
	asr, _ := FamilyDocOf(FamilyAudioWhisper)
	if tts.Title != "通用语音合成" || asr.Title != "通用语音识别" {
		t.Fatalf("通用族标题应改名，实际 %q / %q", tts.Title, asr.Title)
	}
}

func audioFieldNames(doc EndpointDoc) map[string]bool {
	out := make(map[string]bool, len(doc.Fields))
	for _, f := range doc.Fields {
		out[f.Name] = true
	}
	return out
}

// TestQwenAudioFamilyPages 守千问分组页面顺序与关键字段：
// 10 篇齐全（含异步查询页）、字段只写千问真实支持的能力、通用族已剔除音色页与扩展字段。
func TestQwenAudioFamilyPages(t *testing.T) {
	f, _ := FamilyDocOf(FamilyAudioQwen)
	eps := FamilyEndpointsOf(f)
	wantKinds := []Kind{
		KindAudioSpeech, KindAudioTranscriptions, KindAudioCaptions,
		KindAudioVoiceDesign, KindAudioVoiceClone, KindAudioVoiceList,
		KindAudioVoiceGet, KindAudioVoiceUpdate, KindAudioVoiceDelete, KindAudioVoicePreview,
		KindTasksGet,
	}
	if len(eps) != len(wantKinds) {
		t.Fatalf("audio-qwen 应有 %d 篇，实际 %d", len(wantKinds), len(eps))
	}
	byKind := map[Kind]FamilyEndpoint{}
	for i, ep := range eps {
		if ep.Doc.Kind != wantKinds[i] {
			t.Fatalf("第 %d 篇应为 %s，实际 %s", i, wantKinds[i], ep.Doc.Kind)
		}
		byKind[ep.Doc.Kind] = ep
	}

	// 千问 TTS：有扩展字段，无一次请求克隆的 reference_audio。
	ttsFields := audioFieldNames(byKind[KindAudioSpeech].Spec)
	for _, name := range []string{"model", "input", "voice", "response_format", "speed", "pitch", "volume", "sample_rate", "instruction", "language", "ssml"} {
		if !ttsFields[name] {
			t.Fatalf("千问语音合成缺字段 %s", name)
		}
	}
	if ttsFields["reference_audio"] || ttsFields["emotion"] {
		t.Fatal("千问语音合成不应声明 reference_audio / emotion")
	}

	// 千问 ASR：枚举只列真实支持的格式与粒度；具备热词/方言/说话人字段。
	asr := byKind[KindAudioTranscriptions].Spec
	asrFields := audioFieldNames(asr)
	for _, name := range []string{"model", "file", "audio", "language", "language_hints", "prompt", "response_format", "timestamp_granularities", "sample_rate", "hotwords", "vocabulary_id", "keep_dialect", "speaker_diarization"} {
		if !asrFields[name] {
			t.Fatalf("千问语音识别缺字段 %s", name)
		}
	}
	for _, fl := range asr.Fields {
		switch fl.Name {
		case "response_format":
			if len(fl.Enum) != 3 {
				t.Fatalf("千问 response_format 枚举应为 json/text/verbose_json，实际 %v", fl.Enum)
			}
		case "timestamp_granularities":
			if len(fl.Enum) != 1 || fl.Enum[0] != "segment" {
				t.Fatalf("千问 timestamp_granularities 只应声明 segment，实际 %v", fl.Enum)
			}
		}
	}

	// 音色对象页的返回字段必须一致且含示例值。
	for _, k := range []Kind{KindAudioVoiceDesign, KindAudioVoiceClone, KindAudioVoiceGet, KindAudioVoiceUpdate} {
		if len(byKind[k].Spec.Returns) == 0 {
			t.Fatalf("%s 缺返回字段", k)
		}
	}
	if len(byKind[KindAudioVoicePreview].Spec.Returns) == 0 || byKind[KindAudioVoicePreview].Spec.RunMode != RunBinary {
		t.Fatalf("试听音频页应声明二进制返回并标 RunBinary")
	}
	if len(byKind[KindAudioVoiceDelete].Spec.Returns) == 0 || byKind[KindAudioVoiceDelete].Spec.Returns[0].Type != TypeNone {
		t.Fatalf("删除音色页应声明无响应体")
	}
}

// TestGenericAudioFamiliesNoVoicePages 守通用两族不再承载音色页与千问专属字段。
func TestGenericAudioFamiliesNoVoicePages(t *testing.T) {
	ttsFam, _ := FamilyDocOf(FamilyAudioIndexTTS)
	ttsEps := FamilyEndpointsOf(ttsFam)
	if len(ttsEps) != 1 || ttsEps[0].Doc.Kind != KindAudioSpeech {
		t.Fatalf("通用语音合成应只保留 1 篇语音合成，实际 %d 篇", len(ttsEps))
	}
	ttsFields := audioFieldNames(ttsEps[0].Spec)
	for _, name := range []string{"reference_audio", "emotion", "emo_control_method"} {
		if !ttsFields[name] {
			t.Fatalf("通用语音合成缺通用字段 %s", name)
		}
	}
	for _, name := range []string{"pitch", "volume", "sample_rate", "instruction", "language", "ssml"} {
		if ttsFields[name] {
			t.Fatalf("通用语音合成不应包含扩展字段 %s", name)
		}
	}

	asrFam, _ := FamilyDocOf(FamilyAudioWhisper)
	asrEps := FamilyEndpointsOf(asrFam)
	if len(asrEps) != 2 || asrEps[0].Doc.Kind != KindAudioTranscriptions || asrEps[1].Doc.Kind != KindAudioTranslations {
		t.Fatalf("通用语音识别应保留转写+翻译 2 篇，实际 %d 篇", len(asrEps))
	}
	trFields := audioFieldNames(asrEps[0].Spec)
	for _, name := range []string{"model", "file", "language", "prompt", "response_format", "timestamp_granularities"} {
		if !trFields[name] {
			t.Fatalf("通用语音转写缺字段 %s", name)
		}
	}
	for _, name := range []string{"audio", "language_hints", "sample_rate", "hotwords", "vocabulary_id", "keep_dialect", "speaker_diarization"} {
		if trFields[name] {
			t.Fatalf("通用语音转写不应包含扩展字段 %s", name)
		}
	}
}
