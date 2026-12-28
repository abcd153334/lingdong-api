// Package channel 是渠道配置的读写与健康度单一入口（step-04 / v2.0 §4.2.4 / §4.6）。
// 密钥池以 Fernet 密文落 channels.keys（与 api_keys 的 AES-GCM 不混用，§4.14.1）；
// 连通测试通过 relay 适配器注册表执行，并把结果写入 channels.health 快照。
package channel

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"lingdong-api/internal/model"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/channelhealth"
)

// 渠道状态枚举（G23 冻结，引用 model 唯一真相源）：1 启用 / 2 手动禁用 / 3 自动禁用。
const (
	StatusEnabled  = model.ChannelStatusEnabled
	StatusDisabled = model.ChannelStatusDisabled
)

// 多密钥调度模式（对齐 mock-data.js L172-L178：polling / random）。
const (
	ModePolling = "polling"
	ModeRandom  = "random"
)

// adapterIDPattern 允许两种形态：内置无前缀（openai）、规格（spec:<slug>）。
// `builtin:` 前缀从未有注册项匹配，历史数据已随插件清理迁走，故不再接受。
var adapterIDPattern = regexp.MustCompile(`^(?:[a-z][a-z0-9_-]*|spec:[a-z][a-z0-9-]{1,31})$`)

var (
	ErrNotFound  = errors.New("channel: 渠道不存在")
	ErrNoAdapter = errors.New("channel: 适配器不可用")
	// ErrNameExists 渠道名重复（数据库层无唯一约束，应用层兜住）。
	ErrNameExists = errors.New("channel: 渠道名已存在")
	// ErrConflict 乐观锁冲突（期间被他人修改）。
	ErrConflict = errors.New("channel: 该渠道已被他人修改，请刷新后重试")
	// ErrIconInvalid 图标 token 不合法（controller 映射成 icon_invalid）。
	ErrIconInvalid = errors.New("channel: 图标不合法")
)

// Health 是 channels.health JSONB 快照。
type Health struct {
	FailRate     float64    `json:"fail_rate"`
	SuccessCount int        `json:"success_count"`
	FailCount    int        `json:"fail_count"`
	LastTestAt   *time.Time `json:"last_test_at,omitempty"`
	LastError    string     `json:"last_error,omitempty"`
}

// 说明：Health（channels.health）记录的是**连通测试**的累计成功/失败，
// 熔断判定用的是 Redis 滑窗里的**真实流量**样本（channelhealth.Window），两者不同源，
// 因此 Item 同时携带 health 与 window，UI 必须分开表述（P2-22）。

// BoundModel 是渠道绑定视图项（派生自 model_bindings，编辑入口唯一在模型管理）。
type BoundModel struct {
	Model string `json:"model"`
	// IconURL 是模型**生效**图标的地址（自有 → 供应商回落）。
	// 绑定行只显示模型名时，一个渠道挂十几个模型全靠读字符串区分 —— 图标是这里
	// 唯一能一眼扫完的信息，所以它必须与模型表格里那张图完全一致。
	IconURL string `json:"icon_url"`
	Alias   string `json:"alias"`
	Weight  int    `json:"weight"`
	// Enabled 是**绑定自己的**启停，与渠道启停是两件事。
	//
	// 必须下发：删除渠道的拦截判据是「任意绑定（含停用）」，而这里若只给启用绑定，
	// 运营会看到「0 个模型」却删不掉（后端 409），且左栏的「N 个模型」与右栏
	// （含停用）对不上。前端按它显示「启用数/总数」。
	Enabled bool `json:"enabled"`
}

// DeleteResult 是删除渠道的级联结果（供管理台提示与审计）。
type DeleteResult struct {
	UnboundModels  int      `json:"unbound_models"`
	DisabledModels []string `json:"disabled_models"`
}

// Item 是渠道对外视图（不含密钥明文）。
type Item struct {
	ID   uint64 `json:"id"`
	Name string `json:"name"`
	// Icon 是图标 token（"" | builtin:<key> | upload:<ulid>）：**编辑回填**用，
	// 表单要把它原样提交回来，所以这里必须保留令牌而不是地址。
	Icon string `json:"icon"`
	// IconURL 是同一个图标的可渲染地址（空 = 首字占位）。
	// 列表、抽屉、绑定行都直接 `<img src>`，不再自己拼路径。
	IconURL   string `json:"icon_url"`
	AdapterID string `json:"adapter_id"`
	BaseURL   string `json:"base_url"`
	// Website 是渠道**自己配置**的上游官网（"" = 未配置，回落到适配器默认）。
	// 表单必须拿它回填：把派生值写回去等于把「继承」固化成「自定义」。
	Website string `json:"website"`
	// WebsiteURL 是可直接跳转的**有效**官网：自己配置的优先，否则适配器默认。
	// 与 icon / icon_url 同一形态：令牌给表单，地址给展示方，回落规则只在后端算一次。
	WebsiteURL string `json:"website_url"`
	// PresetGroup 是出厂预设标记（"builtin.duomiapi" 等；空 = 运营自建）。
	// 非空 = 内置渠道：官网由出厂预设固定，管理台不提供自定义入口。
	PresetGroup    string   `json:"preset_group"`
	MultiKeyMode   string   `json:"multi_key_mode"`
	Groups         []string `json:"groups"`
	Weight         int      `json:"weight"`
	Priority       int      `json:"priority"`
	RPMLimit       int      `json:"rpm_limit"`
	MaxConcurrency int      `json:"max_concurrency"`
	// Inflight / InflightLimit 是**本进程**当前的并发占用与信号量上限。
	//
	// 它是进程内信号量的快照，多副本部署时**只代表本机**：3 副本 × 20 的真实
	// 上限是 60 并发，拿这个数字当"全局已用"会让人按 20 去调却怎么都调不动；
	// 反过来「本机满了」也不等于「整条渠道满了」。前端文案必须写「本机」。
	Inflight      int      `json:"inflight"`
	InflightLimit int      `json:"inflight_limit"`
	Status        int      `json:"status"`
	AutoBan       bool     `json:"auto_ban"`
	BalanceCNY    *float64 `json:"balance_cny"`
	// KeyCount 是物理条数（含无法解密的条目）；KeyEnabledCount 是选路实际会用的条数。
	// 两个数并存不是冗余：前者回答"配了几把"，后者回答"现在能用几把"，
	// 只看前者时「5 把 key 全坏」看起来完全正常。
	KeyCount        int  `json:"key_count"`
	KeyEnabledCount int  `json:"key_enabled_count"`
	SwitchKeyRetry  bool `json:"switch_key_retry"`
	// Version 是乐观锁版本（密钥面板改完要带回来；没有它，CAS 永远成立）。
	Version int    `json:"version"`
	Health  Health `json:"health"`
	// AdapterConfig 不加 omitempty：零值必须是 {}（前端按必填处理，靠 {} 表示"未配置"）。
	AdapterConfig relay.AdapterConfig `json:"adapter_config"`
	// AdapterOptions 是适配器私有配置原文（nil = 未配置）。脏数据回 null，不带病下发给前端。
	AdapterOptions json.RawMessage `json:"adapter_options"`
	// Window 是熔断滑窗内的实时样本（仅当该渠道窗口内有流量时下发）
	Window      *channelhealth.Window `json:"window,omitempty"`
	BoundModels []BoundModel          `json:"bound_models"`
}

// Req 是创建/编辑渠道的入参（编辑时 Keys 为空表示不修改密钥池）。
type Req struct {
	Name string
	// Icon 为 nil 表示"本次不修改"（AI 的增量补丁不带它）；
	// 显式 `""` 表示清空（回到首字占位）。用 *string 才能区分这两件事。
	Icon      *string
	AdapterID string
	BaseURL   string
	// baseURLChanged 仅 service 内部使用：标记本次是否真的改了 Base URL。
	// 新校验（完整接口地址 / ?#）只对新建或变更生效，避免锁死历史脏数据。
	baseURLChanged bool
	// Website 为 nil 表示"本次不修改"；显式 `""` 表示清空（回到适配器默认官网）。
	// 与 Icon 同一种三态，否则「清空官网」永远保存不进去。
	Website        *string
	MultiKeyMode   string
	Groups         []string
	Weight         int
	Priority       int
	RPMLimit       int
	MaxConcurrency int
	AutoBan        bool
	// SwitchKeyRetry：失败时是否换同渠道另一把 key 重试（默认 false = 维持原行为）。
	SwitchKeyRetry bool
	Keys           []string
	// AdapterConfig 为 nil 表示"本次不修改"（旧调用方不带该字段时不能把已有配置清掉）；
	// 显式传 null/{} 才表示清空。
	AdapterConfig json.RawMessage
	// AdapterOptions 语义同上：nil = 不修改；显式 null/{} = 清空（回到适配器内置默认）。
	AdapterOptions json.RawMessage

	// allowEmptyKeys 只由 CreateFactoryTx 置位（出厂预设渠道恒无密钥）。
	//
	// 为什么需要这个例外：`validateWith` 的「新建至少 1 个密钥」是为了防止
	// "启用了却一把 key 都没有"的渠道；而出厂渠道**强制停用**，空密钥是设计事实
	// （写假密钥会让探活把它判成"密钥无效"）。这个开关不对外暴露，管理台/AI 都拿不到。
	allowEmptyKeys bool
}

// TestResult 是渠道连通测试结果。
type TestResult struct {
	OK        bool   `json:"ok"`
	Message   string `json:"message"`
	LatencyMS int64  `json:"latency_ms"`
	// Warning 用于「连通但不完整验证」：目前只有上游没有 /models 时出现。
	// OK 仍为 true，但前端必须把它与完整成功区分展示。
	Warning string `json:"warning,omitempty"`
	// KeyIndex 是**原始数组下标**（不是"可用池里的第几个"）：面板按它定位到具体一行。
	KeyIndex       int    `json:"key_index"`
	KeyCount       int    `json:"key_count"`
	KeyID          string `json:"key_id"`
	KeyAlias       string `json:"key_alias"`
	KeyFingerprint string `json:"key_fingerprint"`
}

// ListQuery 是渠道列表的查询条件（B3：分页 + 排序同时下推）。
//
// Page=0 表示「不分页」，返回全部匹配行（上限 allPageSize）。这是给下拉/计数类
// 消费方保留的兼容路径：`/admin/channels` 同时服务于渠道管理页（分页）与适配器页
// 的渠道计数（全量）。分页页面必须显式传 Page。
type ListQuery struct {
	// Ctx 仅用于读取熔断滑窗（Redis）；为空时用 Background。
	Ctx     context.Context
	Keyword string
	Status  int
	Page    int
	Size    int
	Sort    string
	Order   string // asc | desc
}

// 分页上限：单页最多 100 行（约定与其余分页接口一致），不分页路径最多 5000 行。
const (
	maxPageSize = 100
	allPageSize = 5000
)

// probeKeyTimeout 是熔断恢复探测的单次上游超时；ProbeRoundBudget 是一轮探测的总预算。
const (
	probeKeyTimeout  = 5 * time.Second
	ProbeRoundBudget = 2 * time.Minute
)
