// Package order 实现套餐/自定义充值下单、订单状态流转、支付回调入账、主动查单、
// 人工退款与过期关单（v2.0 §4.8）。
//
// 口径（唯一）：到账金额 = 实付金额（分 → 微，整数乘 1e4）+ 赠送金额（微）。纯加法，
// 没有倍率、没有额度刻度。金额单位与换算只在 pkg/money 里，本包不做任何算术。
//
// 支付相关的三条硬约束（改代码前必须先读）：
//  1. **先落库、再调上游**。反过来的话，上游建单成功而本地写库失败，用户拿到二维码并付款后
//     本地没有订单，无法入账也无从对账。
//  2. **解析只用 PayChannelID**，PayChannel 只是展示快照。按名字解析会让「管理台改个名」
//     把在途订单的回调全部打死。
//  3. **入账只有一条路径**（settlePaid）：回调与主动查单共用，绝不各写一套。
package order

import (
	"errors"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/service/payment"
)

// pendingTTL 与 payment.PendingTTL 同源：前端倒计时、关单、查单窗口共用同一个值。
const pendingTTL = payment.PendingTTL

// querySettleWindow 是「过期后继续补查」的窗口：二维码 5 分钟有效，
// 但用户可能在最后一秒付款、回调几分钟后才到，过期即刻放弃会真丢单。
const querySettleWindow = 30 * time.Minute

// maxTopupCentHardCap 是单笔金额硬上限（10 万元）。
//
// 为什么需要：Create 的入参是 float64，`1e300` 这种值 `math.Round(x*100)` 仍然是有限 float，
// 但 `int64(...)` 会溢出成负数 —— 于是订单金额为负、额度为负，
// 而 `u.Quota+credit > cap` 的判断还会因为负数被绕过。
//
// 它是**唯一**的金额硬闸，判定点在 placeOrder（所有下单分支的汇聚点）。
// 「入账后超账户上限」是另一条闸（balance_limit，错误码 BalanceLimitExceeded），
// 两者判据不同、错误码也不同，不许在 Create 里再复制一份。
const maxTopupCentHardCap int64 = 10_000_000

// maxPayAttempts 是同一订单最多发起几次上游下单。
// 超过后只允许查单，不允许继续 Create：重复 Create 会在上游留下垃圾单。
const maxPayAttempts = 3

// Service 是订单域服务。
type Service struct{ db *gorm.DB }

// New 构造订单服务。
func New(gdb *gorm.DB) *Service { return &Service{db: gdb} }

// View 是订单对外视图（门户/管理台共用）。
type View struct {
	ID       uint64 `json:"id"`
	UserID   uint64 `json:"user_id"`
	Username string `json:"username,omitempty"`
	// AppID 是订单归属的应用（0 = 平台直连）。**不下发省略**：0 有业务含义，
	// 前端要据此显示「平台直连」，用 omitempty 会让"没有应用"和"字段没下发"混为一谈。
	AppID uint64 `json:"app_id"`
	// AppName 是应用的展示名（display_name 优先），由 controller 批量补齐；
	// 0/查不到时为空串，前端自行渲染「平台直连」或「—」。
	AppName    string `json:"app_name,omitempty"`
	OutTradeNo string `json:"out_trade_no"`
	TradeNo    string `json:"trade_no,omitempty"`
	// AmountCent 是订单金额（**分**，支付渠道最小单位）。
	AmountCent int64 `json:"amount_cent"`
	// Currency 是订单币种（下单时固化）。分与微都是「该币种」的最小单位。
	Currency string `json:"currency"`
	// Credited 是到账金额（**微**），下单时冻结，回调不重算。
	Credited     int64  `json:"credited"`
	Status       string `json:"status"`
	PayChannel   string `json:"pay_channel"`
	PayChannelID string `json:"pay_channel_id"`
	PayMethod    string `json:"pay_method"`
	// PayMethodLabel 是支付方式中文（微信支付/支付宝）。历史订单存的是中文原文、
	// 新订单存枚举 code，展示一律用它，前端不再自己维护映射表。
	PayMethodLabel string `json:"pay_method_label"`
	PayProtocol    string `json:"pay_protocol"`
	Subject        string `json:"subject,omitempty"`
	// PackageID 只在管理台补名时用（0 = 自定义金额/续付），前端不展示。
	PackageID uint64 `json:"-"`
	// PackageName 是**实时**套餐名（按 package_id 反查，含软删套餐）；下单当时的原文在 Subject 里冻结。
	// 两者都给：改名后管理台看新名，对账看 Subject 才不会错乱。
	PackageName string     `json:"package_name,omitempty"`
	PayError    string     `json:"pay_error,omitempty"`
	ExpireAt    *time.Time `json:"expire_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	PaidAt      *time.Time `json:"paid_at"`

	// 退款信息。RefundMode 区分「原路退回」与「仅回退余额」，
	// 前端据此决定文案，对账据此判断是否应有上游退款单号。
	RefundStatus     string `json:"refund_status,omitempty"`
	RefundMode       string `json:"refund_mode,omitempty"`
	RefundNo         string `json:"refund_no,omitempty"`
	RefundAmountCent int64  `json:"refund_amount_cent,omitempty"`
	// RefundCredited 是实际扣回的平台额度（微）。balance 模式下 refund_amount_cent=0
	// 而这里非 0 —— 前端必须据此区分「钱没退、只是扣了额度」。
	RefundCredited int64      `json:"refund_credited,omitempty"`
	RefundReason   string     `json:"refund_reason,omitempty"`
	RefundError    string     `json:"refund_error,omitempty"`
	RefundAt       *time.Time `json:"refund_at,omitempty"`
	RefundDoneAt   *time.Time `json:"refund_done_at,omitempty"`
}

// PackageView 是套餐的对外视图：基础额度 / 赠送额度 / 到账总额均服务端复算，前端不做算术。
type PackageView struct {
	ID   uint64 `json:"id"`
	Name string `json:"name"`
	// PriceCent 是售价（分）；Base / Bonus / Credited 单位是**微**，前端用 scale 格式化。
	PriceCent int64 `json:"price_cent"`
	Base      int64 `json:"base"`
	Bonus     int64 `json:"bonus"`
	Credited  int64 `json:"credited"`
	// Badge 是门户卡片角标（""=不渲染 DOM）。取值 recommend/hot/value，
	// 前端只做文案映射，不参与排序或过滤。
	Badge string `json:"badge"`
}

// ErrClientOrderNoTaken 表示 (user_id, app_id, client_order_no) 已被占用。
//
// 之所以要一个**专门**的哨兵而不是让调用方自己判 23505：唯一冲突可能来自
// out_trade_no（理论上不可能，那说明 ULID 撞了）或 client_order_no（并发重放，正常）。
// 只有后者可以被安全地"回查原单返回"，前者必须当作服务端故障暴露出来。
// 把判据收在服务层，调用方就不需要知道索引名或错误码。
var ErrClientOrderNoTaken = errors.New("order: 幂等号已被占用")

// CreateInput 是下单入参（套餐 / 自定义金额两条路径共用，PackageID 优先）。
//
// ChannelID + Method 取代了原来的 PayChannel 字符串：渠道改名不再影响历史订单，
// 也不会出现「名字里带 - 导致拆分错位」。
type CreateInput struct {
	UserID    uint64
	PackageID uint64
	// Amount 是自定义充值金额（**微**，已由 controller 用 money.Parse 从十进制字符串解析）。
	Amount    int64
	ChannelID string
	Method    string
	// AppID 是归属应用：0 = 平台直连（门户 / 会话票下单），>0 = 某接入应用代用户发起。
	//
	// 由调用方按**凭证**决定（托管密钥 -> 该应用；会话票 -> 0），不由请求体决定：
	// 让客户端自报 app_id 等于让它给自己贴归属，账单口径立刻失去意义。
	AppID uint64
	// ClientOrderNo 是客户端幂等号，"" = 不启用幂等。
	//
	// 它只解决"同一笔充值不要建两次"，**不**参与支付链路：落库后由
	// uq_orders_client_no_v2 兜并发，回查时按状态分流（见 UserCreateOrder）。
	ClientOrderNo string
}

// CreateResult 是下单结果。
//
// CashierURL 与 PayURL 是同一个值（移动端跳转地址），保留 CashierURL 是为了兼容既有前端字段；
// QRRef 是上游 url_qrcode 的**原值**（可能是图片地址，也可能是二维码内容），
// 真正可渲染的数据由 GET /portal/orders/:id/qrcode 提供（后端代理，避免防盗链与鉴权问题）。
type CreateResult struct {
	ID         uint64 `json:"id"`
	OutTradeNo string `json:"out_trade_no"`
	AmountCent int64  `json:"amount_cent"`
	// Status 是订单当前状态（pending/paid/expired/...）。
	//
	// 存在的理由只有一个：`POST /api/user/orders` 的**幂等重放**必须能回答
	// "上次那笔到底怎样了"。重放时如果只回支付链接，客户端无法区分
	// "还没付" 与 "已经付过了"，只能再去查一次单 —— 而它正是在"响应丢了"
	// 的情况下重放的，多一次往返就多一次丢包机会。
	Status string `json:"status"`
	// Currency 是订单币种：前端据此选符号（¥/$）。
	Currency       string `json:"currency"`
	Credited       int64  `json:"credited"`
	PayChannel     string `json:"pay_channel"`
	PayChannelID   string `json:"pay_channel_id"`
	PayMethod      string `json:"pay_method"`
	PayMethodLabel string `json:"pay_method_label"`
	PayProtocol    string `json:"pay_protocol"`
	CashierURL     string `json:"cashier_url"`
	PayURL         string `json:"pay_url"`
	QRRef          string `json:"qr_ref"`
	ExpiresIn      int    `json:"expires_in"`
	PayError       string `json:"pay_error,omitempty"`
	// PayRetryable 表示「订单 pending、尚无支付信息、且上游尝试次数未耗尽」。
	// 供用户端投影为布尔字段（不透出 pay_error 原文本）。
	PayRetryable bool `json:"pay_retryable,omitempty"`
}

// WalletConfig 是门户钱包页所需的配置快照（只读）。
type WalletConfig struct {
	CustomTopupEnabled bool `json:"custom_topup_enabled"`
	// MinTopup 是最低充值金额（**微**）。
	MinTopup int64 `json:"min_topup"`
	// BalanceLimit 是本次生效的余额上限（**微**，0 = 不限）。
	BalanceLimit int64 `json:"balance_limit"`
	// Scale 是「1 货币单位 = 多少微」，前端唯一需要的换算常量。
	Scale          int64   `json:"scale"`
	Currency       string  `json:"currency"`
	CurrencySymbol string  `json:"currency_symbol"`
	CNYPerUSD      float64 `json:"cny_per_usd"`
}

// ListFilter 是订单列表过滤条件（UserID=0 表示不过滤，管理台用）。
//
// PayChannelID 是新筛选口径；PayChannel 保留给旧前端按展示快照精确匹配。
// ClientOrderNoMaxLen 是客户端幂等号的最大长度，与 orders.client_order_no 的列宽一致。
//
// 必须在校验层先拒：超长值会被 PG 以 22001（value too long）拒绝，
// 那是个"看起来像服务端故障"的错误，最终映射成 500 —— 而它其实是参数问题。
const ClientOrderNoMaxLen = 64

type ListFilter struct {
	UserID uint64
	// AppID 非 0 时只返回该应用下的订单（托管密钥的隔离维度）。
	// 0 = 不按应用过滤（门户 / 会话票 / 自建 KEY）。
	AppID uint64
	// AppScoped 让「只看平台直连（app_id=0）」成为可表达的筛选。
	//
	// 为什么不能把上面的 AppID 语义改成「0 也过滤」：门户/会话票下单路径
	// 会把 AppID=0 传进来表达"不按应用过滤"（controller/order.go 的 appFilterOf），
	// 改语义会让它们突然只看平台直连，订单列表直接少一大半。
	// 因此保留 AppID 的旧语义，另加这个显式开关：AppScoped=true 时 AppID=0 也参与过滤。
	AppScoped    bool
	Status       string
	PayChannelID string
	PayChannel   string
	// ClientOrderNo 是**精确**匹配客户端幂等号（不是模糊/前缀）。
	//
	// 它的唯一用途是让接入方回答"我这次下单到底成没成"：客户端持有幂等号，
	// 网络超时后无法确认订单 id，只能按号反查。因此这里必须精确匹配，
	// 且不做"空串表示不过滤"以外的任何解释。
	ClientOrderNo string
	// OrderBy 是已经过白名单校验的 ORDER BY 片段（空 = 历史默认 `id DESC`）。
	//
	// 由 handler 用 pkg/sorting 解析后传入，service 不再看 `sort` 原文：
	// 列名映射与白名单属于对外契约，service 只认"能安全拼进 SQL 的片段"。
	OrderBy string
	Offset  int
	Limit   int
}

// placeInput 是套餐/自定义/续付共用的落单入参。
type placeInput struct {
	userID     uint64
	amountCent int64
	// credit 是到账金额（微），落库即快照。
	credit    int64
	subject   string
	channelID string
	method    string
	packageID uint64
	// appID / clientOrderNo 见 CreateInput 的同名说明。
	appID         uint64
	clientOrderNo string
}

// pendingOccupyWindow 是「在途未支付订单」占额的统计窗口。
//
// 取 2 小时而不是按 expire_at 精确判断：expire_at 允许为 NULL（手工插单兜底），
// 而关单 worker 每 5 分钟跑一次，正常 pending 的寿命远小于 2 小时；
// 超过 2 小时还挂着的单说明 worker 出问题了，不该让它永久占据用户的余额上限。
const pendingOccupyWindow = 2 * time.Hour

// TransactionView 是资金流水对外视图（含 balance_after 快照，保证跨页读一致）。
type TransactionView struct {
	ID           uint64    `json:"id"`
	Type         string    `json:"type"`
	Amount       int64     `json:"amount"`
	BalanceAfter int64     `json:"balance_after"`
	Reason       string    `json:"reason"`
	Model        string    `json:"model,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}
