package apicontract

import "lingdong-api/internal/pkg/modality"

var detailUsageBilling = map[string]Detail{
	// ==================== 用量（4 条） ====================
	//
	// 对照：relay/relay.go（parseUsageFilter / usagePage / PortalUsage /
	// PortalUsageDetail / PortalUsageExport）+ relay/summary.go（PortalUsageSummary）。
	//
	// 三条通路都查过：参数全部来自 handler 内的 c.Query（经 parseUsageFilter 与
	// usagePage 两个 helper），没有 ShouldBindJSON。
	// **全部 strict**：日期或 key_id 非法一律 400，不会静默忽略 ——
	// 静默忽略的表现是"筛了单个 KEY 却返回全部记录"，用户会以为账单错了。

	"usage.list": {
		Params: []Param{
			query("start", TypeString, ReqOptional, "起始时间（RFC3339，含）").
				WithNote("格式非法返回 400，不是静默忽略").WithExample("2026-10-01T00:00:00+08:00"),
			query("end", TypeString, ReqOptional, "结束时间（RFC3339）").
				WithNote("必须不早于 start，否则 400"),
			query("modality", TypeString, ReqOptional, "按模态过滤").
				WithEnum(modality.All...),
			query("status", TypeString, ReqOptional, "按调用状态过滤").
				WithNote("取值由服务端状态机决定，传未知值不会报错（作为普通筛选值处理）"),
			query("model", TypeString, ReqOptional, "按模型名精确过滤").WithExample("gpt-4o-mini"),
			query("key_id", TypeInteger, ReqOptional, "按密钥过滤").
				WithNote("不是正整数返回 400；不传表示全部密钥"),
			query("page", TypeInteger, ReqOptional, "页码，从 1 开始").
				WithDefault("1").WithExample(1).WithLimit("min", 1, "≥ 1"),
			query("page_size", TypeInteger, ReqOptional, "每页条数").
				WithDefault("20").WithExample(20).WithLimit("max", 100, "1-100，超出按 100 截断"),
		},
		Returns: []Return{
			ret("total", TypeInteger, "符合条件的总数"),
			ret("page", TypeInteger, "当前页码"),
			ret("page_size", TypeInteger, "实际生效的每页条数"),
			ret("items[].id", TypeInteger, "调用记录 ID"),
			ret("items[].key_id", TypeInteger, "所用密钥 ID"),
			ret("items[].key_name", TypeString, "所用密钥的备注名").
				WithNote("多把密钥时用它确认「这笔是哪把花的」"),
			ret("items[].created_at", TypeString, "调用时间（RFC3339）"),
			ret("items[].model", TypeString, "模型名"),
			ret("items[].model_icon_url", TypeString, "模型图标的绝对地址").
				WithNote("可能为空（没有配图标）。空值时按首字占位，不要自己拼 `/api/icons/**` 路径"),
			ret("items[].modality", TypeString, "模态"),
			ret("items[].status", TypeString, "调用状态"),
			ret("items[].http_status", TypeInteger, "HTTP 状态码"),
			ret("items[].prompt_tokens", TypeInteger, "输入 token"),
			ret("items[].completion_tokens", TypeInteger, "输出 token"),
			ret("items[].cache_tokens", TypeInteger, "命中缓存的 token"),
			ret("items[].image_tokens", TypeInteger, "图片 token"),
			ret("items[].audio_input_tokens", TypeInteger, "音频输入 token"),
			ret("items[].audio_output_tokens", TypeInteger, "音频输出 token"),
			ret("items[].charge", TypeInteger, "本次扣费（**微**）"),
			ret("items[].latency_ms", TypeInteger, "总耗时（含重试与排队）"),
			ret("items[].service_ms", TypeInteger, "最后一次服务调用耗时"),
			ret("items[].first_token_ms", TypeInteger, "首字延迟"),
			ret("items[].is_stream", TypeBoolean, "是否流式"),
			ret("items[].request_id", TypeString, "请求号（报障用）"),
			ret("items[].error_summary", TypeString, "失败时的分类文案；成功为空"),
			ret("items[].video_seconds", TypeInteger, "视频计费秒数"),
			ret("items[].currency", TypeString, "该条记录的结算币种"),
			ret("modality_dist[].modality", TypeString, "模态"),
			ret("modality_dist[].requests", TypeInteger, "该模态的请求数"),
			ret("modality_dist[].charge", TypeInteger, "该模态的扣费（微）"),
			ret("currency_dist[].currency", TypeString, "结算币种（空币种已归一到 CNY）"),
			ret("currency_dist[].requests", TypeInteger, "该币种的请求数"),
			ret("currency_dist[].charge", TypeInteger, "该币种的已结算扣费（微，不含 pending）"),
			ret("currency_dist[].frozen", TypeInteger, "该币种的进行中冻结（微，仅 pending）"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "start/end 不是 RFC3339、end 早于 start、key_id 非数字"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		RespExample: map[string]any{
			"total": 128, "page": 1, "page_size": 20,
			"items": []any{map[string]any{
				"id": 9001, "key_id": 42, "key_name": "生产环境", "model": "gpt-4o-mini",
				"modality": "chat", "status": "succeeded", "prompt_tokens": 120,
				"completion_tokens": 340, "charge": 1250, "currency": "CNY",
			}},
			"modality_dist": []any{map[string]any{
				"modality": "chat", "requests": 128, "charge": 160000,
			}},
			"currency_dist": []any{map[string]any{
				"currency": "CNY", "requests": 128, "charge": 160000, "frozen": 0,
			}},
		},
		TrialRisk: RiskSafe,
		// Sortable 是**唯一**的白名单来源：handler 据此校验、文档据此渲染
		// 可选值、OpenAPI 据此生成 enum。加字段时只改这里。
		Sortable: []string{"created_at", "latency_ms", "charge"},
	},

	"usage.summary": {
		Params: []Param{
			query("start", TypeString, ReqOptional, "起始时间（RFC3339）").
				WithExample("2026-10-01T00:00:00+08:00"),
			query("end", TypeString, ReqOptional, "结束时间（RFC3339）"),
			query("modality", TypeString, ReqOptional, "按模态过滤").
				WithEnum(modality.All...),
			query("status", TypeString, ReqOptional, "按状态过滤"),
			query("model", TypeString, ReqOptional, "按模型精确过滤"),
			query("key_id", TypeInteger, ReqOptional, "按密钥过滤").
				WithNote("不是正整数返回 400"),
		},
		Returns: []Return{
			ret("items[].model", TypeString, "模型名"),
			ret("items[].requests", TypeInteger, "请求数"),
			ret("items[].prompt_tokens", TypeInteger, "输入 token 合计"),
			ret("items[].completion_tokens", TypeInteger, "输出 token 合计"),
			ret("items[].charge", TypeInteger, "扣费合计（**微**）"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "时间或 key_id 格式非法"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		RespExample: map[string]any{"items": []any{map[string]any{
			"model": "gpt-4o-mini", "requests": 128, "prompt_tokens": 15360,
			"completion_tokens": 43520, "charge": 160000,
		}}},
		TrialRisk: RiskSafe,
	},

	"usage.export": {
		Params: []Param{
			query("start", TypeString, ReqOptional, "起始时间（RFC3339）").
				WithExample("2026-10-01T00:00:00+08:00"),
			query("end", TypeString, ReqOptional, "结束时间（RFC3339）"),
			query("modality", TypeString, ReqOptional, "按模态过滤"),
			query("status", TypeString, ReqOptional, "按状态过滤"),
			query("model", TypeString, ReqOptional, "按模型精确过滤"),
			query("key_id", TypeInteger, ReqOptional, "按密钥过滤"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "时间或 key_id 格式非法"),
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("rate_limited", "本端点单独限 2 次/分钟（其余读端点共享 600 次/分钟）"),
		},
		TrialRisk: RiskSafe,
		// 成功时是文件流：UTF-8 BOM + text/csv + Content-Disposition。
		// 失败时是 JSON 信封 —— 调用方必须按 Content-Type 分流，不能只看状态码。
		// 因此不声明 Returns（不是 JSON data），也不标 NoData（那不是"null"）。
	},

	"usage.detail": {
		Params: []Param{
			path("id", "调用记录 ID"),
		},
		Returns: append([]Return{
			ret("id", TypeInteger, "记录 ID"),
			ret("key_id", TypeInteger, "所用密钥 ID"),
			ret("key_name", TypeString, "密钥备注名"),
			ret("created_at", TypeString, "调用时间（RFC3339）"),
			ret("model", TypeString, "模型名"),
			ret("model_icon_url", TypeString, "模型图标的绝对地址（可能为空）"),
			ret("modality", TypeString, "模态"),
			ret("status", TypeString, "调用状态"),
			ret("http_status", TypeInteger, "HTTP 状态码"),
			ret("prompt_tokens", TypeInteger, "输入 token"),
			ret("completion_tokens", TypeInteger, "输出 token"),
			ret("cache_tokens", TypeInteger, "缓存命中 token"),
			ret("charge", TypeInteger, "扣费（**微**）"),
			ret("currency", TypeString, "结算币种"),
			ret("latency_ms", TypeInteger, "总耗时"),
			ret("service_ms", TypeInteger, "服务耗时"),
			ret("first_token_ms", TypeInteger, "首字延迟"),
			ret("billing_mode", TypeString, "计费模式").
				WithEnum("tokens", "call", "spec").
				WithNote("决定金额怎么算出来：按 token、按次、按规格档位"),
			ret("image_spec", TypeString, "归一后的计费档位（1K / 2K / 3K / 4K 之一）"),
			ret("image_n", TypeInteger, "出图张数"),
			ret("audio_duration_secs", TypeInteger, "音频时长（秒）"),
			ret("audio_chars", TypeInteger, "音频字符数"),
			ret("video_resolution", TypeString, "视频档位"),
			ret("video_seconds", TypeInteger, "视频计费秒数"),
			ret("frozen", TypeInteger, "本笔的冻结额（微）"),
			ret("call_io", TypeObject, "本次调用的报文明细（未留存时为 null）").
				WithNote("分「请求（你发出的）」与「响应（平台交给你的）」两部分；" +
					"服务商侧报文与其地址永不下发"),
			ret("call_io.req_raw", TypeString, "客户端原始请求体（已脱敏；超过留存上限时只保留前缀）"),
			ret("call_io.req_bytes", TypeInteger, "请求体原始字节数（截断前）"),
			ret("call_io.req_truncated", TypeBoolean, "请求体是否被留存上限截断"),
			ret("call_io.req_source", TypeString, "请求体来源").
				WithEnum("raw", "rebuilt", "snapshot", "none").
				WithNote("snapshot 是任务参数快照，字段顺序可能已丢失；rebuilt 表示提交的文件已转为内联数据"),
			ret("call_io.body_mode", TypeString, "正文口径").
				WithEnum("full", "meta").
				WithNote("meta 表示平台按合规要求只留结构摘要，不含正文"),
			ret("call_io.resp_body", TypeString, "平台返回给客户端的响应体（已脱敏）").
				WithNote("失败调用时这里是平台写出的错误 JSON；流式调用是拼接后的完整结果"),
			ret("call_io.resp_bytes", TypeInteger, "响应体字节数"),
			ret("call_io.sse_frames", TypeInteger, "流式响应的帧数（0 表示非流式）"),
			ret("call_io.output_text", TypeString, "从响应体抽出的纯文本输出（≤8 KiB）").
				WithNote("对话类请求可直接读它；没有文本输出时缺省"),
			ret("call_io.media", TypeArray, "产物清单（图片/视频/音频）").
				WithNote("只给类型、格式、大小与序号，不给服务商地址；字节走 /api/portal/usage/{id}/media/{index}"),
			ret("task", TypeObject, "关联的异步任务，可能为 null").
				WithNote("任务型调用的进度与产物都在这里；同步调用没有这个对象。" +
					"字段与 tasks.detail 是**同一份声明**，可直接复用同一份解析"),
		}, taskReturns("task.")...),
		Errors: []ErrCode{
			errCode("invalid_param", "id 不是正整数"),
			errCode("not_found", "记录不存在或不属于当前账号"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		RespExample: map[string]any{
			"id": 9001, "model": "gpt-4o-mini", "modality": "chat",
			"status": "succeeded", "charge": 1250, "billing_mode": "tokens",
			"call_io": map[string]any{
				"req_raw":       `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"你好"}]}`,
				"req_bytes":     62,
				"req_truncated": false,
				"req_source":    "raw",
				"body_mode":     "full",
				"resp_body":     `{"choices":[{"message":{"role":"assistant","content":"你好！"}}]}`,
				"resp_bytes":    58,
				"sse_frames":    0,
				"output_text":   "你好！",
				"media":         []any{},
			},
			"task": map[string]any{
				"id":           taskIDExample,
				"object":       "task",
				"model":        "kling-v3",
				"modality":     "video",
				"status":       "succeeded",
				"kind":         "video",
				"progress":     100,
				"created_at":   1762318830,
				"completed_at": 1762318992,
				"error":        nil,
				"usage":        map[string]any{"images": 0, "seconds": 5, "ref_images": 0},
				"contents": []any{map[string]any{
					"index": 0, "url": "https://api.example.com/api/user/tasks/" + taskIDExample + "/contents/0",
					"content_type": "video/mp4", "bytes": 3145728, "kind": "video",
				}},
			},
		},
		TrialRisk: RiskSafe,
	},

	"usage.overview": {
		Params: []Param{
			query("days", TypeInteger, ReqOptional, "趋势窗口天数，仅支持 7 或 30").WithDefault("7"),
		},
		Returns: []Return{
			ret("today", TypeObject, "今日用量汇总"),
			ret("month", TypeObject, "本月用量汇总"),
			ret("month_recharge", TypeInteger, "本月充值额度（微）"),
			ret("trend", TypeArray, "按日趋势点"),
			ret("generated_at", TypeString, "生成时间（RFC3339）"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "仅会话票可用"),
		},
		RespExample: map[string]any{
			"today": map[string]any{"requests": 0, "charge": 0}, "month": map[string]any{"requests": 0, "charge": 0},
			"month_recharge": 0, "trend": []any{}, "generated_at": "2026-12-23T00:00:00Z",
		},
		TrialRisk:  RiskSafe,
		SessionWhy: WhySession,
	},
	"usage.project": {
		Params: []Param{
			path("pid", "画布项目 ID"),
			query("range", TypeString, ReqOptional, "统计窗口").WithEnum("all", "month", "30d", "7d").WithDefault("30d"),
		},
		Returns: []Return{
			ret("range", TypeString, "实际窗口"),
			ret("summary", TypeObject, "项目汇总"),
			ret("items", TypeArray, "按成员/主体拆分的用量"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "range 不在枚举内"),
			errCode("not_found", "项目不存在或不属于当前用户"),
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("session_required", "仅会话票可用"),
		},
		RespExample: map[string]any{"range": "30d", "summary": map[string]any{}, "items": []any{}},
		TrialRisk:   RiskSafe,
		SessionWhy:  WhySession,
	},

	// ==================== 账单（5 条） ====================
	//
	// 对照：controller/order.go（PortalTransactionList / PortalPackages /
	// PortalOrderList）、controller/user_order.go（UserOrderGet / UserCreateOrder）、
	// service/order/portal.go（PortalOrderView / PortalCreateResult / PortalPayOption）。

	"billing.transactions": {
		Params: []Param{
			query("view", TypeString, ReqOptional, "视图：raw 内部账 / consume 最终消费 / wallet 充值退款").
				WithEnum("raw", "consume", "wallet").
				WithDefault("raw").
				WithNote("raw 含 freeze/settle/release，仅用于对账；用户侧请用 consume/wallet"),
			query("type", TypeString, ReqOptional, "按流水类型过滤").
				WithEnum("freeze", "settle", "release", "recharge", "redeem",
					"refund", "adjust", "invite", "refund_revert", "register_bonus").
				WithNote("未知类型返回 400，不是静默忽略"),
			query("page", TypeInteger, ReqOptional, "页码，从 1 开始").WithDefault("1").WithExample(1),
			query("page_size", TypeInteger, ReqOptional, "每页条数").WithDefault("20").WithExample(20),
		},
		Returns: []Return{
			ret("total", TypeInteger, "总条数"),
			ret("page", TypeInteger, "当前页码"),
			ret("page_size", TypeInteger, "每页条数"),
			ret("items[].id", TypeInteger, "流水 ID"),
			ret("items[].type", TypeString, "流水类型").
				WithNote("raw 含 freeze/settle/release；consume 视图固定为 consume；wallet 含充值/退款/调整/注册赠送"),
			ret("items[].amount", TypeInteger, "变动额（**微**，正为入账、负为出账）"),
			ret("items[].balance_after", TypeInteger, "变动后余额（微）").
				WithNote("raw 视图可拼对账曲线；consume 视图是该笔最终消费后的快照"),
			ret("items[].model", TypeString, "模型标识（仅 consume 视图）"),
			ret("items[].reason", TypeString, "变动原因（人话）"),
			ret("items[].created_at", TypeString, "发生时间（RFC3339）"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "type 不在枚举内，或 page/page_size 越界"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		RespExample: map[string]any{
			"total": 320, "page": 1, "page_size": 20,
			"items": []any{map[string]any{
				"id": 5501, "type": "recharge", "amount": 10000000,
				"balance_after": 22500000, "reason": "充值到账",
			}},
		},
		TrialRisk: RiskSafe,
		// Sortable 是**唯一**的白名单来源：handler 据此校验、文档据此渲染
		// 可选值、OpenAPI 据此生成 enum。加字段时只改这里。
		Sortable: []string{"created_at", "amount"},
	},

	"billing.packages": {
		Returns: []Return{
			ret("items[].id", TypeInteger, "套餐 ID"),
			ret("items[].name", TypeString, "套餐名"),
			ret("items[].price_cent", TypeInteger, "售价（**分**，不是微）").
				WithNote("单位与 credited 不同：price_cent 是分，credited 是微（1 分 = 10000 微）"),
			ret("items[].base", TypeInteger, "基础额度（微）"),
			ret("items[].bonus", TypeInteger, "赠送额度（微）"),
			ret("items[].credited", TypeInteger, "到账总额（微）= base + bonus"),
			ret("items[].badge", TypeString, "角标").
				WithEnum("recommend", "hot", "value").
				WithNote("空串表示不显示；只影响展示，不参与排序或过滤"),
			ret("custom_topup_enabled", TypeBoolean, "是否允许自定义金额充值"),
			ret("min_topup", TypeInteger, "自定义充值的最小金额（微）"),
			ret("balance_limit", TypeInteger, "余额上限（微）；0 表示不限制"),
			ret("scale", TypeInteger, "换算常量：1 单位货币 = scale 微").
				WithNote("金额格式化一律按它换算，不要在客户端写死 1000000"),
			ret("cny_per_usd", TypeInteger, "汇率（分），仅用于展示换算"),
			ret("currency", TypeString, "结算币种代码"),
			ret("currency_symbol", TypeString, "币种符号"),
			ret("pay_options[].method", TypeString, "支付方式代码，下单时原样回传").
				WithNote("取值随平台配置变化，**不要写死**；以本字段为准"),
			ret("pay_options[].label", TypeString, "支付方式中文名（展示用）"),
		},
		Errors: []ErrCode{
			errCode("unauthorized", "缺少或无效的凭证"),
			errCode("internal_error", "服务端异常"),
		},
		RespExample: map[string]any{
			"items": []any{map[string]any{
				"id": 1, "name": "入门包", "price_cent": 1000,
				"base": 10000000, "bonus": 500000, "credited": 10500000,
			}},
			"custom_topup_enabled": true, "min_topup": 1000000,
			"scale": 1000000, "currency": "CNY", "currency_symbol": "¥",
			"pay_options": []any{map[string]any{"method": "alipay", "label": "支付宝"}},
		},
		TrialRisk: RiskSafe,
	},

	"billing.orders_list": {
		Params: []Param{
			query("status", TypeString, ReqOptional, "按订单状态过滤").
				WithEnum("pending", "paid", "refunding", "expired", "refunded", "need_manual").
				WithNote("未知状态返回 400"),
			query("client_order_no", TypeString, ReqOptional, "按调用方幂等号**精确**查询").
				WithNote("最常用的用法：确认「我上次那单到底建成了没有」").
				WithExample("order-20261028-001").
				WithLimit("max_len", 64, "≤ 64"),
			query("page", TypeInteger, ReqOptional, "页码，从 1 开始").WithDefault("1").WithExample(1),
			query("page_size", TypeInteger, ReqOptional, "每页条数").WithDefault("20").WithExample(20),
		},
		Returns: []Return{
			ret("total", TypeInteger, "总条数"),
			ret("page", TypeInteger, "当前页码"),
			ret("page_size", TypeInteger, "每页条数"),
			ret("items[].id", TypeInteger, "订单 ID"),
			ret("items[].out_trade_no", TypeString, "平台订单号"),
			ret("items[].amount_cent", TypeInteger, "支付金额（**分**）"),
			ret("items[].currency", TypeString, "币种"),
			ret("items[].credited", TypeInteger, "到账额度（微）= 售价 × 1e4 + 赠送"),
			ret("items[].status", TypeString, "订单状态").
				WithEnum("pending", "paid", "refunding", "expired", "refunded", "need_manual"),
			ret("items[].pay_method", TypeString, "支付方式代码"),
			ret("items[].pay_method_label", TypeString, "支付方式中文名"),
			ret("items[].package_name", TypeString, "套餐名；自定义金额单为空"),
			ret("items[].expire_at", TypeString, "支付截止时间；过期后需换新幂等号重下"),
			ret("items[].created_at", TypeString, "下单时间"),
			ret("items[].paid_at", TypeString, "到账时间；未支付为 null"),
			ret("items[].refund_status", TypeString, "退款状态；无退款为 null"),
			ret("items[].refund_amount_cent", TypeInteger, "退款金额（分）"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "status 不在枚举内、client_order_no 超长、分页越界"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		RespExample: map[string]any{
			"total": 3, "page": 1, "page_size": 20,
			"items": []any{map[string]any{
				"id": 7001, "out_trade_no": "LD20261028001", "amount_cent": 1000,
				"currency": "CNY", "credited": 10000000, "status": "paid",
				"pay_method": "alipay", "pay_method_label": "支付宝",
			}},
		},
		TrialRisk: RiskSafe,
		// Sortable 是**唯一**的白名单来源：handler 据此校验、文档据此渲染
		// 可选值、OpenAPI 据此生成 enum。加字段时只改这里。
		Sortable: []string{"created_at", "amount"},
	},

	"billing.orders_get": {
		Params: []Param{
			path("id", "订单 ID"),
		},
		Returns: []Return{
			ret("id", TypeInteger, "订单 ID"),
			ret("out_trade_no", TypeString, "平台订单号"),
			ret("amount_cent", TypeInteger, "支付金额（分）"),
			ret("currency", TypeString, "币种"),
			ret("credited", TypeInteger, "到账额度（微）"),
			ret("status", TypeString, "订单状态").
				WithEnum("pending", "paid", "refunding", "expired", "refunded", "need_manual").
				WithNote("**轮询本字段即可**；状态变更的唯一真相源是支付回调"),
			ret("pay_method", TypeString, "支付方式代码"),
			ret("pay_method_label", TypeString, "支付方式中文名"),
			ret("subject", TypeString, "订单标题"),
			ret("package_name", TypeString, "套餐名"),
			ret("expire_at", TypeString, "支付截止时间"),
			ret("created_at", TypeString, "下单时间"),
			ret("paid_at", TypeString, "到账时间"),
			ret("refund_status", TypeString, "退款状态"),
			ret("refund_mode", TypeString, "退款方式"),
			ret("refund_amount_cent", TypeInteger, "退款金额（分）"),
			ret("refund_reason", TypeString, "退款原因"),
			ret("refund_at", TypeString, "申请退款时间"),
			ret("refund_done_at", TypeString, "退款完成时间"),
		},
		Errors: []ErrCode{
			errCode("order_not_found", "订单不存在或不属于当前账号（两者不区分）"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		RespExample: map[string]any{
			"id": 7001, "out_trade_no": "LD20261028001", "amount_cent": 1000,
			"currency": "CNY", "credited": 10000000, "status": "paid",
		},
		TrialRisk: RiskSafe,
	},

	"billing.orders_qrcode": {
		Params: []Param{
			path("id", "订单 ID"),
		},
		Returns: []Return{
			ret("qr.mode", TypeString, "二维码形态").
				WithEnum("image", "content", "none").
				WithNote("image=直接渲染 data_url；content=用前端二维码库按 content 生成；" +
					"none=该订单没有二维码（跳转式收银台），请改用 cashier_url / pay_url"),
			ret("qr.data_url", TypeString, "二维码图片（data URL，mode=image 时有值）"),
			ret("qr.content", TypeString, "二维码内容原值（mode=content 时有值，由客户端本地渲染成矢量二维码）"),
			ret("expires_in", TypeInteger, "二维码剩余有效期（秒）"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "订单 ID 非法"),
			errCode("order_not_found", "订单不存在或不属于当前账号（两者不区分）"),
			errCode("pay_gateway_unavailable", "支付服务暂时不可用（取码超时/网络抖动），可用同一订单重试"),
			errCode("pay_qr_unavailable", "二维码地址无效或不可渲染，重试无用，请重新生成订单"),
			errCode("unauthorized", "缺少或无效的凭证"),
		},
		RespExample: map[string]any{
			"qr":         map[string]any{"mode": "content", "content": "weixin://wxpay/xxx"},
			"expires_in": 900,
		},
		TrialRisk: RiskSafe,
	},

	"billing.orders_create": {
		Params: []Param{
			body("package_id", TypeInteger, ReqConditional, "充值套餐 ID").
				WithReq("未传 amount 时必填；两者都传时以套餐为准").
				WithExample(1),
			body("amount", TypeString, ReqConditional, "自定义充值金额，十进制文本").
				WithReq("未传 package_id 时必填；需要平台开启自定义充值").
				WithNote("最多两位小数；传数字也会被接受，但请用字符串避免浮点误差").
				WithExample("10.50").
				WithLimit("pattern", 0, `^\d{1,8}(\.\d{1,2})?$`),
			body("method", TypeString, ReqRequired, "支付方式代码").
				WithNote("取值来自 GET /api/user/packages 的 pay_options[].method，**不要写死**").
				WithExample("alipay"),
			// 空串**合法**（见 controller/user_order.go validClientOrderNo）：
			// 写成必填会让接入方以为"不传就 400"，实际不传是"每次新建一笔订单" ——
			// 那个后果比 400 危险得多（重复充值、重复扣款）。
			body("client_order_no", TypeString, ReqOptional, "调用方幂等号（强烈建议传）").
				WithNote("不传 = 没有幂等保护，重复提交会建出多笔订单").
				WithNote("同号重复提交永远返回同一张订单；**不传就没有幂等保护**，"+
					"一次网络重试会真的多出一笔待付单").
				WithExample("order-20261028-001").
				WithLimit("max_len", 64, "1-64，限 [A-Za-z0-9_.:-]").
				WithLimit("pattern", 0, `^[A-Za-z0-9_.:-]{1,64}$`),
		},
		Returns: []Return{
			ret("id", TypeInteger, "订单 ID"),
			ret("out_trade_no", TypeString, "平台订单号"),
			ret("amount_cent", TypeInteger, "支付金额（**分**）"),
			ret("currency", TypeString, "币种"),
			ret("credited", TypeInteger, "到账额度（微）"),
			ret("status", TypeString, "订单当前状态").
				WithEnum("pending", "paid", "expired").
				WithNote("**幂等重放时靠它区分「还没付」与「已经付过了」**；" +
					"paid 就不要再发起支付，expired 请换新号重下"),
			ret("pay_method", TypeString, "支付方式代码"),
			ret("pay_method_label", TypeString, "支付方式中文名"),
			ret("cashier_url", TypeString, "平台收银台页面地址").
				WithNote("可选：把用户导到这个页面也能完成支付"),
			ret("pay_url", TypeString, "支付跳转地址"),
			ret("qr_ref", TypeString, "二维码原值").
				WithNote("请自行渲染二维码，不要把地址转给第三方渲染服务"),
			ret("expires_in", TypeInteger, "支付链接有效期（秒）"),
			ret("auto_redirect", TypeBoolean, "pay_url 是否是必须整页跳转的收银台页").
				WithNote("true 时直接跳转，不要尝试渲染二维码"),
			ret("pay_failed", TypeBoolean, "幂等重放时该订单此前支付服务建单失败（无支付信息）").
				WithNote("仅幂等重放失败单时出现；pay_retryable=true 用同一幂等号重试，false 需换新号重新下单"),
			ret("pay_retryable", TypeBoolean, "可用同一个幂等号重试该订单").
				WithNote("true=同号重试；false=尝试次数已耗尽，请换新幂等号重新下单"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "幂等号非法、金额格式错或 ≤ 0、method 缺失"),
			errCode("package_unavailable", "套餐已下架或不属于当前币种"),
			errCode("custom_topup_disabled", "平台未开启自定义金额充值"),
			errCode("amount_below_min", "自定义金额低于起充额"),
			errCode("amount_too_large", "自定义金额超出上限"),
			errCode("balance_limit_exceeded", "充值后会超过余额上限"),
			errCode("topup_in_progress", "已有在途订单占用了余额上限额度"),
			errCode("pay_method_unavailable", "所选支付方式当前不可用"),
			errCode("pay_method_disabled", "所选支付方式已被平台关闭"),
			errCode("pay_not_configured", "平台未配置任何可用支付方式"),
			errCode("pay_gateway_busy", "支付网关繁忙，请用**同一个幂等号**重试"),
			errCode("pay_gateway_error", "支付网关返回错误，请用同一个幂等号重试"),
			errCode("scope_denied", "所用凭证没有 billing:write 权限"),
		},
		ReqExample: map[string]any{
			"package_id": 1, "method": "alipay", "client_order_no": "order-20261028-001",
		},
		RespExample: map[string]any{
			"id": 7002, "out_trade_no": "LD20261028002", "amount_cent": 1000,
			"currency": "CNY", "credited": 10000000, "status": "pending",
			"pay_method": "alipay", "pay_method_label": "支付宝",
			"pay_url": "https://example.com/pay/xxx", "expires_in": 900,
			"auto_redirect": false,
		},
		TrialRisk:     RiskConfirm,
		ScopeEnforced: true,
	},

	"billing.redeems": {
		Params: []Param{
			query("page", TypeInteger, ReqOptional, "页码").WithExample("1"),
			query("page_size", TypeInteger, ReqOptional, "每页条数（≤ 100）").WithExample("20"),
		},
		Returns: []Return{
			ret("items[].id", TypeInteger, "兑换记录 ID"),
			ret("items[].code", TypeString, "兑换码"),
			ret("items[].amount", TypeInteger, "面额（微）"),
			ret("items[].batch", TypeString, "批次"),
			ret("items[].used_at", TypeString, "兑换时间（RFC3339）"),
			ret("items[].expires_at", TypeString, "码的过期时间（可能为空）"),
			ret("total", TypeInteger, "总条数"),
			ret("page", TypeInteger, "当前页码"),
			ret("page_size", TypeInteger, "每页条数"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "分页参数非法"),
			errCode("session_required", "API 密钥不能查看兑换记录"),
		},
		RespExample: map[string]any{
			"items": []any{map[string]any{
				"id": 12, "code": "LD-XXXX", "amount": 10000000, "batch": "202610",
				"used_at": "2026-10-20T10:00:00+08:00", "expires_at": nil,
			}},
			"total": 1, "page": 1, "page_size": 20,
		},
		SessionWhy: WhySession,
	},

	"billing.redeem": {
		Params: []Param{
			body("code", TypeString, ReqRequired, "兑换码").WithExample("LD-XXXX-XXXX"),
		},
		Returns: []Return{
			ret("amount", TypeInteger, "到账额度（**微**）").
				WithNote("入账即生效，可对照 GET /api/user/self 的 balance 与流水 type=redeem 核对"),
		},
		Errors: []ErrCode{
			errCode("invalid_param", "缺少 code"),
			errCode("redeem_invalid", "兑换码不存在"),
			errCode("redeem_used", "兑换码已被使用"),
			errCode("redeem_expired", "兑换码已过期"),
			errCode("scope_denied", "自建 API KEY 无此权限，请用会话票或托管密钥"),
		},
		ReqExample:    map[string]any{"code": "LD-XXXX-XXXX"},
		RespExample:   map[string]any{"amount": 10000000},
		TrialRisk:     RiskConfirm,
		ScopeEnforced: true,
	},
}
