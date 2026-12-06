package apidoc

var endpointDocsMeta = map[Kind]EndpointDoc{
	// ══ 元信息与账户 ══

	KindModelsList: {
		Kind: KindModelsList, Name: "可用模型列表",
		Summary: "本密钥可用模型的清单（按密钥白名单与分组过滤，与调用权限一致），OpenAI 格式并附价格扩展。",
		Returns: []Field{
			ret("success", TypeBoolean, "固定为 true（兼容协议的列表信封）。"),
			ret("object", TypeString, "固定为 list。").withExample("list"),
			ret("data[].id", TypeString, "模型名，填进请求的 model。"),
			ret("data[].object", TypeString, "固定为 model。"),
			ret("data[].created", TypeInteger, "创建时间戳。"),
			ret("data[].owned_by", TypeString, "归属厂商。"),
			ret("data[].modality", TypeString, "模态：chat / image / video / audio / music / embedding / rerank / moderation。"),
			ret("data[].endpoints", TypeArray, "该模型可用的端点路径清单。"),
			ret("data[].available", TypeBoolean, "当前是否可调用（已上架且当前可用）。"),
			ret("data[].icon_url", TypeString, "模型图标的绝对地址（模型自己的，没有则回落所属供应商）。").
				withNote("可能为空：这家没有配图标。空值时按首字占位，**不要**自己拼 `/api/icons/**` 路径 —— 路由形态由服务端决定，不是对外契约。"),
			ret("data[].tags", TypeArray, "营销标签（按展示顺序）。无标签时是空数组，不会是 null。").
				withNote("每项含 label（文案）与 color_hex（渲染色，可直接用于文字/边框）。已过期的标签不会出现在这里。"),
			ret("data[].tags[].label", TypeString, "标签文案，最多 12 字。"),
			ret("data[].tags[].color_hex", TypeString, "渲染色（#RRGGBB）。"),
			ret("data[].pricing", TypeObject, "计费口径。").
				withNote("含 billing_mode（tokens/call/spec）、currency、prices（美元微：input/output/cache/call…）、spec_prices（按档位/秒/任务的美元微）、default。金额单位微：1 美元 = 1000000 微。"),
		},
		RunMode: RunJSON,
	},

	KindModelsGet: {
		Kind: KindModelsGet, Name: "单模型查询",
		Summary: "OpenAI 标准 models.retrieve()，查某个模型是否存在及归属。仅**已启用**的模型可查。",
		Fields: []Field{
			pathParam(plat("model", TypeString, ReqRequired, "—", "模型名。")),
		},
		Returns: []Field{
			ret("id", TypeString, "模型名。"),
			ret("object", TypeString, "固定为 model。"),
			ret("owned_by", TypeString, "归属厂商。"),
			ret("icon_url", TypeString, "模型图标的绝对地址。").withNote("**为空时整个键不出现**（不是空串），按可缺省处理。"),
			ret("tags", TypeArray, "营销标签（同 models/list 的 tags 形状）。"),
		},
		// GET + 模型名 + KEY：能试跑（读者验证某模型是否可用的最短路径）。
		RunMode: RunJSON,
	},

	KindModelsDefaults: {
		Kind: KindModelsDefaults, Name: "各类默认模型",
		Summary: "按模态返回推荐的默认模型，`allowed` 表示当前密钥是否被允许调用它。",
		Response: ResponseSpec{
			Envelope: true,
			Notes:    []string{"`data` 下每个模态一个键；示例只展开 `chat`，其余 image / video / audio / music / embedding / rerank / moderation 结构相同。"},
		},
		Returns: []Field{
			ret("chat.model", TypeString, "对话模态的默认模型。").
				withNote("`chat` 只是一个模态键；image / video / audio / music / embedding / rerank / moderation 同构。"),
			ret("chat.allowed", TypeBoolean, "当前密钥是否可用该默认模型。"),
		},
		RunMode: RunJSON,
	},

	KindAccount: {
		Kind: KindAccount, Name: "账户信息",
		Summary: "当前密钥的额度与限额（额度是平台内部单位）。",
		Response: ResponseSpec{
			Envelope: true,
			Notes:    []string{"`data.user` 只在密钥开放「查询用户额度」时出现。"},
		},
		Returns: []Field{
			ret("balance_quota", TypeNumber, "可用额度余额。"),
			ret("frozen", TypeNumber, "进行中请求的冻结额度，结算后释放。"),
			ret("used", TypeNumber, "本密钥累计已用额度。"),
			ret("request_count", TypeInteger, "本密钥累计请求次数。"),
			ret("group", TypeString, "本密钥生效的分组倍率名。"),
			ret("key", TypeObject, "密钥自身的额度上限、过期时间、限速等。").
				withNote("含 id / name / key_prefix / quota_limit / used / status / expired_at / group / rpm_limit / concurrency_limit。"),
			ret("user", TypeObject, "仅当密钥开放「查询用户额度」时返回。").
				withNote("含 username / quota / used / request_count / group / balance_limit。"),
		},
		RunMode: RunJSON,
	},

	KindUsageList: {
		Kind: KindUsageList, Name: "调用明细",
		Summary:  "按时间范围查每笔调用记录（仅当前密钥）。",
		Response: ResponseSpec{Envelope: true},
		Fields: []Field{
			queryParam(plat("start", TypeString, ReqOptional, "近 7 天", "起始时间。")).withNote("RFC3339，如 2026-10-01T00:00:00Z；格式非法会被忽略。"),
			queryParam(plat("end", TypeString, ReqOptional, "今天", "结束时间。")).withNote("RFC3339，同上。"),
			queryParam(plat("modality", TypeString, ReqOptional, "—", "按模态过滤。")),
			queryParam(plat("status", TypeString, ReqOptional, "—", "按结算状态过滤。")),
			queryParam(plat("model", TypeString, ReqOptional, "—", "按模型过滤。")),
			queryParam(plat("page", TypeInteger, ReqOptional, "1", "页码。")),
			queryParam(plat("page_size", TypeInteger, ReqOptional, "20", "每页条数，上限 100。")),
		},
		Returns: []Field{
			ret("items", TypeArray, "明细：模型 / 词块 / 扣费 / 时间 / 状态。"),
			ret("total", TypeInteger, "总条数。"),
			ret("page", TypeInteger, "当前页。"),
			ret("page_size", TypeInteger, "每页条数。"),
		},
		RunMode: RunJSON,
	},

	KindUsageSummary: {
		Kind: KindUsageSummary, Name: "用量汇总",
		Summary: "按模型汇总当前密钥的用量（与调用明细同一份数据实时统计）。",
		Response: ResponseSpec{
			Envelope: true,
			Notes:    []string{"`items` 按扣费从高到低排序；没有用量时是空数组。"},
		},
		Returns: []Field{
			ret("items[].model", TypeString, "模型名。"),
			ret("items[].requests", TypeInteger, "调用次数。"),
			ret("items[].prompt_tokens", TypeInteger, "输入词块合计。"),
			ret("items[].completion_tokens", TypeInteger, "输出词块合计。"),
			ret("items[].charge", TypeInteger, "扣费额度合计。"),
		},
		RunMode: RunJSON,
	},

	KindBillingSubscription: {
		Kind: KindBillingSubscription, Name: "订阅配额（兼容）",
		Summary: "兼容生态客户端（NextChat / LobeChat 等）的余额显示接口。",
		Returns: []Field{
			ret("hard_limit_usd", TypeNumber, "总额度折算美元。"),
			ret("system_hard_limit_usd", TypeNumber, "系统级总额度折算美元。"),
			ret("access_until", TypeInteger, "到期时间戳。"),
		},
		RunMode: RunJSON,
	},

	KindBillingUsage: {
		Kind: KindBillingUsage, Name: "累计用量（兼容）",
		Summary: "兼容生态客户端的已用金额接口，与订阅配额配对使用。",
		Fields: []Field{
			queryParam(plat("start_date", TypeString, ReqOptional, "近 30 天", "统计起始日期。")).withNote("YYYY-MM-DD"),
			queryParam(plat("end_date", TypeString, ReqOptional, "今天", "统计结束日期。")).withNote("YYYY-MM-DD"),
		},
		Returns: []Field{
			ret("total_usage", TypeNumber, "已用金额，单位 0.01 美元。"),
			ret("object", TypeString, "固定为 list。"),
		},
		RunMode: RunJSON,
	},

	// ══ 平台自有 ══

	KindMediaProxy: {
		Kind: KindMediaProxy, Name: "产物代理",
		Summary: "同步图像等产物通过这个地址回传，链接本身即凭证，可直接放进 img / video 标签。",
		Fields: []Field{
			pathParam(plat("token", TypeString, ReqRequired, "—", "平台签发的能力串，由地址与过期时间签名得到。")),
		},
		Returns: []Field{
			ret("（文件流）", TypeBinary, "媒体二进制，支持断点续传（Range）。"),
		},
		Response: ResponseSpec{ContentType: "按原媒体类型"},
		Notes: []string{
			"无需携带 Authorization；链接有过期时间，长期保存请自行转存。",
			"只有图片 / 音频 / 视频会被内联展示，其他类型按附件下载（不会被当成网页执行）。",
			"失败时**不是 JSON**：非 GET/HEAD 返回 405、签名错误 404、已过期 410、限流 429，body 均为纯文本。",
		},
		RunMode: RunBinary,
	},
}
