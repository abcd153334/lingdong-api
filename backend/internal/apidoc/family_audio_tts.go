package apidoc

// 语音合成族（统一 TTS 接口）的接口文档。
//
// 端点 /v1/audio/speech 同时接受 JSON 与 multipart：
//   - voice：原生音色；
//   - reference_audio：参考音频克隆（JSON 传地址，multipart 传文件）。
//
// 文档字段使用字符串 URL 描述 reference_audio，multipart 写法写在字段说明里：
// audio/speech 的传输契约必须保持 Multipart=false，否则规格端点会被判为不支持，
// 自建 TTS 规格（JSON 请求体）将无法声明该端点。

var docsAudioTTS = []FamilyEndpoint{
	{
		Doc: DocumentKey{Kind: KindAudioSpeech},
		Spec: EndpointDoc{
			Name:    "语音合成",
			Summary: "文本转语音：支持原生音色与参考音频克隆，JSON 与 multipart 均可。",
			Fields: []Field{
				plat("model", TypeString, ReqRequired, "—", "用哪个模型，网关自动路由。").withMembers(),
				plat("input", TypeString, ReqRequired, "—", "待合成文本。").
					withNote("非空，最多 4096 个字符。"),
				stdOnly("voice", TypeString, ReqOptional, "—",
					"原生音色的音色名，常见 alloy / echo / fable / onyx / nova / shimmer，具体以模型为准。",
					"原生音色模型").
					withNote("与 reference_audio 同时传时，以 reference_audio 为准。"),
				plat("reference_audio", TypeString, ReqOptional, "—",
					"参考音频（克隆音色）。JSON 传公网 http(s) 音频地址；multipart 把音频文件作为同名表单字段上传。").
					withNote("支持 mp3 / wav / ogg / m4a；单文件上限与整包上限由平台上传配置决定。").
					withNote("仅声明该能力的模型接受；部分克隆模型必填。"),
				std("response_format", TypeString, ReqOptional, "mp3", "输出格式。").
					withEnum("mp3", "opus", "aac", "flac", "wav", "pcm").
					withNote("具体支持范围以模型为准。"),
				std("speed", TypeNumber, ReqOptional, "1", "语速。").
					withLim("min", 0.25, "0.25 ~ 4").
					withLim("max", 4, "0.25 ~ 4").
					withNote("具体范围以模型为准。"),
				std("emotion", TypeString, ReqOptional, "—", "情绪模式，取值以模型为准。"),
				plat("emo_control_method", TypeString, ReqOptional, "与音色参考音频相同",
					"情绪控制方式，仅部分参考音频模型支持。"),
			},
			Returns: []Field{
				ret("（文件流）", TypeBinary, "音频字节；常见 audio/mpeg、audio/wav，具体以模型返回为准。"),
			},
			Example: Obj{
				{K: "model", V: PresetModelToken},
				{K: "input", V: "你好，欢迎使用灵动 API。"},
				{K: "reference_audio", V: "https://example.com/voice.wav"},
			},
			Example2: Obj{
				{K: "model", V: PresetModelToken},
				{K: "input", V: "你好，欢迎使用灵动 API。"},
				{K: "voice", V: "alloy"},
				{K: "response_format", V: "mp3"},
			},
			ExampleTitle2: "原生音色",
			Notes: []string{
				"同一接口接受 JSON 与 multipart/form-data；multipart 的文本字段按原字段名进入请求体。",
				"reference_audio 优先于 voice：两者同时传时忽略 voice。",
				"参考音频文件会由平台落成公网直链后再参与合成。",
			},
			Response: ResponseSpec{
				Kind:        ResponseBinary,
				ContentType: "audio/*",
				Notes: []string{
					"响应体是音频二进制，不是 JSON；Content-Type 以模型实际返回为准。",
				},
			},
			MaxBody: "100MB",
			RunMode: RunBinary,
		},
		Presets: []Preset{
			{
				Key: "audio-speech-clone", Label: "参考音频克隆", Summary: "用一段参考音频克隆音色。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "input", V: "你好，欢迎使用灵动 API。"},
					{K: "reference_audio", V: "https://example.com/voice.wav"},
				},
				Fields: []string{"model", "input", "reference_audio"},
				Note:   "reference_audio 也可以改用 multipart/form-data 的文件字段上传；与 voice 同时传时以参考音频为准。",
			},
			{
				Key: "audio-speech-voice", Label: "原生音色", Summary: "用音色名直接朗读文本。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "input", V: "你好，欢迎使用灵动 API。"},
					{K: "voice", V: "alloy"},
					{K: "response_format", V: "mp3"},
				},
				Fields: []string{"model", "input", "voice", "response_format"},
				Note:   "仅原生音色模型使用；参考音频克隆模型请用“参考音频克隆”预设。",
			},
		},
	},
}
