package apidoc

// 通义万相（wan-3.0）族的接口文档。
//
// 依据：工作目录「API文档/Grsai/wan-video.md」的官方请求体定义，以及
// `internal/relay/adapters/grsaiapi*.go` 的实际实现。
//
// 本页写的是**平台入口的字段**，不是任何一家的原生报文：原生报文的素材是
// `images[]` / `audios[]` / `videos[]` 顶层数组，平台统一收成 5 个自解释字段
// （`image` / `audio` / `video` / `first_frame` / `last_frame`），适配器再折回数组。
//
// 为什么本页有厂商字段 `seed`：它真实存在于本模型的请求体里（官方文档明确列出），
// 且平台对它只做原样透传。声明它是**如实描述**，不是伪造扩展 ——
// 不声明，读者会以为换种子只能在客户端本地重试。

var docsVideosWan = []FamilyEndpoint{
	{
		Doc: DocumentKey{Kind: KindVideoSubmit},
		Spec: EndpointDoc{
			Name: "创建视频任务",
			Summary: "提交通义万相视频生成任务，立即返回任务号。文生视频、图生视频、多图参考、参考视频、首尾帧、配音都走同一个请求体。" +
				"模型 ID 取值见 [模型清单](/docs/nodes/models/endpoints/ep-models-list)。",
			// 核心字段由 VideoCoreFields 生成（见 video_common.go），本族只做四类覆盖：
			// 必填性、时长说明、档位枚举、裁掉本族不读的行。
			Fields: append(VideoCoreFields(VideoCoreOpts{
				Members:      true,
				PromptMaxLen: 20000,
				// 三个都是硬必填：缺任意一个时平台直接返回参数错误，
				// 写成"可选"就是让读者照文档写出一条必然失败的请求。
				Require: map[string]Required{
					"prompt":     ReqRequired,
					"seconds":    ReqRequired,
					"resolution": ReqRequired,
				},
				SecondsNote: "整数秒：wan-3.0 取值 2–30，happywan 取值 2–45。越界在提交时直接报错，不截断、不自动降档" +
					"（截断会让账单与成片长度对不上）。",
				// happywan 文档支持 adaptive；wan-3.0 文档只有 6 个比例（预设能力不暴露 adaptive）。
				AspectDefault: "16:9",
				AspectEnum:    []string{"adaptive", "21:9", "16:9", "4:3", "1:1", "3:4", "9:16"},
				AspectNote: "happywan 支持 `adaptive`（跟随首个参考素材画幅）；wan-3.0 请写具体比例。" +
					"不传时按 16:9 生成。",
				// 静态枚举而不是模型档位表：本族清晰度只有这三档，
				// 与"运营给这个模型配了哪几档价目"是两件事。
				ResolutionEnum: []string{"480p", "720p", "1080p"},
				RefNote: "参考图最多：wan-3.0 10 张、happywan 50 张；参考音频最多：wan-3.0 5 段（单段 ≤15 秒）、" +
					"happywan 10 段（单段 ≤45 秒）；参考视频最多：wan-3.0 5 段（总时长 ≤15 秒）、" +
					"happywan 10 段（总时长 ≤45 秒）。平台在提交前会探测素材时长。公网 http(s) 直链；" +
					"不接受 `data:` 内联（平台要按素材计费、并在重试时原样重放）。",
				// 默认那句讲的是「按张计费」——本模型不按素材收费，照抄会让读者多算一笔不存在的账。
				ImageNote: "参考图用于画面、主体与风格参考，**不额外计费**（已含在档位秒价里）。" +
					"要锁定首帧请改用 `first_frame`；参考视频按输入秒数叠加计费。",
				// 三行裁掉的理由：
				//   input_reference —— 本族的规范写法就是上面 5 个自解释字段，
				//     把数组写法摆在页面上等于把枚举请回来（平台仍接受，只是不宣传）；
				//   watermark / callback_url —— 本模型不认这两个字段（传了会被当未知键），
				//     写进页面就是"声明了没人读"。
				Omit: []string{"input_reference", "watermark", "callback_url"},
			}), vendor("seed", TypeInteger, ReqOptional, "随机",
				"随机种子：相同种子生成结果相近（不保证完全一致）。只对本模型有效，其它模型会忽略它。",
				"wan-3.0"),
				vendor("generate_audio", TypeBoolean, ReqOptional, "true",
					"是否生成有声视频。平台顶层 `audio` 字段表示参考音频，本开关请写 `generate_audio`。",
					"HappyWan")),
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
				{K: "model", V: "wan-3.0"},
				{K: "prompt", V: "清晨的渔港，薄雾贴着水面移动，一艘小船缓缓驶出，镜头从岸边低角度跟随，海鸥掠过桅杆"},
				{K: "seconds", V: 10},
				{K: "resolution", V: "720p"},
				{K: "aspect_ratio", V: "16:9"},
			},
			Example2: Obj{
				{K: "model", V: "wan-3.0"},
				{K: "prompt", V: "从清晨过渡到正午，光线逐渐变硬，运镜保持平稳"},
				{K: "seconds", V: 6},
				{K: "resolution", V: "480p"},
				{K: "first_frame", V: "https://cdn.example.com/harbor-dawn.png"},
				{K: "last_frame", V: "https://cdn.example.com/harbor-noon.png"},
			},
			ExampleTitle2: "首尾帧",
			Notes: []string{
				"**生成方式由素材自动决定，不需要额外字段**：只给 `prompt` 是文生视频；" +
					"给了 `image` 是图生 / 多图参考；`first_frame` 与 `last_frame` 一起给是首尾帧；" +
					"给了 `video` 就是参考视频（续写 / 运镜参考）。组合即叠加。",
				"首帧 / 尾帧与 `image`、`audio` **互斥**：锁定首尾画面时不要再给参考图或参考音频，" +
					"两者同时出现会被直接拒绝（否则成片用的是哪一套无法解释）。" +
					"反过来，`image` + `audio` 是合法的「多图参考 + 配音」，不需要写首尾帧。",
				VideoCompatNote(),
				"素材须公网 http(s) 直链；`data:` 内联会被拒绝——先上传换直链再提交。",
				"计费按「生成秒数 × 档位秒价」，参考视频再叠加「输入秒数 × 同档秒价」；" +
					"参考图与参考音频不额外计费。",
				"平台不推送回调：请在提交后轮询查询接口，建议 5~10 秒一次，进入终态即停。",
				"以已有任务或一段视频为底重绘 / 升档，走「异步任务」节点下的视频再生成接口；本篇只讲创建。",
			},
			RunMode: RunJSON,
		},
		Presets: []Preset{
			{
				Key: "wan-t2v", Label: "文生视频", Summary: "只给描述，生成一段视频。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "prompt", V: "海边的旧灯塔在暮色里亮起，浪花拍在礁石上，镜头缓缓推近"},
					{K: "seconds", V: presetTokenSeconds},
					{K: "resolution", V: presetTokenResolution},
				},
				Fields: []string{"model", "prompt", "seconds", "resolution"},
			},
			{
				Key: "wan-i2v", Label: "图生视频", Summary: "给参考图，让它动起来。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "prompt", V: "画里的船夫撑起竹篙，水面荡开一圈圈波纹，镜头贴着船舷平移"},
					{K: "seconds", V: presetTokenSeconds},
					{K: "image", V: []any{"https://cdn.example.com/harbor-portrait.png"}},
				},
				Fields: []string{"model", "prompt", "seconds", "image"},
				Note:   "一张写字符串、多张写数组（最多 10 张）；参考图不额外计费。要锁定首帧请改用 first_frame。",
			},
			{
				Key: "wan-first-last", Label: "首尾帧", Summary: "指定开头与结尾画面，中间自动补。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "prompt", V: "云层从铅灰转成暖白，海面由暗转亮，镜头始终跟着桅杆"},
					{K: "seconds", V: presetTokenSeconds},
					{K: "first_frame", V: "https://cdn.example.com/harbor-dawn.png"},
					{K: "last_frame", V: "https://cdn.example.com/harbor-noon.png"},
				},
				Fields: []string{"model", "prompt", "seconds", "first_frame", "last_frame"},
				Note:   "首尾帧不按张收费（已含在档位价里）；两张图给不同链接才会被认成首帧与尾帧。与 image / audio 互斥。",
			},
			{
				Key: "wan-ref-video", Label: "参考视频", Summary: "以一段视频的运镜与节奏为参考。",
				Body: Obj{
					{K: "model", V: PresetModelToken},
					{K: "prompt", V: "沿用参考视频的运镜节奏，把场景换成雨夜的旧码头"},
					{K: "seconds", V: presetTokenSeconds},
					{K: "video", V: []any{"https://cdn.example.com/harbor-reference.mp4"}},
				},
				Fields: []string{"model", "prompt", "seconds", "video"},
				Note:   "参考视频按输入秒数叠加计费（同档秒价）；最多 5 段、总时长 ≤15 秒。",
			},
		},
	},
}
