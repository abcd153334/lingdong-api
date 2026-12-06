package apidoc

import "strings"

// 本文件是**端点字段契约的唯一真相源**（L1 的字段维度）。
//
// 改动本文件的四条铁律：
//  1. 不写价格、不写秒单价、不写档位单价 —— 那些是 models.spec_prices 的事实，
//     由 project.go 从 billing.SpecFacts 注入。写死必在改价后失真。
//  2. 不写任何上游/渠道/厂商内部键。厂商专属的**对外**字段标 TierVendor 即可，
//     Desc 里写清「只对哪些模型有效」。
//  3. 枚举若随模型变化，必须把 EnumSource 标成 image_tier / video_tier 而不是 static：
//     judge.go 用 EnumSource.IsModelDriven() 判定「这个模型是否需要独立文档」，
//     标错会让全部模型被判成需要（判定失效）或都不需要（用户看不到档位）。
//  4. Name 是**投影后的字段路径**（`input_reference[].type`、`metadata.aigc_watermark`），
//     它同时是 model_docs.field_notes 的 key 校验依据、运行面板锚点、Markdown 表格列。
//     写法和别处不一致 = 运营写的字段补充说明永远命不中（V4 直接拒绝保存）。

// ── 构造助手 ──
//
// 为什么用助手而不是把结构体字面量写满：一个字段有 12 个可填项，42 个端点几百个字段，
// 字面量写法会让「必填/默认值/说明」淹没在样板里，review 时看不出哪条真的改了。
// 助手把 90% 的字段压成一行，把注意力留给真正有差异的约束与枚举。

func plat(name string, t Type, req Required, def, desc string) Field {
	return Field{Name: name, Type: t, In: InBody, Required: req, Default: def, Desc: desc, Tier: TierPlatform}
}

func std(name string, t Type, req Required, def, desc string) Field {
	return Field{Name: name, Type: t, In: InBody, Required: req, Default: def, Desc: desc, Tier: TierStandard}
}

func vendor(name string, t Type, req Required, def, desc, onlyModels string) Field {
	return Field{Name: name, Type: t, In: InBody, Required: req, Default: def, Desc: desc,
		Tier: TierVendor, OnlyModels: onlyModels}
}

// stdOnly 是「OpenAI 官方字段，但只有部分模型认」。
//
// 为什么不能只写成 std 或只写成 vendor：
//   - 写成 std（不带适用范围），读者会以为每个图片模型都吃 `output_compression`
//     —— Seedream 只认 png/jpeg，传了不生效；
//   - 写成 vendor（第三方扩展），会把它归到「厂商私有字段」里，
//     读者以为要换一家厂商才能用，而它其实是 OpenAI 原生能力。
//
// 分层（Tier）表示「这是谁定的字段」，适用范围（OnlyModels）表示「谁认它」，
// 两件事分开表达才不会对任一侧说谎。
func stdOnly(name string, t Type, req Required, def, desc, onlyModels string) Field {
	return Field{Name: name, Type: t, In: InBody, Required: req, Default: def, Desc: desc,
		Tier: TierStandard, OnlyModels: onlyModels}
}

func alias(name string, t Type, req Required, def, desc string) Field {
	return Field{Name: name, Type: t, In: InBody, Required: req, Default: def, Desc: desc, Tier: TierAlias}
}

// pathParam / queryParam 把字段位置切到 path / query（body 是默认）。
func pathParam(f Field) Field  { f.In = InPath; return f }
func queryParam(f Field) Field { f.In = InQuery; return f }
func formParam(f Field) Field  { f.In = InForm; return f }

// withNote 往字段说明里**追加一段**（空行分段）。
//
// 名字保留是因为播种代码里到处都在用它，但语义已经变了：字段说明只有一列文字，
// 不再有「说明 / 补充说明 / 分组说明」三层。多段就是多行，前台按段落显示，
// 后台是一个多行文本框 —— 与读者看到的完全一致。
func (f Field) withNote(s string) Field {
	s = strings.TrimSpace(s)
	if s == "" {
		return f
	}
	if strings.TrimSpace(f.Desc) == "" {
		f.Desc = s
		return f
	}
	f.Desc = strings.TrimSpace(f.Desc) + "\n" + s
	return f
}

// withEnum 标静态枚举。
func (f Field) withEnum(v ...string) Field { f.Enum = v; f.EnumSource = EnumStatic; return f }

// withEnumFrom 标「枚举来自模型事实」。
func (f Field) withEnumFrom(src EnumSource) Field { f.EnumSource = src; return f }

// passthrough 标「平台只把该字段原样转发给模型提供方，不做校验」。
func (f Field) passthrough() Field { f.Passthrough = true; return f }

// withMembers 标「枚举 = 本篇文档的全部成员模型 ID」。
//
// 只用于 `model` 字段：同一篇文档覆盖多个模型时，用户必须知道能填哪些值
// （这正是「相同参数只因模型 ID 不同就拆文档」要解决的问题的另一半）。
// 取值由投影期注入（ProjectGroup），契约里不写死任何模型 ID。
func (f Field) withMembers() Field { f.EnumSource = EnumGroupMembers; return f }

// withReq 补条件必填的说明（ReqConditional 时必须给，测试守）。
func (f Field) withReq(s string) Field { f.RequiredNote = s; return f }

// withLim 补一条约束。
func (f Field) withLim(kind string, value float64, text string) Field {
	f.Constraints = append(f.Constraints, Constraint{Kind: kind, Value: value, Text: text})
	return f
}

// ret 构造返回字段（返回字段没有必填概念，统一 ReqOptional）。
func ret(name string, t Type, desc string) Field {
	return Field{Name: name, Type: t, Required: ReqOptional, Desc: desc, Tier: TierStandard}
}

// noSketch 把字段从响应骨架里排除（只进字段表）。
func (f Field) noSketch() Field { f.SketchSkip = true; return f }

// withExample 给返回字段挂一个真值（示例里优先于类型占位）。
func (f Field) withExample(v any) Field { f.Example = v; return f }

func retNote(name string, t Type, desc, note string) Field {
	return ret(name, t, desc).withNote(note)
}

// endpointDocs 是端点字段契约表。
var endpointDocs = mergeEndpointDocs(
	endpointDocsLLM,
	endpointDocsMediaFiles,
	endpointDocsTasks,
	endpointDocsMeta,
)

// EndpointDocOf 取端点字段契约；未登记返回 false。
//
// 未登记是**编程错误**（新增 Kind 忘了写契约），由 TestEveryKindHasFieldDoc 拦。
// 这里返回 false 而不是零值，是为了让调用方能显式决定降级方式。
func EndpointDocOf(k Kind) (EndpointDoc, bool) {
	d, ok := endpointDocs[k]
	return d, ok
}

// MustEndpointDoc 取端点字段契约，缺则 panic（只用于渲染与测试）。
func MustEndpointDoc(k Kind) EndpointDoc {
	d, ok := endpointDocs[k]
	if !ok {
		panic("apidoc: 端点 " + string(k) + " 缺少字段契约")
	}
	return d
}

// mergeEndpointDocs 把按协议域拆分的字段契约表合并为唯一索引。
//
// 重复 Kind 不在 init panic：未登记/重复登记由 TestEveryKindHasFieldDoc 与
// TestNoDuplicateEndpointDocs 抓（与 apicontract/rule.go 的处理保持一致）。
func mergeEndpointDocs(groups ...map[Kind]EndpointDoc) map[Kind]EndpointDoc {
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	out := make(map[Kind]EndpointDoc, total)
	for _, g := range groups {
		for k, v := range g {
			out[k] = v
		}
	}
	return out
}
