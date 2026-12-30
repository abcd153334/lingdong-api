package relay

import (
	"bytes"
	"encoding/binary"
	"mime/multipart"
	"testing"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/service/billing"
)

func testTTSRules() modelcap.Rules {
	return modelcap.Rules{TTS: &modelcap.TtsRules{
		Formats:             []modelcap.Option{{Value: "mp3"}, {Value: "wav"}},
		SampleRates:         []modelcap.Option{{Value: "22050"}, {Value: "24000"}},
		SpeedRange:          &modelcap.SpeedRange{Min: 0.5, Max: 2},
		PitchRange:          &modelcap.SpeedRange{Min: 0.5, Max: 2},
		VolumeRange:         &modelcap.SpeedRange{Min: 0, Max: 100},
		InstructionMaxChars: 10,
		Languages:           []modelcap.Option{{Value: "zh"}, {Value: "en"}},
		Ssml:                true,
	}}
}

func TestValidateTTSVoice(t *testing.T) {
	disabled := false
	rules := testTTSRules()
	rules.TTS.Voices = []modelcap.VoiceOption{
		{Value: "longanhuan_v3.1"},
		{Value: "disabled_voice", Enabled: &disabled},
	}
	bad := []struct {
		name  string
		voice any
	}{
		{"跨模型音色", "longanlingxin"},
		{"停用音色", "disabled_voice"},
		{"拼写错误", "longanhuan"},
	}
	for _, c := range bad {
		def, isBad := validateTTSSpeechRequest(rules, map[string]any{"input": "你好", "voice": c.voice})
		if !isBad || def.Code != errs.CodeInvalidParam {
			t.Fatalf("%s：应返回 invalid_param，实际 bad=%v code=%q", c.name, isBad, def.Code)
		}
	}
	good := []any{"longanhuan_v3.1", "ldv_01J8Z3K5Q7W9R3T6Y1U4I0O8P2", "", nil}
	for _, voice := range good {
		fields := map[string]any{"input": "你好"}
		if voice != nil {
			fields["voice"] = voice
		}
		if def, isBad := validateTTSSpeechRequest(rules, fields); isBad {
			t.Fatalf("合法音色 %v 被误拒：%+v", voice, def)
		}
	}
}

func TestValidateTTSSpeechRequest(t *testing.T) {
	rules := testTTSRules()
	bad := []struct {
		name   string
		fields map[string]any
		code   string
	}{
		{"非法格式", map[string]any{"response_format": "flac"}, errs.CodeAudioFormatUnsupported},
		{"非法采样率", map[string]any{"sample_rate": float64(12345)}, errs.CodeInvalidParam},
		{"语速越界", map[string]any{"speed": 3.0}, errs.CodeInvalidParam},
		{"音高越界", map[string]any{"pitch": 0.1}, errs.CodeInvalidParam},
		{"音量越界", map[string]any{"volume": 200.0}, errs.CodeInvalidParam},
		{"指令过长", map[string]any{"instruction": "这是一段超过十个字符的指令描述"}, errs.CodeInvalidParam},
		{"语种不支持", map[string]any{"language": "yue"}, errs.CodeInvalidParam},
	}
	for _, c := range bad {
		def, isBad := validateTTSSpeechRequest(rules, c.fields)
		if !isBad || def.Code != c.code {
			t.Fatalf("%s：应返回 %s，实际 bad=%v code=%q", c.name, c.code, isBad, def.Code)
		}
	}
	good := map[string]any{
		"input": "你好", "response_format": "mp3", "sample_rate": float64(24000),
		"speed": 1.2, "pitch": 1.0, "volume": 60.0, "instruction": "温柔", "language": "zh", "ssml": true,
	}
	if def, isBad := validateTTSSpeechRequest(rules, good); isBad {
		t.Fatalf("合法参数被误拒：%+v", def)
	}
	if _, isBad := validateTTSSpeechRequest(modelcap.Rules{}, good); isBad {
		t.Fatal("无规则时应跳过校验")
	}
}

func buildASRForm(t *testing.T, fields map[string]string, fileBytes []byte, filename string) ([]byte, string) {
	t.Helper()
	buf := bytes.NewBuffer(nil)
	w := multipart.NewWriter(buf)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	if fileBytes != nil {
		fw, err := w.CreateFormFile("file", filename)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		_, _ = fw.Write(fileBytes)
	}
	_ = w.Close()
	return buf.Bytes(), w.FormDataContentType()
}

func buildTestWAV(dataLen int) []byte {
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+dataLen))
	b.WriteString("WAVEfmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))
	_ = binary.Write(&b, binary.LittleEndian, uint32(8000))
	_ = binary.Write(&b, binary.LittleEndian, uint32(8000))
	_ = binary.Write(&b, binary.LittleEndian, uint16(2))
	_ = binary.Write(&b, binary.LittleEndian, uint16(16))
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(dataLen))
	b.Write(make([]byte, dataLen))
	return b.Bytes()
}

func testASRRules() modelcap.Rules {
	return modelcap.Rules{ASR: &modelcap.AsrRules{
		Formats:                []modelcap.Option{{Value: "wav"}, {Value: "mp3"}},
		MaxFileBytes:           50000,
		MaxAudioSeconds:        5,
		ResponseFormats:        []modelcap.Option{{Value: "json"}, {Value: "text"}, {Value: "verbose_json"}},
		TimestampGranularities: []modelcap.Option{{Value: "segment"}},
		SpeakerDiarization:     false,
		KeepDialect:            false,
		Vocabulary:             true,
		AudioURL:               true,
		MaxLanguageHints:       2,
	}}
}

func TestValidateASRRequest(t *testing.T) {
	rules := testASRRules()
	wav := buildTestWAV(8000 * 3) // 3 秒
	body, ct := buildASRForm(t, map[string]string{"model": "m", "response_format": "json"}, wav, "a.wav")
	head := relayHead{}
	if def, bad := validateASRRequest(rules, body, ct, &head); bad {
		t.Fatalf("合法 ASR 被误拒：%+v", def)
	}
	if head.AudioSeconds != 3 {
		t.Fatalf("应探测出 3 秒，实际 %d", head.AudioSeconds)
	}
	u := specUsageOf(kindAudioTranscriptions, head, billing.ImageSize{}, 0, imageCaps{})
	if u.AudioDurationSecs != 3 {
		t.Fatalf("冻结估算应优先真实时长 3 秒，实际 %d", u.AudioDurationSecs)
	}

	cases := []struct {
		name   string
		fields map[string]string
		data   []byte
		fname  string
		code   string
	}{
		{"缺少音频", map[string]string{"model": "m"}, nil, "", errs.CodeInvalidParam},
		{"格式不支持", map[string]string{"model": "m"}, []byte("hi"), "a.txt", errs.CodeAudioFormatUnsupported},
		{"文件超限", map[string]string{"model": "m"}, make([]byte, 50001), "a.wav", errs.CodeAudioTooLarge},
		{"时长超限", map[string]string{"model": "m"}, buildTestWAV(8000 * 6), "a.wav", errs.CodeAudioTooLarge},
		{"响应格式不支持", map[string]string{"model": "m", "response_format": "srt"}, wav, "a.wav", errs.CodeResponseFormatUnsupported},
		{"语种提示过多", map[string]string{"model": "m", "language_hints": `["zh","en","ja"]`}, wav, "a.wav", errs.CodeInvalidParam},
		{"不支持说话人分离", map[string]string{"model": "m", "speaker_diarization": "true"}, wav, "a.wav", errs.CodeInvalidParam},
		{"不支持方言保留", map[string]string{"model": "m", "keep_dialect": "true"}, wav, "a.wav", errs.CodeInvalidParam},
		{"时间戳粒度不支持", map[string]string{"model": "m", "timestamp_granularities[]": "word"}, wav, "a.wav", errs.CodeInvalidParam},
		{"非 http 音频地址", map[string]string{"model": "m", "audio": "file:///a.wav"}, nil, "", errs.CodeInvalidParam},
	}
	for _, c := range cases {
		b, contentType := buildASRForm(t, c.fields, c.data, c.fname)
		def, bad := validateASRRequest(rules, b, contentType, &relayHead{})
		if !bad || def.Code != c.code {
			t.Fatalf("%s：应返回 %s，实际 bad=%v code=%q", c.name, c.code, bad, def.Code)
		}
	}
}

// TestValidateASRVBRMP3 锁死 VBR MP3 按 Xing 帧数判定时长，不再被首帧低码率误拒。
func TestValidateASRVBRMP3(t *testing.T) {
	rules := testASRRules()
	rules.ASR.MaxFileBytes = 10 << 20
	rules.ASR.MaxAudioSeconds = 300

	// frames=10000 @48kHz → 10000×1152/48000=240s，应通过。
	vbr := buildXingMP3(106, false, "Xing", 10000)
	body, ct := buildASRForm(t, map[string]string{"model": "m", "response_format": "json"}, vbr, "vbr.mp3")
	head := relayHead{}
	if def, bad := validateASRRequest(rules, body, ct, &head); bad {
		t.Fatalf("4 分钟 VBR MP3 被误拒：%+v", def)
	}
	if head.AudioSeconds != 240 {
		t.Fatalf("应探测出 240 秒，实际 %d", head.AudioSeconds)
	}
	if u := specUsageOf(kindAudioTranscriptions, head, billing.ImageSize{}, 0, imageCaps{}); u.AudioDurationSecs != 240 {
		t.Fatalf("冻结估算应为 240 秒，实际 %d", u.AudioDurationSecs)
	}

	// frames=15000 → 360s，超过 300s 必须拒绝。
	long := buildXingMP3(106, false, "Xing", 15000)
	bodyLong, ctLong := buildASRForm(t, map[string]string{"model": "m", "response_format": "json"}, long, "long.mp3")
	if def, bad := validateASRRequest(rules, bodyLong, ctLong, &relayHead{}); !bad || def.Code != errs.CodeAudioTooLarge {
		t.Fatalf("6 分钟 VBR MP3 应返回 %s，实际 bad=%v code=%q", errs.CodeAudioTooLarge, bad, def.Code)
	}
}

// TestApplyASRRuleMaxSeconds 锁死 ASR 计费上限以 rules.asr.maxAudioSeconds 为唯一来源。
func TestApplyASRRuleMaxSeconds(t *testing.T) {
	specMax := int64(300)
	snap := billing.Snapshot{SpecPrice: model.SpecPrices{Kind: billing.SpecKindPerSecond, MaxSeconds: &specMax}}
	applyASRRuleMaxSeconds(&snap, modelcap.Rules{ASR: &modelcap.AsrRules{MaxAudioSeconds: 600}})
	if snap.SpecPrice.MaxSeconds == nil || *snap.SpecPrice.MaxSeconds != 600 {
		t.Fatalf("规则 600 应覆盖快照上限为 600，实际 %v", snap.SpecPrice.MaxSeconds)
	}
	if specMax != 300 {
		t.Fatalf("不得修改原价目指针，实际 %d", specMax)
	}

	zero := billing.Snapshot{SpecPrice: model.SpecPrices{Kind: billing.SpecKindPerSecond, MaxSeconds: &specMax}}
	applyASRRuleMaxSeconds(&zero, modelcap.Rules{ASR: &modelcap.AsrRules{}})
	if zero.SpecPrice.MaxSeconds == nil || *zero.SpecPrice.MaxSeconds != 300 {
		t.Fatalf("规则未声明时应保留 spec 上限 300，实际 %v", zero.SpecPrice.MaxSeconds)
	}

	perTask := billing.Snapshot{SpecPrice: model.SpecPrices{Kind: billing.SpecKindPerTask, MaxSeconds: &specMax}}
	applyASRRuleMaxSeconds(&perTask, modelcap.Rules{ASR: &modelcap.AsrRules{MaxAudioSeconds: 600}})
	if perTask.SpecPrice.MaxSeconds == nil || *perTask.SpecPrice.MaxSeconds != 300 {
		t.Fatalf("非 per_second 不应被覆盖，实际 %v", perTask.SpecPrice.MaxSeconds)
	}
}
