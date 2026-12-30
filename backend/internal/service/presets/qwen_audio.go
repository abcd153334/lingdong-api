package presets

import (
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelfield"
	"lingdong-api/internal/pkg/money"
	"lingdong-api/internal/service/voicecatalog"
)

// ---------------------------------------------------------------- 阿里千问（语音）

const (
	qwenAudioPresetMarkerKey = "builtin_presets.qwen_audio"
	qwenAudioPresetVersion   = 4

	qwenAudioAdapterID   = "qwen-audio"
	qwenAudioChannelName = "阿里千问（语音）"
	qwenAudioChannelBase = "https://cn-beijing.maas.qianwenaiapi.com"
	qwenAudioWebsite     = "https://platform.qianwenai.com"
)

// qwenAudioPreset 返回阿里千问音频预设组（渠道/模型默认停用，占位价待运营核定）。
func qwenAudioPreset() presetGroup {
	return presetGroup{
		MarkerKey: qwenAudioPresetMarkerKey,
		Version:   qwenAudioPresetVersion,
		Vendor: model.Vendor{
			ID: "alibaba", Name: "阿里通义", Color: "#FF7A45", Icon: "builtin:alibaba-qwen",
			Builtin: true, Sort: 5,
		},
		Channel: presetChannel{
			AdapterID: qwenAudioAdapterID, Name: qwenAudioChannelName, BaseURL: qwenAudioChannelBase,
			Website: qwenAudioWebsite, Icon: "builtin:alibaba-qwen",
			MaxConcurrency: 10, RPMLimit: 60, Weight: 10, Priority: 1,
		},
		Models: qwenAudioModelSeeds(),
	}
}

func qwenAudioModelSeeds() []presetModel {
	ttsEndpoints := []string{"audio/speech"}
	asrEndpoints := []string{"audio/transcriptions"}
	ttsSpec := func() model.SpecPrices {
		return model.SpecPrices{
			Kind:           "per_second",
			PerSecondPrice: ptr(money.MustParse("0.002")),
			MinPrice:       ptr(money.MustParse("0.01")),
			MaxSeconds:     ptr(int64(600)),
		}
	}
	asrSpec := func() model.SpecPrices {
		// 官方限制单次 ≤5 分钟；与 qwenAsrRules.MaxAudioSeconds 对齐。
		// 运行时以 rules.asr.maxAudioSeconds（>0 时）为唯一上限来源，spec 仅在规则未声明时兜底。
		return model.SpecPrices{
			Kind:           "per_second",
			PerSecondPrice: ptr(money.MustParse("0.002")),
			MinPrice:       ptr(money.MustParse("0.01")),
			MaxSeconds:     ptr(int64(300)),
		}
	}
	captionSpec := func() model.SpecPrices {
		// 官方按音频 Token 口径返回 usage，单价待运营按官方价格核定；当前占位与音频按秒口径一致。
		// 运行时以 rules.audioCaption.maxAudioSeconds（>0 时）为唯一上限来源，spec 仅在规则未声明时兜底。
		return model.SpecPrices{
			Kind:           "per_second",
			PerSecondPrice: ptr(money.MustParse("0.002")),
			MinPrice:       ptr(money.MustParse("0.01")),
			MaxSeconds:     ptr(int64(3600)),
		}
	}
	ttsModel := func(id, name string) presetModel {
		return presetModel{
			ID: id, DisplayName: name, Vendor: "alibaba",
			Description: "阿里千问语音合成，支持风格指令、SSML、音色设计与音色复刻",
			Modality:    "audio", BillingMode: model.BillingModeSpec,
			Spec: ttsSpec(), Endpoints: ttsEndpoints,
			Capability: &presetCapability{TTS: qwenTtsRules(voicecatalog.VoicesForModel(id))},
		}
	}
	asrModel := func(id, name string, langs []string, diarization bool) presetModel {
		return presetModel{
			ID: id, DisplayName: name, Vendor: "alibaba",
			Description: "阿里千问语音识别，支持语种提示、热词、方言保留与说话人分离",
			Modality:    "asr", BillingMode: model.BillingModeSpec,
			Spec: asrSpec(), Endpoints: asrEndpoints,
			Capability: &presetCapability{ASR: qwenAsrRules(langs, diarization)},
		}
	}
	return []presetModel{
		ttsModel("qwen-audio-3.1-tts-flash", "Qwen Audio TTS 3.1 Flash"),
		ttsModel("qwen-audio-3.1-tts-plus", "Qwen Audio TTS 3.1 Plus"),
		ttsModel("qwen-audio-3.0-tts-flash", "Qwen Audio TTS 3.0 Flash"),
		ttsModel("qwen-audio-3.0-tts-plus", "Qwen Audio TTS 3.0 Plus"),
		asrModel("qwen-audio-3.1-asr-flash", "Qwen Audio ASR 3.1 Flash", qwenAsr31Languages, true),
		asrModel("qwen-audio-3.0-asr-flash", "Qwen Audio ASR 3.0 Flash", qwenAsrBaseLanguages, false),
		{
			ID: "qwen-audio-3.1-captioner", DisplayName: "Qwen Audio 3.1 Captioner", Vendor: "alibaba",
			Description: "阿里千问结构化音频标注，输出带精确时间轴的人声/音效/背景分段与角色、场景、情绪信息",
			Modality:    "audioCaption", BillingMode: model.BillingModeSpec,
			Spec: captionSpec(), Endpoints: []string{"audio/captions"},
			Capability: &presetCapability{AudioCaption: qwenAudioCaptionRules()},
		},
	}
}

// qwenAudioCaptionRules 声明 Qwen-Audio-3.1-Captioner 的能力上限与开关。
func qwenAudioCaptionRules() *modelcap.AudioCaptionRules {
	return &modelcap.AudioCaptionRules{
		MaxAudioSeconds:  3600,
		MaxFileBytes:     100 << 20,
		Formats:          optionList([]string{"mp3", "wav", "m4a", "aac", "ogg", "flac", "webm", "mp4"}),
		Languages:        languageOptionList(qwenAsr31Languages),
		Async:            true,
		AudioSeparation:  true,
		MaxSpeakers:      10,
		MaxLanguageHints: 4,
		AudioURL:         true,
	}
}

// 系统音色与基础音色统一来自 voicecatalog 出厂目录：官方明确「所选音色必须属于当前模型支持的列表，
// 不能跨模型混用」，混用会返回 InvalidParameter / [cosyvoice:]Engine error [411]。
var (
	// TTS 语种与方言：按官方文档完整声明（17 个语种 + 20 个方言代码）。
	qwenTtsLanguages = []string{
		"zh", "en", "fr", "de", "ja", "ko", "ru", "pt", "th", "id", "vi", "es", "it",
		"ms", "fil", "ar", "other",
		"zh-yue", "zh-ne", "zh-gs", "zh-gz", "zh-ha", "zh-he", "zh-hb", "zh-hn", "zh-nx",
		"zh-sx", "zh-shan", "zh-sd", "zh-qd", "zh-sc", "zh-cq", "zh-yn", "zh-jx", "zh-zj",
		"zh-nb", "zh-sh",
	}
	// 复刻语种：按官方文档声明（与声音设计仅 zh/en 不同）。
	qwenCloneLanguages = []string{
		"zh", "en", "de", "it", "pt", "es", "ja", "ko", "fr", "ru", "th", "id", "ar",
		"cs", "da", "nl", "fi", "he", "hi", "is", "ms", "no", "fa", "pl", "sv", "tl",
		"tr", "ur", "vi",
	}
	// ASR 语种：基础 30 个，3.1 额外支持 28 个（官方文档「支持的语言代码」）。
	qwenAsrBaseLanguages = []string{
		"zh", "en", "ja", "ko", "vi", "th", "id", "ms", "tl", "hi", "ar", "fr", "de",
		"es", "pt", "ru", "it", "nl", "sv", "da", "fi", "no", "el", "pl", "cs", "hu",
		"ro", "bg", "hr", "sk",
	}
	qwenAsr31ExtraLanguages = []string{
		"tr", "fa", "mr", "ml", "ne", "ky", "az", "ka", "hy", "sl", "sq", "et", "lv",
		"lt", "ca", "eu", "gl", "or", "dv", "as", "kmr", "tig", "fy", "ba", "be", "tt",
		"ia", "mhr",
	}
	qwenAsr31Languages = append(append([]string{}, qwenAsrBaseLanguages...), qwenAsr31ExtraLanguages...)
)

func qwenTtsRules(voices []modelcap.VoiceOption) *modelcap.TtsRules {
	formats := []string{"mp3", "wav", "pcm", "opus"}
	sampleRates := []string{"8000", "12000", "16000", "22050", "24000", "44100", "48000"}
	return &modelcap.TtsRules{
		Voices:              voices,
		Formats:             optionList(formats),
		SampleRates:         optionList(sampleRates),
		SpeedRange:          &modelcap.SpeedRange{Min: 0.5, Max: 2},
		PitchRange:          &modelcap.SpeedRange{Min: 0.5, Max: 2},
		VolumeRange:         &modelcap.SpeedRange{Min: 0, Max: 100},
		Instruction:         true,
		InstructionMaxChars: 500,
		Languages:           languageOptionList(qwenTtsLanguages),
		Ssml:                true,
		VoiceDesign: &modelcap.VoiceDesignRules{
			Enabled:         true,
			MaxPromptChars:  500,
			MinPreviewChars: 15,
			MaxPreviewChars: 200,
			Languages:       languageOptionList([]string{"zh", "en"}),
			// 音色设计官方仅支持 pcm / wav / mp3 与 16000 / 24000 / 48000。
			PreviewFormats: optionList([]string{"mp3", "wav", "pcm"}),
			SampleRates:    optionList([]string{"16000", "24000", "48000"}),
		},
		VoiceClone: &modelcap.VoiceCloneRules{
			Enabled:         true,
			MinAudioSeconds: 3,
			// 3–30 秒是 max_prompt_audio_length（实际使用的前段时长）范围；
			// 参考音频本身官方允许最长 60 秒（推荐 10–20 秒）。
			MaxAudioSeconds:           30,
			MaxAudioBytes:             10 << 20,
			AudioFormats:              optionList([]string{"mp3", "wav", "m4a"}),
			Languages:                 languageOptionList(qwenCloneLanguages),
			EnablePreprocess:          true,
			EnableVolumeNormalization: true,
			Update:                    true,
		},
	}
}

// qwenAsrRules 按官方文档声明 ASR 上限：单次 ≤300 秒；平台上传走文件转 Data URI，
// 适配器上限 10MiB（官方本地文件自动转 Data URI 阈值），与 qwen_audio_asr.go 对齐。
func qwenAsrRules(languages []string, diarization bool) *modelcap.AsrRules {
	// 分句时间戳依赖 speaker_diarization；3.0 不支持说话人分离，也不能声明 segment 粒度。
	var granularities []modelcap.Option
	if diarization {
		granularities = optionList([]string{"segment"})
	}
	return &modelcap.AsrRules{
		Languages:              languageOptionList(languages),
		Formats:                optionList([]string{"mp3", "wav", "m4a", "ogg", "webm", "flac"}),
		MaxAudioSeconds:        300,
		MaxFileBytes:           10 << 20,
		ResponseFormats:        optionList([]string{"json", "text", "verbose_json"}),
		TimestampGranularities: granularities,
		SpeakerDiarization:     diarization,
		Vocabulary:             true,
		KeepDialect:            diarization,
		Translate:              false,
		MaxLanguageHints:       4,
		AudioURL:               true,
	}
}

func optionList(values []string) []modelcap.Option {
	out := make([]modelcap.Option, 0, len(values))
	for _, v := range values {
		out = append(out, modelcap.Option{Value: v})
	}
	return out
}

func languageOptionList(values []string) []modelcap.Option {
	out := make([]modelcap.Option, 0, len(values))
	for _, v := range values {
		opt := modelcap.Option{Value: v}
		if label := modelfield.LanguageLabel(v); label != "" {
			opt.Label = label
		}
		out = append(out, opt)
	}
	return out
}
