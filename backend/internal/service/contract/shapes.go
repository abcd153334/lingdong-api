package contract

import "lingdong-api/internal/modelcontract"

// Shapes 返回平台全局操作 shape 目录。
//
// 这些 shape 是**平台能力**而不是某个模型的事实，因此放在 envelope 级，
// 模型只通过 operations[].shape 引用。路径与 /v1 路由一一对应；
// capability 词表来自 apidoc（features 校验复用 apidoc 的封闭词表）。
func Shapes() []modelcontract.ShapeElement {
	return []modelcontract.ShapeElement{
		newShape(modelcontract.ChatCompletions, modelcontract.ShapeCapabilityLlm,
			"/v1/chat/completions", modelcontract.Sync, modelcontract.SSE,
			[]string{"model", "messages"}, nil, true, modelcontract.TextStream, "X-Lingdong-Usage-Id", nil),
		newShape(modelcontract.ImageGenerate, modelcontract.ShapeCapabilityImage,
			"/v1/images/generations", modelcontract.Both, modelcontract.TransportJSON,
			[]string{"model", "prompt"}, nil, true, modelcontract.ResponseKindJSON, "X-Lingdong-Usage-Id",
			&modelcontract.TaskClass{Cancel: true, Artifacts: true}),
		newShape(modelcontract.ImageEdit, modelcontract.ShapeCapabilityImage,
			"/v1/images/edits", modelcontract.Sync, modelcontract.TransportMultipart,
			[]string{"model", "prompt", "image"}, []string{"size", "quality", "n", "mask"}, false, modelcontract.ResponseKindJSON, "X-Lingdong-Usage-Id", nil),
		newShape(modelcontract.VideoSubmit, modelcontract.ShapeCapabilityVideo,
			"/v1/video/generations", modelcontract.SubmitPoll, modelcontract.TransportJSON,
			[]string{"model", "prompt"}, nil, true, modelcontract.Task, "X-Lingdong-Usage-Id",
			&modelcontract.TaskClass{Cancel: true, Artifacts: true}),
		// audio.speech 同时支持原生音色与参考音频：
		//   - reference_audio 是平台扩展字段；
		//   - AllowExtras 为 true，规格声明的扩展字段（reference_audio / emo_control_method 等）
		//     才能进入模型契约；与图像/视频端点的既有做法一致。
		newShape(modelcontract.AudioSpeech, modelcontract.ShapeCapabilityTTS,
			"/v1/audio/speech", modelcontract.Sync, modelcontract.TransportJSON,
			[]string{"model", "input"},
			[]string{"voice", "reference_audio", "response_format", "speed", "pitch", "volume",
				"sample_rate", "instruction", "language", "ssml", "emotion"},
			true, modelcontract.ResponseKindBinary, "X-Lingdong-Usage-Id", nil),
		newShape(modelcontract.AudioTranscriptions, modelcontract.ShapeCapabilityASR,
			"/v1/audio/transcriptions", modelcontract.Sync, modelcontract.TransportMultipart,
			[]string{"model", "file"},
			[]string{"audio", "language", "language_hints", "prompt", "response_format",
				"timestamp_granularities", "sample_rate", "hotwords", "vocabulary_id",
				"keep_dialect", "speaker_diarization"},
			true, modelcontract.ResponseKindJSON, "X-Lingdong-Usage-Id", nil),
		newShape(modelcontract.AudioTranslations, modelcontract.ShapeCapabilityASR,
			"/v1/audio/translations", modelcontract.Sync, modelcontract.TransportMultipart,
			[]string{"model", "file"},
			[]string{"prompt", "response_format"},
			true, modelcontract.ResponseKindJSON, "X-Lingdong-Usage-Id", nil),
		newShape(modelcontract.AudioCaptions, modelcontract.ShapeCapabilityAudioCaption,
			"/v1/audio/captions", modelcontract.SubmitPoll, modelcontract.TransportJSON,
			[]string{"model", "file_url"},
			[]string{"channel_id", "captioner_enabled", "audio_separation_enabled", "audio_separation_max_spk"},
			true, modelcontract.Task, "X-Lingdong-Usage-Id",
			&modelcontract.TaskClass{Cancel: true, Artifacts: false}),
		newShape(modelcontract.AudioVoiceDesign, modelcontract.ShapeCapabilityTTS,
			"/v1/audio/voices/design", modelcontract.Sync, modelcontract.TransportJSON,
			[]string{"model", "prompt"},
			[]string{"name", "preview_text", "language", "sample_rate", "response_format"},
			false, modelcontract.ResponseKindJSON, "X-Lingdong-Usage-Id", nil),
		newShape(modelcontract.AudioVoiceClone, modelcontract.ShapeCapabilityTTS,
			"/v1/audio/voices/clone", modelcontract.Sync, modelcontract.TransportJSON,
			[]string{"model", "audio"},
			[]string{"name", "language", "max_prompt_audio_length", "enable_preprocess", "enable_volume_normalization"},
			false, modelcontract.ResponseKindJSON, "X-Lingdong-Usage-Id", nil),
		newShape(modelcontract.MusicGenerate, modelcontract.ShapeCapabilityMusic,
			"/v1/audio/music/generations", modelcontract.SubmitPoll, modelcontract.TransportJSON,
			[]string{"model"}, nil, true, modelcontract.Task, "X-Lingdong-Usage-Id",
			&modelcontract.TaskClass{Cancel: true, Artifacts: true}),
		newShape(modelcontract.LyricsGenerate, modelcontract.ShapeCapabilityMusic,
			"/v1/audio/lyrics", modelcontract.SubmitPoll, modelcontract.TransportJSON,
			[]string{"model", "prompt"}, nil, true, modelcontract.Task, "X-Lingdong-Usage-Id",
			&modelcontract.TaskClass{Cancel: true, Artifacts: true}),
		newShape(modelcontract.FilesUpload, modelcontract.ShapeCapabilityFile,
			"/v1/files", modelcontract.Sync, modelcontract.TransportMultipart,
			[]string{"file"}, nil, true, modelcontract.ResponseKindJSON, "", nil),
	}
}

// ShapeIndex 以 shape id 建索引，供编译期查找与引用校验。
func ShapeIndex() map[modelcontract.ShapeID]modelcontract.ShapeElement {
	out := make(map[modelcontract.ShapeID]modelcontract.ShapeElement, len(Shapes()))
	for _, s := range Shapes() {
		out[s.ID] = s
	}
	return out
}

func newShape(
	id modelcontract.ShapeID,
	capability modelcontract.ShapeCapability,
	path string,
	mode modelcontract.Mode,
	transport modelcontract.Transport,
	required []string,
	optional []string,
	allowExtras bool,
	kind modelcontract.ResponseKind,
	usageHeader string,
	task *modelcontract.TaskClass,
) modelcontract.ShapeElement {
	extra := allowExtras
	s := modelcontract.ShapeElement{
		ID:         id,
		Capability: capability,
		Method:     modelcontract.Post,
		Path:       path,
		Mode:       mode,
		Transport:  transport,
		Request: modelcontract.Request{
			Required:    required,
			Optional:    optional,
			AllowExtras: &extra,
		},
		Response: modelcontract.Response{Kind: kind},
		Task:     task,
	}
	if usageHeader != "" {
		s.Response.UsageHeader = &usageHeader
	}
	return s
}
