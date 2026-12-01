package model

// UsableBindingClause 是「绑定可路由」的唯一 SQL 谓词。
//
// 约定表别名：调用方必须把 model_bindings 别名为 b、channels 别名为 c，
// 且已 JOIN channels AS c ON c.id = b.channel_id（JOIN 本身不带 status 条件，
// 因为绑定列表的 Total 必须包含停用渠道上的绑定）。谓词含四个条件：
// 绑定启用 ∩ 渠道启用 ∩ 绑定未软删 ∩ 渠道未软删。
//
// 放在 model 包而不是 service/modelcfg：pricing 与 modelcfg 之间存在间接导入环
// （modelcfg → relay → pricing），谓词必须下沉到所有调用方共同依赖的最底层。
// 历史上这四条件散落在 controller 三处、pricing 一处、modelcfg 一处，
// 每次改语义都要找齐五处；现在所有调用方都引用这一份。
const UsableBindingClause = "b.enabled AND c.status = ? AND b.deleted_at IS NULL AND c.deleted_at IS NULL"

// UsableBindingStatus 是 UsableBindingClause 里唯一占位符的参数。
func UsableBindingStatus() int16 { return ChannelStatusEnabled }
