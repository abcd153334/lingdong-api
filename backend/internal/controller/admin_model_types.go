package controller

import (
	"lingdong-api/internal/model"
	"lingdong-api/internal/service/modelcfg"
)

// adminModelItem 是管理台模型行。
//
// 价格一律按**微**原样下发（`Price` / `SpecPrice`），不在服务端做任何换算：
// 绝对价时代不存在"倍率 ↔ 金额"的两次锚点，读侧用 `scale`（恒 1e6）格式化成
// 展示金额即可。曾经的 model_ratio/input_price(元) 双份展示字段是"写 ×500000、
// 读 ÷qpc"这类错账的来源，已整体删除。
type adminModelItem struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	// Description 必须回显：编辑表单要靠它回填，否则"保存一次就把描述清空"
	// （前端拿不到现值 → 只能发空串 → 后端按显式清空处理）。
	Description string `json:"description"`
	Vendor      string `json:"vendor"`
	VendorName  string `json:"vendor_name"`
	VendorColor string `json:"vendor_color"`
	// Icon 是**最终展示值**（自己设的 or 沿用供应商的），列表/门户都直接渲染它。
	// IconOwn 是模型自己设的原始值（""=未设），只给编辑表单回填 ——
	// 两者分开是为了让"沿用供应商"这件事可表达：表单里显示空、列表里显示图标。
	Icon    string `json:"icon"`
	IconOwn string `json:"icon_own"`
	// IconURL 是 Icon 的可渲染地址（= 最终展示值）。列表直接 `<img src>`；
	// 表单用它给「已经设了自己的图标」这一帧做预览，选中未保存时用图标库回包的 url。
	IconURL     string `json:"icon_url"`
	Modality    string `json:"modality"`
	BillingMode string `json:"billing_mode"`
	Enabled     bool   `json:"enabled"`
	IsDefault   bool   `json:"is_default"`
	// IsFree 是「价格为 0」的派生事实（保存期由价格唯一派生），管理台回显只读展示。
	IsFree bool `json:"is_free"`
	// PriceReady 是「价格是否完整」的派生事实：false = 导入草稿/缺价，不能启用。
	// 不落库，唯一判定是 modelcfg.PricingReady。
	PriceReady bool `json:"price_ready"`
	// Prices 是 9 条 token lane + 按次价（微），SpecPrice 是按规格价目。
	Prices     model.Prices     `json:"prices"`
	SpecPrices model.SpecPrices `json:"spec_prices"`
	// 能力与端点由 model_contracts 持有，管理台在契约编辑器里回显。
	// Tags 回显营销标签（**含已过期项**，运营要能续期或删除）。
	// 不回显的后果与 description 一样：表单拿不到现值 → 保存一次就清空。
	Tags []adminModelTagView `json:"tags"`
	// ContextWindow / MaxOutputTokens 是模型级覆盖，0 = 继承助手全局设置。
	// 必须回显：不回显的话运营在模型页看到的恒为 0，一保存就把填过的值清成"继承"。
	ContextWindow   int `json:"context_window"`
	MaxOutputTokens int `json:"max_output_tokens"`
	// Version 是乐观锁版本号：编辑保存时必须回传，否则并发改价会静默覆盖。
	Version int `json:"version"`
	// ContractVersion 是 model_contracts.version；0 = 尚未配置契约。
	ContractVersion uint64 `json:"contract_version"`
	// InCatalog 表示模型是否已进入公开契约目录（/v1/models 与下游应用可见）。
	// 与 contract_version 的区别：保存了契约但模型未上架/无可用线路/编译失败时，
	// contract_version > 0 而 InCatalog = false。
	InCatalog bool `json:"in_catalog"`
	// ImageEdit 表示契约声明支持图片编辑（capabilities.image.edit），供管理台默认模型下拉过滤。
	ImageEdit bool `json:"image_edit"`
	// Bindings 是**可路由**的绑定数（启用绑定 ∩ 启用渠道）；BindingsTotal 是绑定行数。
	// 两个数并存的原因：认领渠道上仍可能有停用的绑定、渠道也可能停用/熔断；
	// 只看 Usable 时"没绑过"与"绑了但线路不可用"都是 0，运营无从判断下一步。
	Bindings      int64 `json:"bindings"`
	BindingsTotal int64 `json:"bindings_total"`
	// BoundChannels 是全部模型视图下的已绑定渠道（id + 是否可路由），只给列表画图标。
	// 渠道名/图标不在这里复制：前端用 id 到 channels[] 取，避免第二份渠道实体。
	BoundChannels []adminModelChannelView `json:"bound_channels,omitempty"`
	// PresetGroup 是出厂来源（"builtin.duomiapi" 等，空 = 运营自建）。
	// 只读展示：同 ID 模型可能由别的组先建成，运营启用前据此判断价目是谁写的。
	PresetGroup string `json:"preset_group,omitempty"`
	// Binding 是该模型在**当前筛选渠道**上的绑定；只有请求带 channel_id 时才下发。
	//
	// 为什么放进列表项而不是另开一条「渠道的模型」接口：右栏就是「某渠道的模型列表」，
	// 每行都要显示这条渠道上的上游名/权重/启停。另开接口会把「模型」与「绑定」
	// 拆成两个资源族，读侧出现两个真相源（列表里的 N 个渠道 vs 详情里的绑定集合）。
	Binding *adminModelBindingView `json:"binding,omitempty"`
}

// adminModelBindingView 是列表项里附带的那一条绑定（联表条件见 ListAdminModels）。
type adminModelBindingView struct {
	AdapterID     string `json:"adapter_id"`
	UpstreamModel string `json:"upstream_model"`
	Weight        int    `json:"weight"`
	Priority      int    `json:"priority"`
	Enabled       bool   `json:"enabled"`
}

// adminModelChannelView 是全部模型列表里的“已绑定渠道”摘要（只够画图标与弱化）。
type adminModelChannelView struct {
	ID     uint64 `json:"id"`
	Usable bool   `json:"usable"`
}

// adminModelTagView 是管理台的标签回显。
//
// 比对外多三项，都有明确用途：`color` 用于色块选中态回填（入库形态可能是 key
// 也可能是 #RRGGBB，前端不能靠 color_hex 反推）；`until_date` / `expired` 由
// 服务端按业务时区算好，前端不碰时钟与时区。
type adminModelTagView struct {
	Label     string `json:"label"`
	Color     string `json:"color"`
	ColorHex  string `json:"color_hex"`
	Until     string `json:"until,omitempty"`
	UntilDate string `json:"until_date,omitempty"`
	Expired   bool   `json:"expired"`
}

// adminModelReq 是创建/编辑模型的请求体。
//
// 价格一律按**微**提交（1 货币单位 = 1e6 微，`money.Scale`），与 AI 提案的
// `agent.ModelData` 完全同一套字段名与单位 —— 人工保存与 AI apply 共用
// `modelcfg.Build`，如果两边单位不同，就必然出现"AI 建的模型价格是人工的
// 百万分之一"这类只有对账才发现的错。
type adminModelReq struct {
	ID string `json:"id"`
	// InitialBinding 只在**创建**时生效：一次事务里建模型并绑到这一个渠道。
	//
	// 为什么是单对象而不是数组、为什么叫 initial_binding 而不叫 bindings：
	// 前者匹配「在渠道下新建模型」这个唯一场景（多渠道请建完再逐条绑），
	// 后者这个键名在本结构里已经被 `Bindings int64`（绑定**数量**）占着，
	// 复用会让数组塞进 int64，表现为 400 或静默当 0。
	InitialBinding *bindingInput `json:"initial_binding"`
	// Version 是乐观锁：0 = 不校验（脚本/AI 提案的老调用方式），>0 时版本不匹配直接 409。
	//
	// 人工路径原来固定传 0，两个管理员同时改价会「后写覆盖前写」且没有任何痕迹 ——
	// 价格争议时只能看到最终值，看不到被覆盖的那一版。
	Version int `json:"version"`
	// DisplayName / Description 必须是指针：nil = 不修改（沿用库内现值）。
	//
	// 用字符串零值时，任何"只改价格"的保存都会把展示名与描述写成空串：
	// 2026-10-29 审计实测 `PUT /api/admin/models/{id}` 带 `{}` 返回 200，
	// `display_name` 从 "Qwen3 Reranker" 变空、version +1，无任何日志。
	DisplayName *string `json:"display_name"`
	Vendor      string  `json:"vendor"`
	Modality    string  `json:"modality"`
	// BillingMode 必须是指针：nil = 不修改（沿用库内现值）。
	// 用字符串零值时，"只改价格"的保存会把按次模型静默改成按量 —— 永久 0 元。
	BillingMode *string `json:"billing_mode"`
	// Enabled 用指针：**缺省不改**。原实现是 bool 零值，于是「只改价格、没带 enabled」
	// 会把在售模型静默下架（PUT 语义与前端表单耦合，任何少传一个字段的调用方都会踩）。
	Enabled *bool `json:"enabled"`
	// 以下九条 lane 与 models.prices 一一对应，单位**微**。
	CallPrice          *int64 `json:"call_price"`
	InputPrice         *int64 `json:"input_price"`
	OutputPrice        *int64 `json:"output_price"`
	CachePrice         *int64 `json:"cache_price"`
	CacheCreatePrice   *int64 `json:"cache_create_price"`
	CacheCreatePrice1h *int64 `json:"cache_create_price_1h"`
	ImagePrice         *int64 `json:"image_price"`
	AudioPrice         *int64 `json:"audio_price"`
	AudioOutputPrice   *int64 `json:"audio_output_price"`
	// SpecPrices 必须是指针：nil = 不修改（沿用库内现值），non-nil = 整块覆盖。
	// 类型是 model.SpecPrices（自带 UnmarshalJSON + DisallowUnknownFields）：
	// 旧键名（resolution_prices_quota 之类）会直接 400，而不是被静默丢成"未配置"。
	SpecPrices *model.SpecPrices `json:"spec_prices"`
	// ClearPrices 列出要**显式清空**（写 NULL）的 price lane 名。
	//
	// 单独一份名单是必要的：lane 用 `*int64` 表达，nil 同时意味着"本次没提交"
	// 与"要清空"，而前者会被 FillMissing 用库内值补齐 —— 于是「把某个通道的
	// 单独定价删掉」永远保存不进去（删了保存，价格又回来了）。名单把两种意图分开。
	ClearPrices []string `json:"clear_prices"`
	// Description 过去**根本没有这个入参** → 模型描述永远改不了（列表里恒为空）。
	// 现在也是指针：nil = 不修改，`""` = 显式清空。
	Description *string `json:"description"`
	// Icon 是模型图标 token："" = 清空（回到沿用供应商图标），nil = 不修改。
	// 与 display_name / description 同类，必须是指针：modelcfg 的 Updates 是全列写。
	Icon *string `json:"icon"`
	// 能力与端点不在模型表单里：由 ContractDialog 写 model_contracts。
	// Tags 是营销标签（数组顺序即展示顺序，最多 3 个）。
	//
	// **必须是指针**：nil = 不修改，non-nil = 整组覆盖（`[]` = 明确清空）。
	// 用切片零值当"未提供"会让每次"只改价格"的保存把标签清空。
	Tags *[]model.ModelTag `json:"tags"`
	// ContextWindow / MaxOutputTokens 是模型级覆盖（0 = 继承助手全局设置）。
	//
	// **必须是指针**：nil = 本次不改。用 int 零值时，任何"只改价格"的保存都会
	// 把它们写成 0（= 静默退回继承），而运营刚在页面上填过 128000。
	ContextWindow   *int `json:"context_window"`
	MaxOutputTokens *int `json:"max_output_tokens"`
}

// bindingFit 是某个适配器对当前模型的承接能力（面板候选过滤的唯一数据源）。
//
// 只按 adapter_id 聚合：能力只跟适配器有关，与渠道实例（哪条渠道、几条密钥）无关。
type bindingFit struct {
	// DefaultAdapterID 是服务端按“原生优先、OpenAI 兜底”解析出的默认协议。
	DefaultAdapterID string `json:"default_adapter_id"`
	// AdapterOptions 是该渠道可选的协议；modality_ok=false 表示选了也可能跑不通。
	AdapterOptions []bindingAdapterOption `json:"adapter_options"`
	ModalityOK     bool                   `json:"modality_ok"`
	// NativeOK / OpenAIOK 只用于前端展示解释，不参与决策。
	NativeOK         bool     `json:"native_ok"`
	OpenAIOK         bool     `json:"openai_ok"`
	MissingEndpoints []string `json:"missing_endpoints"`
}

type bindingAdapterOption struct {
	ID               string   `json:"id"`
	Label            string   `json:"label"`
	ModalityOK       bool     `json:"modality_ok"`
	MissingEndpoints []string `json:"missing_endpoints"`
}

// applyBindingsReq 是整组保存绑定的请求体。
//
// bindings 用独立 DTO 而不是直接 []modelcfg.Binding：enabled 保持 *bool 形态以兼容
// 旧前端/老 API 的三态契约（漏传不会因 bool 零值静默落成停用）。但新语义下人工
// 提交的值在 toModelBinding 里一律归一为 true —— "勾选即绑定且启用"，唯一的
// 停用能力是 AI 提案的 OpDisable（SetBindingEnabledTx），不经过这个入口。
type applyBindingsReq struct {
	Version  int                 `json:"version"`
	Bindings []applyBindingInput `json:"bindings"`
}

type applyBindingInput struct {
	ChannelID     uint64 `json:"channel_id"`
	AdapterID     string `json:"adapter_id,omitempty"`
	UpstreamModel string `json:"upstream_model"`
	Weight        int    `json:"weight"`
	Priority      int    `json:"priority"`
	Enabled       *bool  `json:"enabled"`
}

// toModelBinding 把 DTO 转成 modelcfg.Binding —— 人工路径的**唯一归一点**。
//
// enabled 恒 true：面板勾选即绑定且启用，不再提供"停用绑定"这个第二状态。
// 不在这里读 in.Enabled 是刻意的：旧前端/老 API 仍可传 false，但新语义下它
// 不再表达人工意愿；真正的停用只剩 AI 提案的 OpDisable（走 SetBindingEnabledTx，
// 不经过 controller），那条入口的"最后一条绑定"保护原样保留。
func (in applyBindingInput) toModelBinding() modelcfg.Binding {
	return modelcfg.Binding{
		ChannelID:     in.ChannelID,
		AdapterID:     in.AdapterID,
		UpstreamModel: in.UpstreamModel,
		Weight:        in.Weight,
		Priority:      in.Priority,
		Enabled:       true,
	}
}

// bindingsDiffOf 记录整组保存的 added/removed/updated，供审计。
type bindingsDiffOf struct {
	added   []uint64
	removed []uint64
	updated []uint64
}

// bindingInput 是保存绑定请求里的单条绑定（通道 + 权重 + 上游模型名 + 启停 + 优先级）。
//
// Priority 是 P3-02 的落地：此前落库时硬编码为 1，选路完全不看它，
// 运营在界面上填了也没用。零值 = 未设置，落库归一为 1。
type bindingInput struct {
	ChannelID     uint64 `json:"channel_id"`
	AdapterID     string `json:"adapter_id,omitempty"`
	Weight        int    `json:"weight"`
	Priority      int    `json:"priority"`
	UpstreamModel string `json:"upstream_model"`
	Enabled       *bool  `json:"enabled"`
}
