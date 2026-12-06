// Package contractderive 把“管理员配置的能力规则”机械编译成公开契约。
//
// 职责边界：
//   - SuggestRules：首次预填建议（来自模板/规格/价格），可被管理员修改；
//   - Compile：规则 → contract.Payload（纯机械投影）；
//   - 不按渠道裁剪规则、不覆盖管理员保存的值。
package contractderive

// RequestField 是规格声明的“调用方可额外传”的字段（只留编译需要的事实）。
type RequestField struct {
	Name     string
	Type     string
	Enum     []string
	Required bool
	Default  any
	Desc     string
}

// BindingFacts 是单个启用绑定的端点/能力事实（只用于建议与字段清单）。
type BindingFacts struct {
	ChannelID      uint64
	AdapterID      string
	Caps           []string
	Endpoints      []string
	AsyncEndpoints []string
	RequestFields  []RequestField
}
