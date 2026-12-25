package presets

import (
	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/money"
)

// ---------------------------------------------------------------- 火山方舟

// arkPresetMarkerKey 是火山方舟组的幂等标记。
const arkPresetMarkerKey = "builtin_presets.volcengine_ark"

// arkPresetVersion 是预设内容版本。改价目/能力/模型清单时**必须 +1**，
// 否则已写过的实例永远不会拿到新结构（标记命中即跳过）。
const arkPresetVersion = 8

// arkChannelSeed 是内置渠道的固定事实。
//
// BaseURL 必须写到 `/api/v3` 为止：Ark 数据面的所有路径都挂在 `/api/v3` 下
// （`/api/v3/images/generations`），少写一段会让所有请求 404，而 404 在平台侧
// 表现为"渠道可用但模型全挂"，很难看出来。
const (
	arkAdapterID   = "volcengine-ark"
	arkChannelName = "火山方舟"
	arkChannelBase = "https://ark.cn-beijing.volces.com/api/v3"
	// arkVideoDefaultTier 是 Ark 视频模型的默认分辨率档（官方默认 720p）。
	//
	// 枚举值写成小写的 720p：价目表的档位键就是这一串（归一化会把 720P 折成 720p），
	// 写成 "720P" 会在 ValidateSpecPrices 里被判"档位不受支持"。
	arkVideoDefaultTier = "720p"
	// arkImageDefaultTier 是 Ark 图像模型的默认尺寸档（不传 size 时上游按 2K 出图）。
	//
	// 四个内置图像模型的档位集合不同（5.5/pro/flash 是 1K/1.5K/2K，lite 是 2K/3K/4K），
	// 但**默认档都写 2K** —— 它直接决定"没传 size"的请求按哪一档计费，
	// 与档位单价无关（不再有"兜底价必须等于某档价"这种价格当选择器的耦合）。
	arkImageDefaultTier = "2K"
)

// arkImageEndpoints / arkVideoEndpoints 是这两个模态在本平台实际承载的端点。
//
// 只声明一个：Seedream 的图生图与图层拆分都走同一个 `images/generations`（用参数区分），
// 平台没有 `images/edits` 的 multipart 入口可用（Ark 数据面只收 JSON）。
var (
	arkImageEndpoints = []string{"images/generations"}
	arkVideoEndpoints = []string{"video/generations"}
)

// arkPreset 返回火山方舟预设组。
func arkPreset() presetGroup {
	return presetGroup{
		MarkerKey: arkPresetMarkerKey,
		Version:   arkPresetVersion,
		// 供应商：复用「字节豆包」而不是新建「火山引擎」。
		//
		// 为什么：模型广场是按 vendor 分组展示的，同一家公司在同一个列表里出现两栏
		// （「字节豆包」下已有 Seedream 4.0）会让用户以为这是两家不同的供应商。
		Vendor: model.Vendor{
			ID: "bytedance", Name: "字节豆包", Color: "#325AB4", Icon: "builtin:bytedance-doubao",
			Builtin: true, Sort: 6,
		},
		Channel: presetChannel{
			AdapterID: arkAdapterID, Name: arkChannelName, BaseURL: arkChannelBase,
			Website: "https://www.volcengine.com/product/ark",
			Icon:    "builtin:volcengine",
			// 并发 50（P1-6）：图片流式请求在整个响应期间占用 1 个并发额度
			// （dispatch 只在流结束时统一释放），而一次 4K 组图流式可能跑几分钟。
			// 20 槽在高峰期会被几路流式吃光，之后连 2 秒的同步图都拿不到槽，
			// 终局报 429「渠道限流」——用户完全看不出是被自己的长流挤掉的。
			//
			// 注意：这是**单进程**上限。多副本部署时实际并发 = 50 × 副本数，
			// 管理台渠道卡片展示的「本机在飞」也只代表本机。
			MaxConcurrency: 50, RPMLimit: 300, Weight: 10, Priority: 1,
		},
		Models: arkModelSeeds(),
	}
}

// arkModelSeeds 是 8 个内置模型（顺序即管理台列表顺序：先图后视频、由强到弱）。
//
// 能力声明的依据是官方文档的「模型支持」清单，逐条可查：
//   - Seedream 5.0 pro / flash：支持图层拆分（layer_decomposition），**不支持**流式与组图；
//   - Seedream 5.0（lite）：支持流式（stream）与联网搜索（tools:web_search），档位上探到 4K；
//   - Seedance 2.5 / 2.0 系列：支持首尾帧、参考图/视频/音频、有声视频与原生 content[]。
func arkModelSeeds() []presetModel {
	// defTier 是**默认档键**（不传 size / auto 时按它计费），不是金额：
	// 金额只在 tier_price 里，默认档只回答"按哪一档"，两者不会再因为"价格恰好相等"耦合。
	img := func(id, name string, caps []apidoc.Cap, tiers map[string]int64, defTier string, maxN int64,
		cap *presetCapability, extra []modelcontract.ParamElement) presetModel {
		return presetModel{
			ID: id, DisplayName: name, Modality: "image", Endpoints: arkImageEndpoints,
			Caps: caps, Capability: cap, ExtraParams: extra,
			Spec: model.SpecPrices{
				Kind: "per_image", TierPrice: tiers, ResolutionFixed: defTier, MaxN: ptr(maxN),
			},
		}
	}
	seedream55 := img("doubao-seedream-5-5-261028", "Seedream 5.5", []apidoc.Cap{
		apidoc.CapT2I, apidoc.CapI2I, apidoc.CapImageLayer, apidoc.CapImageNative,
	}, map[string]int64{
		"1K": money.MustParse("0.13"), "1.5K": money.MustParse("0.13"), "2K": money.MustParse("0.23"),
	}, "2K", 100, &presetCapability{
		RefImagesMax: 10,
		Counts:       []int64{1},
		Aspects:      seedreamAspects(),
		Pixels:       seedreamPixels([]string{"1K", "1.5K", "2K"}),
		EditMask:     ptr(false), EditRegion: ptr(true),
	}, seedream55ExtraParams())
	// 输入图 0.05 元/张；RefImageFree 不配置 = 无免费张数。
	seedream55.Spec.RefImagePrice = ptr(money.MustParse("0.05"))
	// 视频：秒价 + 时长上限 + 智能时长开关 + 固定档位。
	//
	// `AllowAutoDuration` 必须显式为 true 的模型才允许 `seconds:-1`：
	// 其它厂商上游会直接拒 -1，那会被记成渠道故障 → 误熔断健康渠道。
	//
	// `ResolutionFixed` 必须是 720p：Ark 各模型的 `resolution` 默认值就是 720p，
	// 而平台的 `resolveVideoTier` 在「请求没给档位且模型没配固定档」时**直接 400**。
	// 不配的表现是"照官方文档不传分辨率就提交，平台报'必须指定 resolution'"——
	// 用户看不出这是平台自己的缺口。配上之后出站体会显式带 `resolution:720p`，
	// 与上游默认值等价，计价也不随上游默认值变化而漂移。
	vid := func(id, name string, tiers map[string]int64, maxSeconds int64,
		cap *presetCapability, extra []modelcontract.ParamElement) presetModel {
		yes := true
		return presetModel{
			ID: id, DisplayName: name, Modality: "video", Endpoints: arkVideoEndpoints,
			Caps: []apidoc.Cap{
				apidoc.CapT2V, apidoc.CapI2V, apidoc.CapFirstLast,
				apidoc.CapRefAudio, apidoc.CapRefVideo, apidoc.CapVideoAudio, apidoc.CapVideoNative,
			},
			Capability: cap, ExtraParams: extra,
			Spec: model.SpecPrices{
				Kind: "per_video", SecondPrice: tiers,
				MaxSeconds: ptr(maxSeconds), AllowAutoDuration: &yes,
				ResolutionFixed: arkVideoDefaultTier,
			},
		}
	}
	// 官方视频秒价（16:9、5 秒样例的折合值；按秒计费只能取这个近似口径）。
	seedance25 := vid("doubao-seedance-2-5-260628", "Seedance 2.5", map[string]int64{
		"480p": money.MustParse("0.67"), "720p": money.MustParse("1.51"),
		"1080p": money.MustParse("3.74"), "4k": money.MustParse("6.03"),
	}, 30, &presetCapability{
		RefImagesMax: 30, RefVideosMax: 10, RefAudiosMax: 10,
		VideoAspects: videoAspects(), Durations: durationRange(4, 30),
	}, seedanceExtraParams())
	seedance20 := vid("doubao-seedance-2-0-260128", "Seedance 2.0", map[string]int64{
		"480p": money.MustParse("0.46"), "720p": money.MustParse("0.99"),
		"1080p": money.MustParse("2.48"), "4k": money.MustParse("5.05"),
	}, 15, &presetCapability{
		RefImagesMax: 9, RefVideosMax: 3, RefAudiosMax: 3,
		VideoAspects: videoAspects(), Durations: durationRange(4, 15),
	}, seedanceExtraParams())
	seedance20Fast := vid("doubao-seedance-2-0-fast-260128", "Seedance 2.0 fast", map[string]int64{
		"480p": money.MustParse("0.37"), "720p": money.MustParse("0.80"),
	}, 15, &presetCapability{
		RefImagesMax: 9, RefVideosMax: 3, RefAudiosMax: 3,
		VideoAspects: videoAspects(), Durations: durationRange(4, 15),
	}, seedanceExtraParams())
	seedance20Mini := vid("doubao-seedance-2-0-mini-260615", "Seedance 2.0 mini", map[string]int64{
		"480p": money.MustParse("0.23"), "720p": money.MustParse("0.50"),
	}, 15, &presetCapability{
		RefImagesMax: 9, RefVideosMax: 3, RefAudiosMax: 3,
		VideoAspects: videoAspects(), Durations: durationRange(4, 15),
	}, seedanceExtraParams())
	// 平台图片参考价（官方 API 文档不含价格，最终以官方价目/运营确认为准）：
	//   pro 1K/1.5K=0.30、2K 单图 0.60 / 图层 0.30 → 平台单档取中间 0.45；
	//   flash 0.12/张；lite 0.22/张。
	seedreamPro := img("doubao-seedream-5-0-pro-260628", "Seedream 5.0 pro", []apidoc.Cap{
		apidoc.CapT2I, apidoc.CapI2I, apidoc.CapImageLayer, apidoc.CapImageNative,
	}, map[string]int64{
		"1K": money.MustParse("0.30"), "1.5K": money.MustParse("0.30"), "2K": money.MustParse("0.45"),
	}, "2K", 17, &presetCapability{
		RefImagesMax: 10, Counts: []int64{1}, Aspects: seedreamAspects(), Pixels: seedreamPixels([]string{"1K", "1.5K", "2K"}),
		EditMask: ptr(false), EditRegion: ptr(true),
	}, seedreamProExtraParams())
	// 首张输入图免费，第 2 张起 0.02 元/张。
	seedreamPro.Spec.RefImagePrice = ptr(money.MustParse("0.02"))
	seedreamPro.Spec.RefImageFree = ptr(int64(1))
	seedreamFlash := img("doubao-seedream-5-0-flash-260915", "Seedream 5.0 flash", []apidoc.Cap{
		apidoc.CapT2I, apidoc.CapI2I, apidoc.CapImageLayer, apidoc.CapImageNative,
	}, map[string]int64{
		"1K": money.MustParse("0.12"), "1.5K": money.MustParse("0.12"), "2K": money.MustParse("0.12"),
	}, "2K", 17, &presetCapability{
		RefImagesMax: 10, Counts: []int64{1}, Aspects: seedreamAspects(), Pixels: seedreamPixels([]string{"1K", "1.5K", "2K"}),
		EditMask: ptr(false), EditRegion: ptr(true),
	}, seedreamProExtraParams())
	seedreamLite := img("doubao-seedream-5-0-260128", "Seedream 5.0 lite", []apidoc.Cap{
		apidoc.CapT2I, apidoc.CapI2I, apidoc.CapImageGroup,
		apidoc.CapImageStream, apidoc.CapImageSearch, apidoc.CapImageNative,
	}, map[string]int64{
		"2K": money.MustParse("0.22"), "3K": money.MustParse("0.22"), "4K": money.MustParse("0.22"),
	}, "2K", 15, &presetCapability{
		RefImagesMax: 14, Counts: []int64{1}, Aspects: seedreamAspects(), Pixels: seedreamPixels([]string{"2K", "3K", "4K"}),
		EditMask: ptr(false), EditRegion: ptr(true),
	}, seedreamLiteExtraParams())
	return []presetModel{
		// —— 图像 ——
		seedream55,
		seedreamPro,
		seedreamFlash,
		seedreamLite,
		// —— 视频 ——
		seedance25,
		seedance20,
		seedance20Fast,
		seedance20Mini,
	}
}

// seedreamPixels 按模型实际档位从全局矩阵取格；3K 等未预设行由同一公式兜底。
func seedreamPixels(tiers []string) map[string]map[string]string {
	out := make(map[string]map[string]string, len(tiers))
	for _, tier := range tiers {
		row := make(map[string]string, len(seedreamAspects()))
		for _, aspect := range seedreamAspects() {
			if px := apidoc.PixelForTierAspect(tier, aspect); px != "" {
				row[aspect] = px
			}
		}
		if len(row) > 0 {
			out[tier] = row
		}
	}
	return out
}

// seedreamAspects 是 Seedream 支持的 15 个通用画幅（与服务端/桌面 pixel-presets 一致）。
func seedreamAspects() []string {
	// 官方《图片生成 API》size 一节列出的 11 个画幅。
	// 不能扩到通用表的 1:3 / 3:1 / 2:1 / 1:2：这几个画幅在 2K 已经被
	// 面积/长边上限顶满（如 2K 1:3 = 1280x3840），更高档位推不出**不同**像素，
	// 契约会把两个档位归并成同一个选项值而整体编译失败（模型失去契约）。
	return []string{
		"1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3",
		"5:4", "4:5", "21:9", "9:21",
	}
}

// videoAspects 是官方视频宽高比（含 adaptive）。
func videoAspects() []string {
	return []string{"16:9", "4:3", "1:1", "3:4", "9:16", "21:9", "adaptive"}
}

// durationRange 生成闭区间内的整数秒选项（官方取值是连续整数）。
func durationRange(from, to int64) []int64 {
	out := make([]int64, 0, to-from+1)
	for v := from; v <= to; v++ {
		out = append(out, v)
	}
	return out
}

// seedream55ExtraParams 是 5.5 出厂即带的安全标量默认值。
//
// 不预置嵌套对象（layer_decomposition_options / optimize_prompt_options）：
// 桌面端会把 params[].default 全量出站，layer=false 时发送空对象存在上游拒绝风险。
// 嵌套字段只写进文档站，由直接 API 调用方按需传。
func seedream55ExtraParams() []modelcontract.ParamElement {
	body := func(name string) modelcontract.Target {
		return modelcontract.Target{In: modelcontract.Body, Name: name}
	}
	// 这些字段只属于图片生成（生成端点接收 image 做图生图），
	// 不属于 images/edits 的 multipart 字段表；不限定 AppliesTo 会让契约编译
	// 在 image.edit 上校验失败（PATCH 模型 400）。
	applies := []modelcontract.ShapeID{modelcontract.ImageGenerate}
	return []modelcontract.ParamElement{
		{
			Key: "layer_decomposition", Label: "图层拆分", Type: modelcontract.ParamTypeBoolean,
			Control: modelcontract.Switch, Default: false, Target: body("layer_decomposition"),
			AppliesTo: applies,
		},
		{
			Key: "background", Label: "透明通道", Type: modelcontract.ParamTypeString,
			Control: modelcontract.Select, Default: "auto", Target: body("background"),
			Options:   []modelcontract.OptionElement{strOption("auto"), strOption("transparent"), strOption("opaque")},
			AppliesTo: applies,
		},
		{
			Key: "output_format", Label: "输出格式", Type: modelcontract.ParamTypeString,
			Control: modelcontract.Select, Default: "png", Target: body("output_format"),
			Options:   []modelcontract.OptionElement{strOption("png"), strOption("jpeg")},
			AppliesTo: applies,
		},
		{
			Key: "watermark", Label: "水印", Type: modelcontract.ParamTypeBoolean,
			Control: modelcontract.Switch, Default: true, Target: body("watermark"),
			AppliesTo: applies,
		},
		{
			Key: "response_format", Label: "返回格式", Type: modelcontract.ParamTypeString,
			Control: modelcontract.Select, Default: "url", Target: body("response_format"),
			Options:   []modelcontract.OptionElement{strOption("url"), strOption("b64_json")},
			AppliesTo: applies,
		},
	}
}

// seedreamProExtraParams 是 5.0 pro / flash 的原生参数。
func seedreamProExtraParams() []modelcontract.ParamElement {
	body := func(name string) modelcontract.Target {
		return modelcontract.Target{In: modelcontract.Body, Name: name}
	}
	applies := []modelcontract.ShapeID{modelcontract.ImageGenerate}
	return []modelcontract.ParamElement{
		{
			Key: "layer_decomposition", Label: "图层拆分", Type: modelcontract.ParamTypeBoolean,
			Control: modelcontract.Switch, Default: false, Target: body("layer_decomposition"), AppliesTo: applies,
		},
		{
			Key: "background", Label: "透明通道", Type: modelcontract.ParamTypeString,
			Control: modelcontract.Select, Default: "opaque", Target: body("background"),
			Options: []modelcontract.OptionElement{strOption("transparent"), strOption("opaque")}, AppliesTo: applies,
		},
		{
			Key: "output_format", Label: "输出格式", Type: modelcontract.ParamTypeString,
			Control: modelcontract.Select, Default: "jpeg", Target: body("output_format"),
			Options: []modelcontract.OptionElement{strOption("png"), strOption("jpeg")}, AppliesTo: applies,
		},
		{
			Key: "watermark", Label: "水印", Type: modelcontract.ParamTypeBoolean,
			Control: modelcontract.Switch, Default: true, Target: body("watermark"), AppliesTo: applies,
		},
		{
			Key: "response_format", Label: "返回格式", Type: modelcontract.ParamTypeString,
			Control: modelcontract.Select, Default: "url", Target: body("response_format"),
			Options: []modelcontract.OptionElement{strOption("url"), strOption("b64_json")}, AppliesTo: applies,
		},
	}
}

// seedreamLiteExtraParams 是 5.0 lite 的原生参数（组图 / 流式 / 联网搜索）。
func seedreamLiteExtraParams() []modelcontract.ParamElement {
	body := func(name string) modelcontract.Target {
		return modelcontract.Target{In: modelcontract.Body, Name: name}
	}
	applies := []modelcontract.ShapeID{modelcontract.ImageGenerate}
	return []modelcontract.ParamElement{
		{
			Key: "sequential_image_generation", Label: "组图模式", Type: modelcontract.ParamTypeString,
			Control: modelcontract.Select, Default: "disabled", Target: body("sequential_image_generation"),
			Options: []modelcontract.OptionElement{strOption("auto"), strOption("disabled")}, AppliesTo: applies,
		},
		{
			Key: "stream", Label: "流式输出", Type: modelcontract.ParamTypeBoolean,
			Control: modelcontract.Switch, Default: false, Target: body("stream"), AppliesTo: applies,
		},
		{
			Key: "output_format", Label: "输出格式", Type: modelcontract.ParamTypeString,
			Control: modelcontract.Select, Default: "jpeg", Target: body("output_format"),
			Options: []modelcontract.OptionElement{strOption("png"), strOption("jpeg")}, AppliesTo: applies,
		},
		{
			Key: "watermark", Label: "水印", Type: modelcontract.ParamTypeBoolean,
			Control: modelcontract.Switch, Default: true, Target: body("watermark"), AppliesTo: applies,
		},
		{
			Key: "response_format", Label: "返回格式", Type: modelcontract.ParamTypeString,
			Control: modelcontract.Select, Default: "url", Target: body("response_format"),
			Options: []modelcontract.OptionElement{strOption("url"), strOption("b64_json")}, AppliesTo: applies,
		},
	}
}

// seedanceExtraParams 是 Seedance 2.x 的原生参数。
func seedanceExtraParams() []modelcontract.ParamElement {
	body := func(name string) modelcontract.Target {
		return modelcontract.Target{In: modelcontract.Body, Name: name}
	}
	applies := []modelcontract.ShapeID{modelcontract.VideoSubmit}
	return []modelcontract.ParamElement{
		{
			Key: "generate_audio", Label: "生成有声视频", Type: modelcontract.ParamTypeBoolean,
			Control: modelcontract.Switch, Default: true, Target: body("generate_audio"), AppliesTo: applies,
		},
		{
			Key: "watermark", Label: "水印", Type: modelcontract.ParamTypeBoolean,
			Control: modelcontract.Switch, Default: false, Target: body("watermark"), AppliesTo: applies,
		},
		{
			Key: "output_format", Label: "输出格式", Type: modelcontract.ParamTypeString,
			Control: modelcontract.Select, Default: "mp4", Target: body("output_format"),
			Options: []modelcontract.OptionElement{strOption("mp4"), strOption("mov")}, AppliesTo: applies,
		},
	}
}

func strOption(v string) modelcontract.OptionElement {
	value := v
	return modelcontract.OptionElement{Value: &modelcontract.Value{String: &value}}
}

// ---------------------------------------------------------------- 导出

// ptr 返回值的指针（价目里 max_n / max_seconds / allow_auto_duration 都是可选字段）。
func ptr[T any](v T) *T { return &v }
