package agent

import (
	"context"
	"encoding/json"
	"time"

	"lingdong-api/internal/service/schema"
)

// 本文件是 AI 能调用的全部工具（20 个）。
//
// 三条设计原则（改之前先读）：
//  1. **工具不写生产表**。唯一的写工具是 propose_change / submit_unsupported，
//     它们只写 agent_proposals。缺位比 prompt 里的"请不要"可靠一万倍：
//     模型被注入后能做的事，就是这些工具能做的事。
//  2. 工具失败**以数据形式返回**（`{"ok":false,...}`），不抛传输错误。
//     模型看到结构化的失败原因才能自我修正；抛错误只会让它换个说法再试一次。
//  3. 结果 ≤ 8KB。一轮里塞三份全量表就会把上下文顶爆，模型随后开始"忘记"前面的约束。

const (
	// toolResultMaxBytes 是单个工具结果的字节上限（超出截断并置 truncated）。
	toolResultMaxBytes = 8 * 1024
	// toolDefaultLimit / toolMaxLimit 是所有列表工具的默认与上限条数。
	toolDefaultLimit = 20
	toolMaxLimit     = 50
)

// toolEnv 携带一次会话的上下文与副作用收集器。
type toolEnv struct {
	Ctx       context.Context
	SessionID uint64
	MessageID uint64
	AdminID   uint64
	// ProposedIDs 收集本次会话内产生的提案（供编排层发 SSE proposal 事件）。
	ProposedIDs []uint64
	// ToolsUsed 是本次会话调过的工具名（落进消息轨迹，事后可查"它查了什么"）。
	ToolsUsed []string
	// AllProposed 是本轮产生过的全部提案（含已发过事件的），只用于落消息轨迹。
	AllProposed []uint64
	// Calls 是"工具 + 参数"的调用次数（防同一调用反复烧 token）。
	Calls map[string]int
	// FailStreak 是同一工具连续**业务**失败次数（目标不存在/上游拒绝这类，
	// 换措辞也不会变）。成功的工具调用会把它清零。
	FailStreak map[string]int
	// ArgStreak 是同一工具连续**参数/语法**失败次数。
	//
	// 与 FailStreak 分开的理由：参数写坏只说明这一段没写对，工具与目标是好的。
	// 混在一起就会出现"写坏三次 JSON 就整轮中止"，而那三次其实是同一个括号。
	ArgStreak map[string]int
	// Repeat 是同一工具"重复相同调用且被防重复拦下"的次数。
	//
	// 它不是失败（工具与目标都没问题），但它说明**模型卡住了**：拿到同样的结果
	// 还在原样再要一次。不单独计数会空转到步数耗尽（实测 12 步全 repeated_call），
	// 计入 FailStreak 又会在第 3 次直接中止而救不回来 —— 所以它是一个独立阈值。
	Repeat map[string]int
	// Trace 是本轮的有序执行轨迹（文本 / 思维链 / 工具 / 提案），落进 parts.items。
	// 为什么不用两个平铺数组（tools + proposals）代替：那样恢复不出先后顺序，
	// 前端就只能把工具卡统一堆在消息末尾 —— 那正是重构前的样子。
	Trace []traceItem

	// Scope 是本次入口允许触碰的实体（空 = 不限制）。
	//
	// 与 EnforceScope 同一套词表：apply 时校验提案，工具层校验**直接写库**的动作
	// （文档工具就是这一类 —— 它不产生提案，scope 必须在调用点拦住）。
	Scope []string

	// RunID / Step / MaxSteps 供 ask_user 判断"还来不来得及问"。
	RunID    uint64
	Step     int
	MaxSteps int
	// AskReady 表示本轮允许提问（运行期注入；单测里不带它 → 直接返回 unavailable，
	// 绝不能让工具在测试里等 60 秒）。
	AskReady bool
	// AskCount 是本轮已问次数（上限见 askMaxPerRun）。
	AskCount int
	// WaitTotal 是本轮花在"等人回答"上的时长。
	// finalize 会把它从 latency 里扣掉：否则 agent_runs.latency_ms 会把
	// "人在打字"算成"模型很慢"，stats 的均值跟着失真。
	WaitTotal time.Duration
	// Emit 让工具能发事件（目前只有 ask 与心跳用它）。
	Emit Emitter
}

// emitEvent 是工具层发事件的唯一出口（Emit 为空时静默成功）。
func (e *toolEnv) emitEvent(ev Event) error {
	if e == nil || e.Emit == nil {
		return nil
	}
	return e.Emit(ev)
}

// ToolSpecs 返回全部工具声明（顺序稳定，便于测试与 prompt 缓存）。
func ToolSpecs() []ToolSpec {
	defs := []struct {
		name   string
		desc   string
		params string
	}{
		{"schema_get", "读取平台字段手册（唯一权威，不要凭记忆编字段名）。何时用：写 data 前必须读 section=\"plan\" + entity=<实体>；写 spec 前必须读 section=\"spec_dsl\"；算价前读 section=\"spec_prices\"；写对外文档前读 section=\"docs_text\"（流程/判据/体检码；字段形状见 doc_* 工具参数）。一次只取要写的那一层，别把 all 全拉下来。",
			""},
		{"spec_support_check", "根据上游文档归纳出的特征，判断该供应商能否用声明式规格（L2）接入，还是必须写内置适配器（L3）。",
			`{"type":"object","properties":{"features":{"type":"array","items":{"type":"string"},"description":"从文档里归纳出的能力特征，如 \"custom auth header\"、\"async task polling\""}},"required":["features"]}`},
		{"vendor_list", "列出供应商分组（模型的 vendor 字段必须先存在）。",
			`{"type":"object","properties":{"limit":{"type":"integer"}}}`},
		{"adapter_list", "列出已注册的适配器（内置与规格）及其能力。",
			`{"type":"object","properties":{}}`},
		{"channel_list", "列出渠道（不含密钥）。",
			`{"type":"object","properties":{"query":{"type":"string"},"adapter_id":{"type":"string"},"limit":{"type":"integer"}}}`},
		{"channel_get", "读取单个渠道详情与它绑定的模型。",
			`{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"]}`},
		{"model_list", "列出模型。",
			`{"type":"object","properties":{"modality":{"type":"string"},"query":{"type":"string"},"limit":{"type":"integer"}}}`},
		{"model_get", "读取单个模型的完整配置（含计价格与绑定）。",
			`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`},
		{"spec_list", "列出声明式规格。", `{"type":"object","properties":{}}`},
		{"spec_get", "读取单个规格的完整 DSL。",
			`{"type":"object","properties":{"slug":{"type":"string"}},"required":["slug"]}`},
		{"pricing_basis", "读取币种与金额刻度（微）、汇率、分组折扣（微比例）与默认价。算价前必读。",
			`{"type":"object","properties":{}}`},
		{"skill_read", "读取平台内置知识包（SKILL）：判层、提案形状、规格 DSL、定价、绑定、文档写作。写配置前先读对应那一篇。",
			""},
		// ── 对外文档（v7）──
		//
		// 这 10 个工具**没有发布能力**：发布是人的动作（缺位比提示词可靠）。
		// 写工具只落草稿，且必须带上"能不能发布"的体检结论（problems），
		// 让模型自己发现"没绑端点/缺 202 变体"这类错误，而不是等人工点发布才被打回。
		{"doc_tree", "列出对外文档的节点与接口（含草稿）。写文档前先看这里找到 node/key。",
			`{"type":"object","properties":{"query":{"type":"string","description":"按标题/key 过滤"},"section":{"type":"string","description":"只取某个板块（如 images/videos/general）"},"limit":{"type":"integer","description":"最多返回多少个节点，默认 20"}}}`},
		{"doc_node_get", "读一个文档节点（标题/成员/接口清单/体检结论）。改节点前必须先读。",
			`{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}`},
		{"doc_node_create", "新建文档节点（草稿）。kind=family 时必须给 members（模型 ID）。",
			`{"type":"object","properties":{"key":{"type":"string","description":"小写字母/数字/-_.，创建后不可改"},"kind":{"type":"string","enum":["family","general","guide","protocol"]},"title":{"type":"string"},"section":{"type":"string"},"summary":{"type":"string"},"members":{"type":"array","items":{"type":"string"}},"representative":{"type":"string","description":"示例里 model 填哪个；留空取第一个成员"}},"required":["key","kind","title","section"]}`},
		{"doc_node_update", "改节点元信息（增量：只提交要改的键；数组是整体替换）。保存会转为草稿。",
			`{"type":"object","properties":{"key":{"type":"string"},"title":{"type":"string"},"summary":{"type":"string"},"section":{"type":"string"},"members":{"type":"array","items":{"type":"string"}},"representative":{"type":"string"},"hidden":{"type":"boolean"},"sort":{"type":"integer"},"blocks":{"type":"array","items":{"type":"object","properties":{"type":{"type":"string","enum":["para","note","steps","bullets","code"]},"text":{"type":"string"},"title":{"type":"string"},"items":{"type":"array","items":{"type":"string"}},"lang":{"type":"string"},"code":{"type":"string"}},"required":["type"]}},"version":{"type":"integer","description":"读到的 version；与库内不一致会返回 version_conflict"}},"required":["key"]}`},
		{"doc_endpoint_get", "读一篇接口文档全文（字段/响应/示例/错误码/体检），并给出本板块可绑定的平台端点。改之前必须先读。",
			`{"type":"object","properties":{"node":{"type":"string"},"key":{"type":"string"}},"required":["node","key"]}`},
		{"doc_endpoint_create", "在节点下新建接口文档（草稿）。能绑定就先绑（看 doc_endpoint_get 的 bindable_transports）。",
			""},
		{"doc_endpoint_update", "改一篇接口文档（增量：只提交要改的键；数组整体替换，不是合并）。保存会转为草稿。",
			""},
		{"doc_fields_write", "只替换请求字段（字段多时用它，避免整篇回传）。数组整体替换。",
			""},
		{"doc_check", "文档体检（与发布按钮同一个判据）。不给参数=全站。",
			`{"type":"object","properties":{"node":{"type":"string"},"key":{"type":"string","description":"给了 node+key 就查这一篇；只给 node 查整节点"}}}`},
		{"doc_seed_diff", "只读差异：出厂种子里有哪些节点/接口还没落库（不写库，启动时会自动补齐）。",
			`{"type":"object","properties":{}}`},
		{"docs_read", "读取已上传的上游文档副本（分段）。目录在系统提示里（含 kind 与 read_hint）；一次读一块，next_offset 推进到 eof 才算读完。",
			`{"type":"object","properties":{"doc_id":{"type":"integer"},"offset":{"type":"integer"},"limit":{"type":"integer"},"section":{"type":"integer","description":"按目录小节下标读（与 offset 二选一）"}},"required":["doc_id"]}`},
		{"validate_draft", "预演草稿（与 propose_change 同一条管线：同事务内真跑一遍再回滚）。何时用：提交提案前必做。一次多大：1–2 个 operations 最稳，上限 12。写不下就分块：先 mode=\"shape\" 只验 JSON 与规格语法，凑齐后必须再跑 mode=\"full\"。失败怎么改：按返回的 index/field/line/column 只改那一处，别整份重写。",
			""},
		{"ask_user", "向运营提一个必须由人决定的问题，并**原地等回答**（最多 60 秒），答完继续本轮。仅在缺信息会导致做错方向时用；能自己查到的（端点/价格/规格字段）不要问。",
			""},
		{"dry_run_draft", "零成本连通性/鉴权探测（不建渠道、不扣费）。何时用：新建渠道、或改 base_url/adapter_id 时必须先探，否则提案无法应用。规格还没落库时把 DSL 内联在 spec 里。同一会话内同地址同密钥 24 小时内探过就不必重探（回执会说明）。失败怎么改：401/403 是密钥问题，404 是路径问题，超时是地址或网络问题。",
			`{"type":"object","properties":{"adapter_id":{"type":"string","description":"如 spec:<slug> 或内置适配器名"},"base_url":{"type":"string","description":"上游根地址，不要带路径"},"api_key":{"type":"string","description":"只用于本次探测，不落库、不回显"},"spec":{"type":"object","description":"规格尚未落库时内联 DSL（与 adapter_spec 的 spec 同构）"},"probe":{"type":"string","enum":["models","chat_min","none"],"description":"探到哪一步：models=列模型（最强，推荐）、chat_min=发一次最小对话、none=只校验地址可达与鉴权头"}},"required":["adapter_id","base_url"]}`},
		// operations 的 schema 由结构体反射生成（见 plan_schema.go）：
		// 手写在这里会与 planspec 的结构体分叉，而分叉的症状是"模型照着写却 plan_invalid"。
		{"propose_change", "提交变更提案（只写提案表，不生效；由运营在管理台确认）。何时用：validate_draft 通过之后。一次多大：operations 上限 12，超了就分多份提案。失败怎么改：按返回的 index/field 只改那一处再提交，不要整份重写。",
			""},
		{"submit_unsupported", "当该上游必须写内置适配器（L3）时，把结论沉淀成一条 unsupported 提案。",
			`{"type":"object","properties":{"vendor":{"type":"string"},"reasons":{"type":"array","items":{"type":"string"}},"required_features":{"type":"array","items":{"type":"string"}}},"required":["vendor","reasons"]}`},
	}
	out := make([]ToolSpec, 0, len(defs))
	for _, d := range defs {
		params := json.RawMessage(d.params)
		if d.name == "propose_change" {
			params = proposeChangeParams()
		}
		if d.name == "skill_read" {
			params = skillReadParams()
		}
		if d.name == "schema_get" {
			params = schemaGetParams()
		}
		if d.name == "validate_draft" {
			params = draftParams()
		}
		if d.name == "ask_user" {
			params = askParams()
		}
		if d.name == "doc_endpoint_create" {
			params = docEndpointCreateParams()
		}
		if d.name == "doc_endpoint_update" {
			params = docEndpointUpdateParams()
		}
		if d.name == "doc_fields_write" {
			params = docFieldsWriteParams()
		}
		out = append(out, ToolSpec{
			Type: "function",
			Function: ToolFunction{
				Name: d.name, Description: d.desc, Parameters: params,
			},
		})
	}
	return out
}

// proposeChangeParams 是 propose_change 的参数契约（operations 由结构体反射生成）。
func proposeChangeParams() json.RawMessage {
	m := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"summary": map[string]any{
				"type": "string", "description": "一句话说明这次变更（展示在提案卡片上）",
			},
			"operations": map[string]any{
				"type":        "array",
				"minItems":    1,
				"maxItems":    maxDraftOps,
				"description": "变更操作（1–12 条，与 validate_draft 完全同构）。服务端按依赖顺序（供应商→规格→渠道→模型→绑定）重排，不必自己排序；update 时 data 只提交要改的字段，省略的保持库内现值。",
				"items":       json.RawMessage(planOperationsSchema()),
			},
			"doc_ids": map[string]any{
				"type": "array", "items": map[string]any{"type": "integer"},
				"description": "本次设计依据的上游文档 id（可追溯）",
			},
		},
		"required": []string{"summary", "operations"},
	}
	b, _ := json.Marshal(m)
	return b
}

// draftParams 是 validate_draft 的参数 schema。
//
// 与 propose_change 同构，但**只留 operations**：
//  1. 预演不写提案，`summary` / `doc_ids` 没有落点；
//  2. `toolValidateDraft` 用 strictUnmarshal 解析，多传一个字段会被当成参数错误，
//     模型照着 propose_change 的 schema 传 summary 就会莫名其妙失败。
func draftParams() json.RawMessage {
	m := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"operations": map[string]any{
				"type":        "array",
				"minItems":    1,
				"maxItems":    maxDraftOps,
				"description": "要预演的操作（1–12 条，与 propose_change 的 operations 完全同构）。mode=full 时服务端在同一事务里真跑一遍再回滚：通过即代表提案能提交。",
				"items":       json.RawMessage(planOperationsSchema()),
			},
			"mode": map[string]any{
				"type": "string",
				"enum": []string{"full", "shape"},
				"description": "full（默认）=完整预演；shape=只校验 JSON 结构与 spec DSL 语法（跳过跨操作规则、不查库、不试跑），" +
					"用于分块确认「这一段写对了」。shape 通过后，全部操作凑齐还必须再跑一次 full。",
			},
		},
		"required": []string{"operations"},
	}
	b, _ := json.Marshal(m)
	return b
}

// ExecTool 执行一个工具调用。
//
// 参数一律走严格解析（DisallowUnknownFields）：模型极擅长发明看起来合理的字段名，
// 静默忽略它们的后果是"提案显示已配置、实际什么都没写"。
func ExecTool(env *toolEnv, call ToolCall) any {
	fn, ok := toolImpls[call.Name]
	if !ok {
		return toolError("unknown_tool", "没有名为 "+call.Name+" 的工具", "")
	}
	// 参数解析只有这一个入口（jsonargs.go）：它负责无歧义修复、截断识别，
	// 以及**可定位的**失败回执（offset/行列/片段/未闭合栈/hint）。
	args, argErr := ParseToolArgs(call.Arguments, call.Truncated)
	if argErr != nil {
		return argErr.Result()
	}
	raw, err := fn(env, args)
	if err != nil {
		// 工具实现不该把 Go error 直接漏到这一层：它会被 json.Marshal 成 `{}`，
		// 且 okFlag 默认 true —— 模型看到"成功但结果为空"，FailStreak 也不增长。
		// 统一转成结构化工具错误，让模型能读懂并自我修正。
		return toolError("tool_internal", err.Error(), "")
	}
	return clipResult(raw)
}

type toolFunc func(env *toolEnv, args json.RawMessage) (any, error)

var toolImpls = map[string]toolFunc{
	"schema_get":          toolSchemaGet,
	"spec_support_check":  toolSpecSupportCheck,
	"vendor_list":         toolVendorList,
	"adapter_list":        toolAdapterList,
	"channel_list":        toolChannelList,
	"channel_get":         toolChannelGet,
	"model_list":          toolModelList,
	"model_get":           toolModelGet,
	"spec_list":           toolSpecList,
	"spec_get":            toolSpecGet,
	"pricing_basis":       toolPricingBasis,
	"skill_read":          toolSkillRead,
	"doc_tree":            toolDocTree,
	"doc_node_get":        toolDocNodeGet,
	"doc_node_create":     toolDocNodeCreate,
	"doc_node_update":     toolDocNodeUpdate,
	"doc_endpoint_get":    toolDocEndpointGet,
	"doc_endpoint_create": toolDocEndpointCreate,
	"doc_endpoint_update": toolDocEndpointUpdate,
	"doc_fields_write":    toolDocFieldsWrite,
	"doc_check":           toolDocCheck,
	"doc_seed_diff":       toolDocSeedDiff,
	"docs_read":           toolDocsRead,
	"validate_draft":      toolValidateDraft,
	"ask_user":            toolAskUser,
	"dry_run_draft":       toolDryRunDraft,
	"propose_change":      toolProposeChange,
	"submit_unsupported":  toolSubmitUnsupported,
}

/* ------------------------------ 读工具 ------------------------------ */

// schemaSectionNames 是 schema_get 的合法 section（工具声明、分派、报错三处共用）。
//
// 三处共用是刻意的：这份清单曾经只在 enum 里出现，而 switch 漏了 `plan`，
// 于是提示词让模型调一个不存在的分支，模型只能猜字段 —— 本次故障就是这么来的。
var schemaSectionNames = []string{
	"all", "endpoints", "capabilities", "spec_prices", "labels", "limits", "adapters", "plan", "spec_dsl", "docs_text",
}

// schemaReadSections 是"平台目录"类 section 的投影（表驱动，避免 switch 漂移）。
var schemaReadSections = map[string]func(schema.Catalog) map[string]any{
	"endpoints": func(c schema.Catalog) map[string]any {
		return map[string]any{"endpoints": c.Endpoints}
	},
	"capabilities": func(c schema.Catalog) map[string]any {
		return map[string]any{"capabilities": c.Capabilities, "modalities": c.Modalities}
	},
	"spec_prices": func(c schema.Catalog) map[string]any {
		return map[string]any{"spec_prices": c.SpecPrices, "modalities": c.Modalities}
	},
	"labels":   func(c schema.Catalog) map[string]any { return map[string]any{"field_labels": c.FieldLabels} },
	"limits":   func(c schema.Catalog) map[string]any { return map[string]any{"limits": c.Limits} },
	"adapters": func(c schema.Catalog) map[string]any { return map[string]any{"adapters": c.Adapters} },
}

// schemaGetParams 与 PlanDictionary/SpecDictionary 的实际能力保持一致。
func schemaGetParams() json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"section": map[string]any{
				"type": "string", "enum": schemaSectionNames,
				"description": "plan=提案字段表；spec_dsl=规格 DSL 字段表；all=平台目录",
			},
			"entity": map[string]any{
				"type": "string", "enum": planEntityNames(),
				"description": "仅 section=plan：只回该实体（省上下文）",
			},
			"part": map[string]any{
				"type": "string", "enum": specParts,
				"description": "仅 section=spec_dsl：只回该层",
			},
		},
	})
	return b
}

func planEntityNames() []string {
	out := make([]string, 0, len(planEntityList))
	for _, e := range planEntityList {
		out = append(out, e.name)
	}
	return out
}
