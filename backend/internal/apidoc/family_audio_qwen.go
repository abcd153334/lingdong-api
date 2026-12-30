package apidoc

// 阿里千问语音族（TTS / ASR / 音色资源）的接口文档。
//
// 本族只写阿里千问语音模型实际支持的字段：
//   - 语音合成：风格指令、音高、音量、采样率、语种提示、SSML；参考音频克隆走「音色复刻」资源；
//   - 语音识别：语种提示、热词、方言保留、说话人分离、分句；不支持翻译；
//   - 音色资源：设计 / 复刻 / 列表 / 查询 / 更新 / 删除 / 试听。
//
// 页面顺序即读者使用链路：先合成/识别，再创建并管理自定义音色。

// qwenVoiceReturns 是音色对象各页共用的返回字段（单一来源，避免逐页漂移）。
func qwenVoiceReturns() []Field {
	return []Field{
		ret("id", TypeString, "平台音色 ID（`ldv_` 开头）。").
			withExample("ldv_01J8Z3K5Q7W9R3T6Y1U4I0O8P2"),
		ret("object", TypeString, "固定为 `audio.voice`。").withExample("audio.voice"),
		ret("model", TypeString, "创建音色时使用的语音合成模型 ID。").
			withExample("qwen-audio-3.1-tts-flash"),
		ret("type", TypeString, "音色来源：`design`（设计）或 `clone`（复刻）。").
			withEnum("design", "clone").withExample("design"),
		ret("name", TypeString, "音色名称。").withExample("新闻播音员"),
		ret("status", TypeString, "音色状态。").
			withEnum("processing", "ready", "failed").
			withNote("`processing` 表示还在生成，继续轮询；`ready` 后可用于语音合成；`failed` 看 `error_code`。").
			withExample("ready"),
		ret("language", TypeString, "语种提示（创建时传入才有）。").withExample("zh"),
		ret("error_code", TypeString, "失败原因码，仅 `failed` 时出现。").withExample("voice_create_failed"),
		ret("preview_available", TypeBoolean, "是否有可试听的预览音频。").
			withExample(true),
		ret("preview_url", TypeString, "试听音频路径（相对 API 根地址），需带 API KEY 访问；无预览时不出现。").
			withExample("/v1/audio/voices/ldv_01J8Z3K5Q7W9R3T6Y1U4I0O8P2/preview"),
		ret("created_at", TypeInteger, "创建时间（Unix 秒）。").withExample(int64(1798361796)),
		ret("updated_at", TypeInteger, "最近一次更新时间（Unix 秒）。").withExample(int64(1798361796)),
	}
}

func qwenVoiceExample(status string) Obj {
	return Obj{
		{K: "id", V: "ldv_01J8Z3K5Q7W9R3T6Y1U4I0O8P2"},
		{K: "object", V: "audio.voice"},
		{K: "model", V: "qwen-audio-3.1-tts-flash"},
		{K: "type", V: "design"},
		{K: "name", V: "新闻播音员"},
		{K: "status", V: status},
		{K: "language", V: "zh"},
		{K: "preview_available", V: true},
		{K: "preview_url", V: "/v1/audio/voices/ldv_01J8Z3K5Q7W9R3T6Y1U4I0O8P2/preview"},
		{K: "created_at", V: 1798361796},
		{K: "updated_at", V: 1798361796},
	}
}

var docsAudioQwen = []FamilyEndpoint{
	{
		Doc: DocumentKey{Kind: KindAudioSpeech},
		Spec: EndpointDoc{
			Name:    "语音合成",
			Summary: "把文字念成语音：系统音色直接读，或用音色设计 / 复刻得到的自定义音色来读。",
			Fields: []Field{
				plat("model", TypeString, ReqRequired, "—", "用哪个语音模型。").withMembers(),
				plat("input", TypeString, ReqRequired, "—", "要念出来的文字。").
					withNote("最多 4096 个字符。"),
				plat("voice", TypeString, ReqOptional, "模型默认音色", "音色：系统音色值（如 `longanhuan_v3.1`，完整清单与中文名称见模型契约 `capabilities.tts.voices`），或平台自定义音色 ID（`ldv_` 开头）。").
					withNote("系统音色必须属于所选模型：3.1 模型含旗舰、多语种与方言、精品中文、精品英文、其他系统与小语种，3.0 模型还提供 597 个基础音色（`qwen-audio-3.0-tts-{plus|flash}-{后缀}`）；混用会被拒绝。自定义音色来自「音色设计」或「音色复刻」，也只能配创建时选的同一个模型使用。"),
				plat("response_format", TypeString, ReqOptional, "mp3", "音频格式。").
					withEnum("mp3", "wav", "pcm", "opus"),
				plat("speed", TypeNumber, ReqOptional, "1", "语速倍率。").
					withLim("min", 0.5, "0.5 ~ 2").
					withLim("max", 2, "0.5 ~ 2"),
				plat("pitch", TypeNumber, ReqOptional, "1", "音高倍率。").
					withLim("min", 0.5, "0.5 ~ 2").
					withLim("max", 2, "0.5 ~ 2").
					withNote("千问会同时改变时长（实测时长≈基准/pitch²，0.5 约为 4 倍慢放），建议保持 1。"),
				plat("volume", TypeNumber, ReqOptional, "50", "音量。").
					withLim("min", 0, "0 ~ 100").
					withLim("max", 100, "0 ~ 100"),
				plat("sample_rate", TypeInteger, ReqOptional, "模型默认（千问 24000）", "输出采样率（Hz）。").
					withNote("可选 8000 / 12000 / 16000 / 22050 / 24000 / 44100 / 48000；opus 仅支持 8000 / 12000 / 16000 / 24000 / 48000。"),
				plat("instruction", TypeString, ReqOptional, "—", "用一句自然语言描述想要的语气、情绪或角色，如「温柔的女声，语速稍慢」。").
					withNote("最多 500 字。"),
				plat("language", TypeString, ReqOptional, "—", "语种提示：zh / en / fr / de / ja / ko / ru / pt / th / id / vi / es / it / ms / fil / ar / other；方言：zh-yue / zh-ne / zh-gs / zh-gz / zh-ha / zh-he / zh-hb / zh-hn / zh-nx / zh-sx / zh-shan / zh-sd / zh-qd / zh-sc / zh-cq / zh-yn / zh-jx / zh-zj / zh-nb / zh-sh。").
					withNote("一次只提示一种语种；同时使用 `instruction` 时不要再指定语种或方言。"),
				plat("ssml", TypeBoolean, ReqOptional, "false", "`input` 是否按 SSML 标记解析。").
					withNote("开启后 `input` 里写 SSML 标签。").
					withExample(true),
			},
			Returns: []Field{
				ret("（文件流）", TypeBinary, "音频字节；Content-Type 随格式变化（mp3 → audio/mpeg、wav → audio/wav 或 audio/x-wav、pcm → audio/pcm、opus → audio/opus）。"),
			},
			Example: Obj{
				{K: "model", V: "qwen-audio-3.1-tts-flash"},
				{K: "input", V: "你好，欢迎使用灵动 API。"},
				{K: "voice", V: "longanhuan_v3.1"},
				{K: "response_format", V: "mp3"},
			},
			Example2: Obj{
				{K: "model", V: "qwen-audio-3.1-tts-flash"},
				{K: "input", V: "各位听众朋友，大家好，欢迎收听今天的晚间新闻。"},
				{K: "voice", V: "longanhuan_v3.1"},
				{K: "instruction", V: "沉稳的新闻播音员，语速平稳，吐字清晰。"},
				{K: "speed", V: 0.95},
				{K: "pitch", V: 1},
				{K: "sample_rate", V: 24000},
				{K: "response_format", V: "wav"},
			},
			ExampleTitle2: "带风格指令的播报",
			Notes: []string{
				"系统音色必须与所选模型匹配：3.1 模型可用 `longanhuan_v3.1`、`longanlingxin_v3.1` 等，3.0 模型可用 `longanlingxin`、`longanfengyue` 或 `qwen-audio-3.0-tts-flash-{后缀}` 基础音色；完整清单与中文名称见模型契约 `capabilities.tts.voices`，混用会被拒绝。",
				"想用自己的声音：先调用「音色复刻」创建音色，再把返回的 `id` 填到 `voice`。",
				"`voice` 填自定义音色时，必须使用创建该音色时的同一个模型。",
				"响应体是音频二进制，不是 JSON；`response_format` 决定格式，也决定 `Content-Type`。",
				"文本最长 4096 个字符，`instruction` 最长 500 字。",
			},
			Response: ResponseSpec{
				Kind:        ResponseBinary,
				ContentType: "audio/*",
				Notes: []string{
					"响应体是音频二进制，不是 JSON。",
				},
			},
			RunMode: RunBinary,
		},
		Presets: []Preset{
			{
				Key: "qwen-tts-basic", Label: "直接朗读", Summary: "选一个系统音色，把文字念出来。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "input", V: "你好，欢迎使用灵动 API。"},
					{K: "voice", V: "longanhuan_v3.1"},
					{K: "response_format", V: "mp3"},
				},
				Fields: []string{"model", "input", "voice", "response_format"},
			},
			{
				Key: "qwen-tts-style", Label: "带风格指令", Summary: "用一句话控制语气与语速。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "input", V: "各位听众朋友，大家好，欢迎收听今天的晚间新闻。"},
					{K: "voice", V: "longanhuan_v3.1"},
					{K: "instruction", V: "温柔的女声，语速稍慢，像在讲睡前故事。"},
					{K: "speed", V: 0.9},
				},
				Fields: []string{"model", "input", "voice", "instruction", "speed"},
				Note:   "`instruction` 用自然语言写想要的语气、情绪或角色。",
			},
			{
				Key: "qwen-tts-custom-voice", Label: "用自定义音色", Summary: "先设计或复刻音色，再用它的 id 合成。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "input", V: "你好，我是你的专属声音。"},
					{K: "voice", V: "ldv_01J8Z3K5Q7W9R3T6Y1U4I0O8P2"},
					{K: "response_format", V: "mp3"},
				},
				Fields: []string{"model", "input", "voice", "response_format"},
				Note:   "`voice` 填「音色设计」或「音色复刻」返回的 `id`，且只能配同一个模型使用。",
			},
		},
	},
	{
		Doc: DocumentKey{Kind: KindAudioTranscriptions},
		Spec: EndpointDoc{
			Name:    "语音识别",
			Summary: "把录音或音频地址转成文字，支持语种提示、热词、分句与说话人。",
			Fields: []Field{
				formParam(plat("model", TypeString, ReqRequired, "—", "用哪个语音识别模型。").withMembers()),
				formParam(plat("file", TypeFile, ReqConditional, "—", "本地音频文件。")).
					withReq("file 与 audio 二选一；上传文件时必填。").
					withNote("支持 mp3 / wav / m4a / ogg / webm / flac；≤10MB、时长 ≤5 分钟。"),
				formParam(plat("audio", TypeString, ReqConditional, "—", "音频的公网 http(s) 地址。")).
					withReq("file 与 audio 二选一；传音频地址时必填。"),
				formParam(plat("language", TypeString, ReqOptional, "自动判断", "音频语种：zh / en / ja / ko / vi / th / id / ms / tl / hi / ar / fr / de / es / pt / ru / it / nl / sv / da / fi / no / el / pl / cs / hu / ro / bg / hr / sk；3.1 额外支持 tr / fa / mr / ml / ne / ky / az / ka / hy / sl / sq / et / lv / lt / ca / eu / gl / or / dv / as / kmr / tig / fy / ba / be / tt / ia / mhr。")),
				formParam(plat("language_hints", TypeArray, ReqOptional, "—", "多个语种提示，最多 4 个，取值同 `language`（3.0 仅基础语种）。")).
					withNote("与 language 同时传时，以本字段为准。"),
				formParam(plat("prompt", TypeString, ReqOptional, "—", "提示词：补充上下文或专有名词，帮助识别更准。")),
				formParam(plat("response_format", TypeString, ReqOptional, "json", "返回格式。").
					withEnum("json", "text", "verbose_json").
					withNote("json 只返回 `text`；text 直接返回纯文本；verbose_json 额外返回分句与时长。")),
				formParam(plat("timestamp_granularities", TypeArray, ReqOptional, "segment", "时间戳粒度。")).
					withEnum("segment").
					withNote("只在 `response_format=verbose_json` 时生效。"),
				formParam(plat("sample_rate", TypeInteger, ReqOptional, "—", "音频采样率（Hz），如 16000。")).
					withNote("不传时按音频实际采样率识别。"),
				formParam(plat("hotwords", TypeObject, ReqOptional, "—", "即时热词与权重，如 {\"启源\": 5}。")).
					withNote("权重 1~5（最高档 50 为超级热词）。"),
				formParam(plat("vocabulary_id", TypeString, ReqOptional, "—", "预置热词表 ID。")),
				formParam(plat("keep_dialect", TypeBoolean, ReqOptional, "false", "是否保留方言原词。")).
					withNote("仅 qwen-audio-3.1-asr-flash 支持。"),
				formParam(plat("speaker_diarization", TypeBoolean, ReqOptional, "false", "是否区分说话人，并在分句里返回 `speaker`。")).
					withNote("仅 qwen-audio-3.1-asr-flash 支持；开启后 `language_hints` 与 `keep_dialect` 不生效。"),
			},
			Returns: []Field{
				ret("text", TypeString, "识别出的文字。").withExample("你好世界"),
				ret("language", TypeString, "识别语种（verbose_json）。").withExample("zh"),
				ret("duration", TypeNumber, "音频时长（秒，verbose_json）。").withExample(3),
				ret("segments", TypeArray, "分句列表（verbose_json）。"),
				ret("segments[].start", TypeNumber, "该句开始时间（秒）。").withExample(0),
				ret("segments[].end", TypeNumber, "该句结束时间（秒）。").withExample(1.5),
				ret("segments[].text", TypeString, "该句文字。").withExample("你好"),
				ret("segments[].speaker", TypeInteger, "说话人编号（开启 speaker_diarization 时）。").withExample(0),
			},
			Response: ResponseSpec{
				Notes: []string{
					"`response_format=text` 时响应体是纯文本，不是 JSON。",
				},
			},
			Example: Obj{
				{K: "model", V: "qwen-audio-3.1-asr-flash"},
				{K: "language", V: "zh"},
				{K: "prompt", V: "以下是会议录音，请保留专有名词。"},
				{K: "response_format", V: "json"},
			},
			MaxBody: "10MB",
			RunMode: RunJSON,
		},
		Presets: []Preset{
			{
				Key: "qwen-asr-file", Label: "上传录音转文字", Summary: "选一段本地录音，拿回识别文字。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "language", V: "zh"},
					{K: "response_format", V: "json"},
				},
				Fields:  []string{"model", "file", "language", "response_format"},
				Uploads: []string{"file"},
				Note:    "表单上传（multipart）；文件 ≤10MB、时长 ≤5 分钟。",
			},
			{
				Key: "qwen-asr-url", Label: "用音频地址识别", Summary: "已经能公网访问的录音，直接给地址。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "audio", V: "https://example.com/meeting.mp3"},
					{K: "response_format", V: "json"},
				},
				Fields: []string{"model", "audio", "response_format"},
				Note:   "`audio` 与 `file` 二选一，传公网 http(s) 地址。",
			},
			{
				Key: "qwen-asr-diarization", Label: "分句与说话人", Summary: "会议录音，输出每句时间与说话人。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "audio", V: "https://example.com/meeting.mp3"},
					{K: "response_format", V: "verbose_json"},
					{K: "speaker_diarization", V: true},
				},
				Fields: []string{"model", "audio", "response_format", "speaker_diarization"},
				Note:   "仅 qwen-audio-3.1-asr-flash 支持说话人分离；开启后语种提示与方言保留不生效。",
			},
		},
	},
	{
		Doc: DocumentKey{Kind: KindAudioCaptions},
		Spec: EndpointDoc{
			Name:    "音频标注",
			Summary: "把音频拆解成结构化文字、声音事件、背景与说话人信息；提交后返回任务号，轮询取结果。",
			Fields: []Field{
				plat("model", TypeString, ReqRequired, "—", "用哪个音频标注模型。").withMembers(),
				plat("file_url", TypeString, ReqRequired, "—", "音频的公网 http(s) 地址。").
					withNote("支持 mp3 / wav / m4a / aac / ogg / flac / webm / mp4；≤100MB、时长 ≤60 分钟。"),
				plat("channel_id", TypeArray, ReqOptional, "[0]", "要标注的声道编号数组。").
					withNote("多声道音频可指定多个声道，如 [0, 1]。"),
				plat("captioner_enabled", TypeBoolean, ReqOptional, "true", "是否输出详细标注；关闭时仅输出识别文本。"),
				plat("audio_separation_enabled", TypeBoolean, ReqOptional, "false", "是否先做人声分离再标注。").
					withNote("仅模型支持音频分离时可用。"),
				plat("audio_separation_max_spk", TypeInteger, ReqOptional, "4", "人声分离最多保留的说话人数。").
					withLim("min", 1, "1 ~ 10").
					withLim("max", 10, "1 ~ 10"),
			},
			Returns: TaskFlatFields(),
			Response: ResponseSpec{
				Variants: []ResponseVariant{{
					Status: 200, Label: "已受理",
					Returns: TaskFlatFields(),
					Example: TaskExampleFlatAccepted(),
					Notes: []string{
						"受理即返回任务号，不代表已完成；用「查询任务状态」轮询，进入终态即停。",
					},
				}},
			},
			Example: Obj{
				{K: "model", V: "qwen-audio-3.1-captioner"},
				{K: "file_url", V: "https://example.com/meeting.mp3"},
				{K: "channel_id", V: []any{0}},
				{K: "captioner_enabled", V: true},
			},
			Example2: Obj{
				{K: "model", V: "qwen-audio-3.1-captioner"},
				{K: "file_url", V: "https://example.com/meeting-stereo.mp3"},
				{K: "channel_id", V: []any{0, 1}},
				{K: "audio_separation_enabled", V: true},
				{K: "audio_separation_max_spk", V: 4},
			},
			ExampleTitle2: "多声道与说话人分离",
			Notes: []string{
				"音频须公网 http(s) 直链；本地文件先在画布或平台上传换取直链。",
				"提交后轮询查询接口；建议 5~10 秒一次，进入终态即停。",
				"计费按音频实际时长 × 秒价，最短按 0.01 元计。",
			},
			RunMode: RunJSON,
		},
		Presets: []Preset{
			{
				Key: "qwen-caption-basic", Label: "音频结构化标注", Summary: "输入音频地址，拆解文字、声音事件与背景。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "file_url", V: "https://example.com/meeting.mp3"},
					{K: "channel_id", V: []any{0}},
					{K: "captioner_enabled", V: true},
				},
				Fields: []string{"model", "file_url", "channel_id", "captioner_enabled"},
				Note:   "`file_url` 填公网可访问的音频地址；≤100MB、时长 ≤60 分钟。",
			},
		},
	},
	{
		Doc: DocumentKey{Kind: KindAudioVoiceDesign},
		Spec: EndpointDoc{
			Name:    "音色设计",
			Summary: "用一段文字描述想要的声音，生成一个新音色并给出试听。",
			Fields: []Field{
				plat("model", TypeString, ReqRequired, "—", "用哪个语音合成模型承载这个音色。").withMembers(),
				plat("prompt", TypeString, ReqRequired, "—", "音色描述：声音特质、年龄、性别、情绪、用途等。").
					withNote("最多 500 字。"),
				plat("name", TypeString, ReqOptional, "—", "音色名称；不传自动起名。"),
				plat("preview_text", TypeString, ReqOptional, "—", "试听文本，用来生成预览音频。").
					withNote("15–200 字；不传时用默认试听句。"),
				plat("language", TypeString, ReqOptional, "—", "语种提示：zh / en。"),
				plat("sample_rate", TypeInteger, ReqOptional, "24000", "预览音频采样率（Hz）。").
					withNote("可选 16000 / 24000 / 48000。"),
				plat("response_format", TypeString, ReqOptional, "wav", "预览音频格式。").
					withEnum("mp3", "wav", "pcm"),
			},
			Returns: qwenVoiceReturns(),
			Example: Obj{
				{K: "model", V: "qwen-audio-3.1-tts-flash"},
				{K: "prompt", V: "沉稳的中年男性播音员，声音低沉浑厚，语速平稳，吐字清晰。"},
				{K: "preview_text", V: "各位听众朋友，大家好，欢迎收听今天的晚间新闻。"},
				{K: "name", V: "新闻播音员"},
				{K: "language", V: "zh"},
			},
			Example2: Obj{
				{K: "model", V: "qwen-audio-3.1-tts-flash"},
				{K: "prompt", V: "温柔的年轻女声，语气亲切自然，适合讲睡前故事。"},
				{K: "preview_text", V: "小兔子揉了揉眼睛，躺在柔软的草地上，慢慢睡着了。"},
				{K: "name", V: "故事姐姐"},
			},
			ExampleTitle2: "温柔女声",
			Notes: []string{
				"创建成功后返回 `id`；在「语音合成」的 `voice` 里填这个 `id` 就能用它说话。",
				"同一个描述每次生成的声音可能略有差异，满意后请保存好 `id`。",
				"描述最长 500 字，试听文本 15–200 字。",
				"返回的 `status` 不是 `ready` 时，用「查询音色」轮询到 `ready` 再用。",
			},
			Response: ResponseSpec{
				Variants: []ResponseVariant{{
					Status: 201, Label: "创建成功",
					Returns: qwenVoiceReturns(),
					Example: qwenVoiceExample("ready"),
					Notes: []string{
						"`status=ready` 表示可以直接用于语音合成；若返回 `processing`，用「查询音色」轮询。",
					},
				}},
			},
			RunMode: RunJSON,
		},
		Presets: []Preset{
			{
				Key: "qwen-voice-design-male", Label: "设计播音男声", Summary: "用一段描述生成沉稳男声。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "prompt", V: "沉稳的中年男性播音员，声音低沉浑厚，语速平稳，吐字清晰。"},
					{K: "preview_text", V: "各位听众朋友，大家好，欢迎收听今天的晚间新闻。"},
					{K: "name", V: "新闻播音员"},
					{K: "language", V: "zh"},
				},
				Fields: []string{"model", "prompt", "preview_text", "name", "language"},
			},
			{
				Key: "qwen-voice-design-female", Label: "设计温柔女声", Summary: "用一段描述生成温柔女声。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "prompt", V: "温柔的年轻女声，语气亲切自然，适合讲睡前故事。"},
					{K: "preview_text", V: "小兔子揉了揉眼睛，躺在柔软的草地上，慢慢睡着了。"},
					{K: "name", V: "故事姐姐"},
				},
				Fields: []string{"model", "prompt", "preview_text", "name"},
			},
		},
	},
	{
		Doc: DocumentKey{Kind: KindAudioVoiceClone},
		Spec: EndpointDoc{
			Name:    "音色复刻",
			Summary: "用一段参考录音复刻属于你的音色（至少 3 秒连续清晰人声，推荐 10–20 秒，最长 60 秒）。",
			Fields: []Field{
				plat("model", TypeString, ReqRequired, "—", "用哪个语音合成模型承载这个音色。").withMembers(),
				plat("audio", TypeString, ReqRequired, "—", "参考音频的公网 http(s) 地址。").
					withNote("也支持 multipart/form-data 用同名文件字段上传音频；两种方式选一种。").
					withNote("支持 WAV（16bit）/ MP3 / M4A；≤10MB，至少 3 秒连续清晰朗读，推荐 10–20 秒，最长 60 秒。"),
				plat("name", TypeString, ReqOptional, "—", "音色名称；不传自动起名。"),
				plat("language", TypeString, ReqOptional, "zh", "参考音频语种提示：zh / en / de / it / pt / es / ja / ko / fr / ru / th / id / ar / cs / da / nl / fi / he / hi / is / ms / no / fa / pl / sv / tl / tr / ur / vi。"),
				plat("max_prompt_audio_length", TypeNumber, ReqOptional, "10", "最多使用参考音频的前多少秒。").
					withLim("min", 3, "3 ~ 30").
					withLim("max", 30, "3 ~ 30"),
				plat("enable_preprocess", TypeBoolean, ReqOptional, "false", "是否对参考音频做降噪、切分等预处理。"),
				plat("enable_volume_normalization", TypeBoolean, ReqOptional, "false", "是否对参考音频做音量归一化。"),
			},
			Returns: qwenVoiceReturns(),
			Example: Obj{
				{K: "model", V: "qwen-audio-3.1-tts-flash"},
				{K: "audio", V: "https://example.com/my-voice.wav"},
				{K: "name", V: "我的声音"},
				{K: "language", V: "zh"},
			},
			Example2: Obj{
				{K: "model", V: "qwen-audio-3.1-tts-flash"},
				{K: "audio", V: "https://example.com/my-voice.wav"},
				{K: "max_prompt_audio_length", V: 10},
				{K: "enable_preprocess", V: true},
				{K: "name", V: "降噪后的声音"},
			},
			ExampleTitle2: "裁剪时长并降噪",
			Notes: []string{
				"参考音频至少 3 秒连续清晰朗读，推荐 10–20 秒，最长 60 秒；本地文件 ≤10MB，支持 WAV（16bit）/ MP3 / M4A。",
				"接口同时接受 JSON（`audio` 传公网地址）和 multipart/form-data（把文件放在 `audio` 字段上传）；两种方式选一种。",
				"复刻通常先返回 `processing`，用「查询音色」轮询到 `ready` 后再用于「语音合成」。",
				"复刻出的音色只能配创建时选的同一个模型。",
			},
			Response: ResponseSpec{
				Variants: []ResponseVariant{{
					Status: 201, Label: "创建成功",
					Returns: qwenVoiceReturns(),
					Example: qwenVoiceExample("processing"),
					Notes: []string{
						"复刻通常先返回 `processing`；用「查询音色」轮询，`ready` 后再使用。",
					},
				}},
			},
			MaxBody: "10MB",
			RunMode: RunJSON,
		},
		Presets: []Preset{
			{
				Key: "qwen-voice-clone-url", Label: "用音频地址复刻", Summary: "已有公网录音，直接给地址。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "audio", V: "https://example.com/my-voice.wav"},
					{K: "name", V: "我的声音"},
					{K: "language", V: "zh"},
				},
				Fields: []string{"model", "audio", "name", "language"},
				Note:   "也可以把本地文件用 multipart 的 `audio` 字段上传。",
			},
		},
	},
	{
		Doc: DocumentKey{Kind: KindAudioVoiceList},
		Spec: EndpointDoc{
			Name:    "音色列表",
			Summary: "分页查看自己创建的音色，可按模型、类型或状态筛选。",
			Fields: []Field{
				queryParam(plat("page", TypeInteger, ReqOptional, "1", "页码。")),
				queryParam(plat("page_size", TypeInteger, ReqOptional, "20", "每页条数。")).
					withLim("max", 100, "1 ~ 100"),
				queryParam(plat("model", TypeString, ReqOptional, "—", "按语音合成模型筛选。")),
				queryParam(plat("type", TypeString, ReqOptional, "—", "按类型筛选。").
					withEnum("design", "clone")),
				queryParam(plat("status", TypeString, ReqOptional, "—", "按状态筛选。").
					withEnum("processing", "ready", "failed")),
			},
			Returns: []Field{
				ret("object", TypeString, "固定为 `list`。").withExample("list"),
				ret("data", TypeArray, "音色数组，元素字段与单个音色对象一致。"),
				ret("data[].id", TypeString, "平台音色 ID。").withExample("ldv_01J8Z3K5Q7W9R3T6Y1U4I0O8P2"),
				ret("data[].model", TypeString, "语音合成模型 ID。").withExample("qwen-audio-3.1-tts-flash"),
				ret("data[].type", TypeString, "`design` 或 `clone`。").withExample("design"),
				ret("data[].name", TypeString, "音色名称。").withExample("新闻播音员"),
				ret("data[].status", TypeString, "音色状态。").withEnum("processing", "ready", "failed").withExample("ready"),
				ret("data[].language", TypeString, "语种提示。").withExample("zh"),
				ret("data[].preview_available", TypeBoolean, "是否有可试听预览音频。").withExample(true),
				ret("data[].preview_url", TypeString, "试听音频路径（相对 API 根地址），需带 API KEY。"),
				ret("data[].created_at", TypeInteger, "创建时间（Unix 秒）。").withExample(int64(1798361796)),
				ret("total", TypeInteger, "符合条件的总条数。").withExample(1),
			},
			Response: ResponseSpec{
				Variants: []ResponseVariant{{
					Status: 200, Label: "成功",
					Returns: []Field{
						ret("object", TypeString, "固定为 `list`。"),
						ret("data", TypeArray, "音色数组。"),
						ret("total", TypeInteger, "总条数。"),
					},
					Example: Obj{
						{K: "object", V: "list"},
						{K: "data", V: []any{qwenVoiceExample("ready")}},
						{K: "total", V: 1},
					},
				}},
			},
			Notes: []string{
				"只返回当前 API KEY 所属账号的音色。",
				"默认按创建时间倒序；处理中的音色可以用「查询音色」刷新状态。",
			},
			RunMode: RunJSON,
		},
	},
	{
		Doc: DocumentKey{Kind: KindAudioVoiceGet},
		Spec: EndpointDoc{
			Name:    "查询音色",
			Summary: "查看单个音色的状态与试听地址；还没就绪时用它轮询。",
			Fields: []Field{
				pathParam(plat("id", TypeString, ReqRequired, "—", "平台音色 ID（`ldv_` 开头）。")),
			},
			Returns: qwenVoiceReturns(),
			Response: ResponseSpec{
				Variants: []ResponseVariant{{
					Status: 200, Label: "成功",
					Returns: qwenVoiceReturns(),
					Example: qwenVoiceExample("ready"),
					Notes: []string{
						"`status` 为 `processing` 时继续轮询；`ready` 后可用于语音合成；`failed` 看 `error_code`。",
					},
				}},
			},
			Notes: []string{
				"只能查自己的音色；不存在或不属于自己统一返回 404 `voice_not_found`。",
			},
			RunMode: RunJSON,
		},
	},
	{
		Doc: DocumentKey{Kind: KindAudioVoiceUpdate},
		Spec: EndpointDoc{
			Name:    "更新音色",
			Summary: "给复刻音色换一段新的参考录音。",
			Fields: []Field{
				pathParam(plat("id", TypeString, ReqRequired, "—", "平台音色 ID（`ldv_` 开头）。")),
				plat("audio", TypeString, ReqRequired, "—", "新的参考音频公网 http(s) 地址（WAV（16bit）/ MP3 / M4A，至少 3 秒连续清晰朗读，推荐 10–20 秒，最长 60 秒）。"),
			},
			Returns: qwenVoiceReturns(),
			Response: ResponseSpec{
				Variants: []ResponseVariant{{
					Status: 200, Label: "已提交更新",
					Returns: qwenVoiceReturns(),
					Example: qwenVoiceExample("processing"),
					Notes: []string{
						"更新后状态会回到 `processing`，等 `ready` 后再使用。",
					},
				}},
			},
			Notes: []string{
				"只有复刻音色可以更新，设计音色不支持。",
				"模型需声明支持更新参考音频。",
			},
			RunMode: RunJSON,
		},
	},
	{
		Doc: DocumentKey{Kind: KindAudioVoiceDelete},
		Spec: EndpointDoc{
			Name:    "删除音色",
			Summary: "删除不再需要的音色，试听音频也会一起清掉。",
			Fields: []Field{
				pathParam(plat("id", TypeString, ReqRequired, "—", "平台音色 ID（`ldv_` 开头）。")),
			},
			Returns: []Field{
				ret("（无响应体）", TypeNone, "删除成功（204）。"),
			},
			Notes: []string{
				"对不存在或已删除的音色重复调用也会成功（幂等）。",
				"删除后这个 `id` 不能再用于语音合成。",
			},
			RunMode: RunJSON,
		},
	},
	{
		Doc: DocumentKey{Kind: KindAudioVoicePreview},
		Spec: EndpointDoc{
			Name:    "试听音频",
			Summary: "播放音色设计 / 复刻生成的试听音频，需带 API KEY，支持拖动进度。",
			Fields: []Field{
				pathParam(plat("id", TypeString, ReqRequired, "—", "平台音色 ID（`ldv_` 开头）。")),
			},
			Returns: []Field{
				ret("（文件流）", TypeBinary, "试听音频字节；支持 Range（206）。"),
			},
			Response: ResponseSpec{
				Kind:        ResponseBinary,
				ContentType: "audio/*",
				Notes: []string{
					"响应体是音频二进制，不是 JSON。",
				},
			},
			Notes: []string{
				"音色对象的 `preview_url` 是本接口的相对路径，调用时拼上 API 根地址并带 API KEY。",
				"支持 `Range` 头分段读取（206），越界返回 416；`HEAD` 只返回长度。",
			},
			RunMode: RunBinary,
		},
	},
}
