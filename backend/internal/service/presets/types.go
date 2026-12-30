// Package presets 写入**内置出厂预设**（渠道 / 模型 / 绑定）。
//
// 数据来源有两条，都落到同一个 presetGroup 结构：
//
//  1. `presets_builtin.json`（`//go:embed`，由 `tools/presetdump` 从现网只读导出）——
//     运营已经调好的那套配置，是新实例唯一可参考的出厂骨架；
//  2. 代码里手写的 `arkPreset()`——历史方舟组，保留是为了让老库的标记与绑定不断链。
//
// 为什么"第三方中转平台"（多米API / 秘塔 / AutoDL）也进种子：它们的渠道与模型已经
// 是运营验证过的现网事实，留空等于让每个新实例重新踩一遍上游路径与价目。
// 供应商展示成什么仍然由运营决定（模型行上的 vendor 是种子建议值，可随时改）。
//
// 为什么单独一个包而不是塞进 internal/db：
// 预设数据要引用 `apidoc` 的能力词表（唯一真相源），而 `apidoc` 反过来 import 了
// `billing`，`billing` 的集成测试又 import 了 `db` —— 一旦 `db` import `apidoc`
// 就形成**测试期**导入环（`go build` 不报，`go test`/`go vet` 才炸）。
// 把这份数据放在 `db` 之上的一层（只被 main 调用）即可彻底断开。
package presets

import (
	"encoding/json"
	"strings"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/modelcontract"
)

// 本文件是**内置预设层**：把厂商的模型预置成「停用」状态。
//
// 三条语义，缺一不可：
//
//  1. **默认不启用**（不是"默认可用"）：模型 `enabled=false`、渠道 `status=2`
//     （`model.ChannelStatusDisabled`，不是 0 —— 枚举只有 1/2/3）、绑定
//     `enabled=false`。运营必须先填自己的 API KEY 再启用 —— 内置的密钥是空的，
//     启用一个空密钥渠道等于给用户一个必然失败的模型。
//
//  2. **只写一次，且每组一个独立标记**（`system_config` 的 `builtin_presets.<group>`）。
//     标记存在就**整体跳过**该组，而不是逐行 `OnConflict{DoNothing}` —— 后者的效果是
//     「运营删掉某个模型后重启，模型带着绑定一起复活」，而运营删除是一个明确意图。
//     **标记绝不能跨组共用**：共用等于"老实例已有标记 → 新组永远不写入"，
//     而新组恰恰是老实例最需要的那部分。
//
//  3. **价目是占位值**：真实结算价由运营核定。启用前必须逐档核对 —— 占位值只是
//     "结构完整、能通过保存期校验"的最小集合，不代表任何厂商报价。写入时打一条 warn。
//
// 这一层是"出厂内容"的唯一来源。`db.Seed` 只写基础设施（管理员 / system_config /
// 默认应用 / 供应商 / 套餐），两者互不依赖。

type presetGroup struct {
	// MarkerKey 是幂等标记（system_config 主键）。每组独立，理由见包注释第 2 条。
	MarkerKey string `json:"marker_key"`
	// Version 是预设内容版本。改价目/能力/模型清单时**必须 +1**：
	// 旧实现"标记命中即整体跳过" → 已部署实例永远拿不到新结构；现在版本落后会走
	// 「只补不改」的增量（见 seedGroup）。
	Version int `json:"version"`
	// Vendor 是本组的**默认供应商**（模型没写 Vendor 时用它）。
	Vendor model.Vendor `json:"vendor"`
	// Vendors 是本组额外引用的供应商。聚合渠道（一条渠道横跨 kling/google/openai…）
	// 必须在这里声明，否则模型写入会因 vendor 不存在而失败。
	Vendors []model.Vendor `json:"vendors,omitempty"`
	// Channel 是本组要绑定/新建的渠道事实。
	Channel presetChannel `json:"channel"`
	Models  []presetModel `json:"models"`
}

// RowGroup 返回渠道/模型行上的内置标记（"builtin.<slug>"）。
//
// 与 marker 键同源：marker 是 "builtin_presets.<slug>"（兼容火山方舟的历史键），
// 行标记是 "builtin.<slug>"。不要在别处手写这两个前缀 —— Seed 的三态判断按它筛行。
func (g presetGroup) RowGroup() string {
	return "builtin." + strings.TrimPrefix(g.MarkerKey, "builtin_presets.")
}

// presetChannel 是内置渠道的固定事实（不含密钥：内置渠道永远是空密钥）。
type presetChannel struct {
	AdapterID string `json:"adapter_id"`
	Name      string `json:"name"`
	BaseURL   string `json:"base_url"`
	// Website 是上游官网（展示/跳转）。内置渠道必须显式配置：
	// 新用户第一眼看到的就是它，留空等于给了一个"没有出处"的渠道。
	Website string `json:"website"`
	Icon    string `json:"icon"`
	// AdapterOptions 只放**行为开关**（如 metaso fast_mode）。
	// 租户私有值（AutoDL 的 workflows ID）绝不能进种子：那是账号里的对象，不是产品事实。
	AdapterOptions json.RawMessage `json:"adapter_options,omitempty"`
	MaxConcurrency int             `json:"max_concurrency"`
	RPMLimit       int             `json:"rpm_limit"`
	Weight         int             `json:"weight"`
	Priority       int             `json:"priority"`
}

// presetModel 是一个内置模型的完整声明。
type presetModel struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	// Description 是模型描述（门户可见）。
	Description string `json:"description"`
	// Vendor 为空 = 用组默认 Vendor；聚合渠道必须逐条指定（duomi 一组 5 家）。
	Vendor string `json:"vendor"`
	Icon   string `json:"icon"`
	// Modality 如 chat / image / video / music。
	Modality string `json:"modality"`
	// BillingMode 是 tokens | call | spec；空 = spec（火山方舟的历史写法）。
	BillingMode string `json:"billing_mode"`
	// Prices 是 tokens/call 的九条 lane（单位微）；Spec 是规格计价。
	Prices model.Prices     `json:"prices"`
	Spec   model.SpecPrices `json:"spec"`
	// Endpoints 是该模型在本平台实际承载的端点（声明/校验用）。
	// 运行时端点来自适配器 facts（contractderive.Collect），不在本字段读取。
	Endpoints []string `json:"endpoints"`
	// Caps 是种子期能力声明：只被 presets.Seed / Reconcile 用来覆盖规则。
	// 落库后运行时唯一真相源是 model_capabilities.rules，禁止在运行时读取本字段。
	Caps []apidoc.Cap     `json:"caps"`
	Tags []model.ModelTag `json:"tags,omitempty"`
	// ContextWindow / MaxOutputTokens：0 = 继承全局。
	ContextWindow   int `json:"context_window"`
	MaxOutputTokens int `json:"max_output_tokens"`
	// BindingUpstream 是该模型在本渠道上的上游名（空 = 与模型 ID 同名）。
	// 必须能表达：秘塔的上游叫 MiniMax-H3，不是本地 ID。
	BindingUpstream string `json:"binding_upstream,omitempty"`
	BindingWeight   int    `json:"binding_weight"`
	BindingPriority int    `json:"binding_priority"`
	// Capability 是能力规则中无法从价目/模板推导的覆盖项（参考图上限、张数、像素矩阵）。
	Capability *presetCapability `json:"capability,omitempty"`
	// ExtraParams 是出厂即写入的额外请求参数（用户可在管理台继续编辑）。
	ExtraParams []modelcontract.ParamElement `json:"extra_params,omitempty"`
}

// presetCapability 是预置能力规则的覆盖项。
//
// 为什么单独一个结构而不是直接放 modelcap.Rules：
//   - 价目/模板能推导出的部分（tiers、edit、async）不在这里重复声明；
//   - 这里只放「推导不出来、又必须精确」的事实：参考图上限、张数、像素矩阵。
type presetCapability struct {
	RefImagesMax             int64    `json:"ref_images_max,omitempty"`
	RefAudiosMax             int64    `json:"ref_audios_max,omitempty"`
	RefAudiosMinSeconds      *float64 `json:"ref_audios_min_seconds,omitempty"`
	RefAudiosMaxSeconds      *float64 `json:"ref_audios_max_seconds,omitempty"`
	RefAudiosMaxTotalSeconds *float64 `json:"ref_audios_max_total_seconds,omitempty"`
	RefVideosMax             int64    `json:"ref_videos_max,omitempty"`
	Counts                   []int64  `json:"counts,omitempty"`
	// Aspects 是图片画幅；VideoAspects 是视频画幅（含 adaptive）。
	Aspects      []string                     `json:"aspects,omitempty"`
	VideoAspects []string                     `json:"video_aspects,omitempty"`
	Pixels       map[string]map[string]string `json:"pixels,omitempty"`
	// Qualities 是图片质量档（如 low/medium/high），仅在上游真实支持时声明。
	Qualities []string `json:"qualities,omitempty"`
	// Edit 覆盖图生图能力（上游支持参考图/编辑端点时声明）。
	Edit *bool `json:"edit,omitempty"`
	// EditRegion 覆盖坐标区域编辑协议；关闭时按透明蒙版协议。
	EditRegion *bool `json:"edit_region,omitempty"`
	// MaskField 覆盖上游透明蒙版字段名（仅在上游字段名非默认 mask 时声明，如多米 mask_url）。
	MaskField string `json:"mask_field,omitempty"`
	// Async 覆盖图片异步任务能力（上游 images/generations 支持 async:true 时声明）。
	Async *bool `json:"async,omitempty"`
	// Audio / Native 覆盖视频的有声与原生报文能力。
	Audio  *bool `json:"audio,omitempty"`
	Native *bool `json:"native,omitempty"`
	// TextToVideo 覆盖「纯文字生成视频」能力；nil = true。
	TextToVideo *bool `json:"text_to_video,omitempty"`
	// FirstLastFrame 覆盖视频首尾帧能力（上游文档明确支持时声明）。
	FirstLastFrame *bool `json:"first_last_frame,omitempty"`
	// Durations 是视频可选秒数（覆盖模板的稀疏默认值）。
	Durations []int64 `json:"durations,omitempty"`
	// DurationGroups 是按分辨率拆分的时长组（如 2K 只允许 4–15 秒）。
	DurationGroups []presetDurationGroup `json:"duration_groups,omitempty"`
	// ReferencePolicy 是参考素材依赖/互斥约束（首尾帧互斥、音频需配图等）。
	ReferencePolicy *presetReferencePolicy `json:"reference_policy,omitempty"`
	// TTS / ASR / AudioCaption 是音频模型的完整能力规则覆盖（音频能力字段较多，直接给规则结构）。
	TTS          *modelcap.TtsRules          `json:"tts,omitempty"`
	ASR          *modelcap.AsrRules          `json:"asr,omitempty"`
	AudioCaption *modelcap.AudioCaptionRules `json:"audio_caption,omitempty"`
}

type presetRefExclusion struct {
	ExcludesReferenceImages bool `json:"excludes_reference_images,omitempty"`
	ExcludesReferenceAudios bool `json:"excludes_reference_audios,omitempty"`
	ExcludesReferenceVideos bool `json:"excludes_reference_videos,omitempty"`
}

type presetRefRequirement struct {
	RequiresImages bool `json:"requires_images,omitempty"`
}

type presetReferencePolicy struct {
	FirstLastFrame  *presetRefExclusion   `json:"first_last_frame,omitempty"`
	ReferenceAudios *presetRefRequirement `json:"reference_audios,omitempty"`
	ReferenceVideos *presetRefRequirement `json:"reference_videos,omitempty"`
}

// presetDurationGroup 是一个「分辨率 + 可选时长」组。
//
// Resolutions 为空时表示套用模型当前的全部分辨率档位。
type presetDurationGroup struct {
	Durations   []int64  `json:"durations"`
	Resolutions []string `json:"resolutions,omitempty"`
}

// presetMarker 是 system_config 里「一个预设组一行」的进度标记。
//
// Version 是内容版本（落后才补）；Attempts/Pending 记录**渠道没匹配上**时的失败次数与原因。
//
// 为什么需要后两个：以前渠道匹配失败只写一行日志，标记仍然升到目标版本 ——
// 于是"这次没绑上"被记成"已完成"，之后重启永远跳过，运营补好渠道也不会自愈。
// 现在失败的组不升版（最多重试 presetRetryLimit 次），把原因留在库里可查。
type presetMarker struct {
	Version  int    `json:"version"`
	Attempts int    `json:"attempts,omitempty"`
	Pending  string `json:"pending,omitempty"`
	// At 是最后一次**成功**写入的时间（排障用：回答"这台实例什么时候补齐过"）。
	At string `json:"at,omitempty"`
}
