package apidoc

// Agnes Video（agnes-video-2.5）族的接口文档。
//
// 依据：工作目录「API文档/Grsai/agnes-video.md」的官方请求体定义，以及
// `internal/relay/adapters/grsaiapi*.go` 的实际实现。
//
// 与通义万相那一族的差别只有三处，但它们都是**真实的协议差异**，所以单独成篇：
//   - 时长 4–12 秒（更短）；
//   - 清晰度多一档 2k；
//   - 参考视频可按秒读取，且能要求「参考视频必须带音轨」（`requireAudio`，字符串写法）。
//
// 不对同构模型开第二页是纪律，反过来对**有真实差异**的模型合并成一页同样违反纪律：
// 读者会按一页的时长与档位去写另一页的请求，然后拿到一句与意图无关的报错。

var docsVideosAgnes = []FamilyEndpoint{
	{
		Doc: DocumentKey{Kind: KindVideoSubmit},
		Spec: EndpointDoc{
			Name: "创建视频任务",
			Summary: "提交 Agnes 视频生成任务，立即返回任务号。文生视频、图生视频、多图参考、参考视频、首尾帧、配音都走同一个请求体。" +
				"模型 ID 取值见 [模型清单](/docs/nodes/models/endpoints/ep-models-list)。",
			Fields: append(VideoCoreFields(VideoCoreOpts{
				Members:      true,
				PromptMaxLen: 20000,
				Require: map[string]Required{
					"prompt":     ReqRequired,
					"seconds":    ReqRequired,
					"resolution": ReqRequired,
				},
				SecondsNote: "整数秒，取值 4–12（比同系列的其它模型更短）。越界在提交时直接报错，" +
					"不截断、不自动降档（截断会让账单与成片长度对不上）。",
				AspectDefault: "16:9",
				AspectEnum:    []string{"21:9", "16:9", "4:3", "1:1", "3:4", "9:16"},
				AspectNote: "只接受这 6 个比例，没有「跟随素材」的写法；不传时按 16:9 生成。" +
					"要贴着参考图的构图出片，请把参考图的比例写在这里。",
				ResolutionEnum: []string{"720p", "1080p", "2k"},
				RefNote: "参考图最多 5 张、参考音频最多 3 段；参考视频最多 5 段，可要求「必须带音轨」" +
					"（`requireAudio` 写 `\"true\"`）。公网 http(s) 直链；不接受 `data:` 内联" +
					"（平台要按素材计费、并在重试时原样重放）。",
				ImageNote: "参考图用于画面、主体与风格参考，**不额外计费**（已含在档位秒价里）。" +
					"要锁定首帧请改用 `first_frame`；参考视频按输入秒数叠加计费。",
				Omit: []string{"input_reference", "watermark", "callback_url"},
			}),
				vendor("seed", TypeInteger, ReqOptional, "随机",
					"随机种子：相同种子生成结果相近（不保证完全一致）。只对本模型有效，其它模型会忽略它。",
					"agnes-video-2.5"),
				vendor("requireAudio", TypeString, ReqOptional, "false",
					"要求参考视频必须带音轨：写 `\"true\"` 或 `\"false\"`（**字符串**，不是布尔）。"+
						"只对 `video` 生效——没有给参考视频时写它会被拒绝，避免误以为约束已生效。",
					"agnes-video-2.5")),
			Returns: TaskFlatFields(),
			Response: ResponseSpec{
				Variants: []ResponseVariant{{
					Status: 200, Label: "已受理",
					Returns: TaskFlatFields(),
					Example: TaskExampleFlatAccepted(),
					Notes: []string{
						"受理即返回，不代表已开始生成；结果要轮询查询接口。",
						"`status` 的六种取值见「异步任务」一节的节点说明。",
					},
				}},
			},
			Example: Obj{
				{K: "model", V: "agnes-video-2.5"},
				{K: "prompt", V: "雨夜的旧码头，霓虹倒映在积水里，镜头缓慢横移，一名撑伞的人从远处走来"},
				{K: "seconds", V: 8},
				{K: "resolution", V: "1080p"},
				{K: "aspect_ratio", V: "9:16"},
			},
			Example2: Obj{
				{K: "model", V: "agnes-video-2.5"},
				{K: "prompt", V: "沿用参考视频的运镜与节奏，把场景换成清晨的渔港，背景音乐随之渐强"},
				{K: "seconds", V: 6},
				{K: "resolution", V: "720p"},
				{K: "video", V: []any{"https://cdn.example.com/harbor-reference.mp4"}},
				{K: "audio", V: []any{"https://cdn.example.com/harbor-bgm.mp3"}},
				{K: "requireAudio", V: "false"},
			},
			ExampleTitle2: "参考视频 + 参考音频",
			Notes: []string{
				"**生成方式由素材自动决定，不需要额外字段**：只给 `prompt` 是文生视频；" +
					"给了 `image` 是图生 / 多图参考；`first_frame` 与 `last_frame` 一起给是首尾帧；" +
					"给了 `video` 就是参考视频（续写 / 运镜参考）。组合即叠加。",
				"首帧 / 尾帧与 `image`、`audio` **互斥**：锁定首尾画面时不要再给参考图或参考音频，" +
					"两者同时出现会被直接拒绝（否则成片用的是哪一套无法解释）。",
				VideoCompatNote(),
				"素材须公网 http(s) 直链；`data:` 内联会被拒绝——先上传换直链再提交。",
				"计费按「生成秒数 × 档位秒价」，参考视频再叠加「输入秒数 × 同档秒价」；" +
					"参考图与参考音频不额外计费。2k 档等待时间明显更长，建议 10 秒一次轮询。",
				"`requireAudio` 只影响「参考视频是否必须带音轨」这一条校验，不改变计费；" +
					"它是厂商原生字段，写字符串而不是布尔。",
				"平台不推送回调：请在提交后轮询查询接口，进入终态即停。",
			},
			RunMode: RunJSON,
		},
		Presets: []Preset{
			{
				Key: "agnes-t2v", Label: "文生视频", Summary: "只给描述，生成一段竖屏短片。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "prompt", V: "雨夜的旧码头，霓虹倒映在积水里，镜头缓慢横移"},
					{K: "seconds", V: presetTokenSeconds},
					{K: "resolution", V: presetTokenResolution},
					{K: "aspect_ratio", V: "9:16"},
				},
				Fields: []string{"model", "prompt", "seconds", "resolution", "aspect_ratio"},
			},
			{
				Key: "agnes-i2v", Label: "图生视频", Summary: "给参考图，让它动起来。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "prompt", V: "画面里的人缓缓抬头看向镜头，雨滴在伞面上溅开"},
					{K: "seconds", V: presetTokenSeconds},
					{K: "image", V: []any{"https://cdn.example.com/harbor-portrait.png"}},
				},
				Fields: []string{"model", "prompt", "seconds", "image"},
				Note:   "一张写字符串、多张写数组（最多 5 张）；参考图不额外计费。要锁定首帧请改用 first_frame。",
			},
			{
				Key: "agnes-ref-video", Label: "参考视频", Summary: "沿用一段视频的运镜与节奏。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "prompt", V: "沿用参考视频的运镜节奏，把场景换成清晨的渔港"},
					{K: "seconds", V: presetTokenSeconds},
					{K: "video", V: []any{"https://cdn.example.com/harbor-reference.mp4"}},
					{K: "requireAudio", V: "true"},
				},
				Fields: []string{"model", "prompt", "seconds", "video", "requireAudio"},
				Note:   "参考视频按输入秒数叠加计费；requireAudio 写 \"true\" 表示参考视频必须带音轨。",
			},
			{
				Key: "agnes-first-last", Label: "首尾帧", Summary: "指定开头与结尾画面，中间自动补。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "prompt", V: "雨势从大转小，云层裂开一道光，运镜保持平稳"},
					{K: "seconds", V: presetTokenSeconds},
					{K: "first_frame", V: "https://cdn.example.com/harbor-rain.png"},
					{K: "last_frame", V: "https://cdn.example.com/harbor-clear.png"},
				},
				Fields: []string{"model", "prompt", "seconds", "first_frame", "last_frame"},
				Note:   "首尾帧不按张收费（已含在档位价里）。与 image / audio 互斥。",
			},
		},
	},
}
