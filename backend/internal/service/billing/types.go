package billing

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/pkg/money"
)

// 计费流程错误。
var (
	// ErrInvalidAmount 表示入参金额非法（负数 / 超上限 / 缺失用户或 KEY）。
	ErrInvalidAmount = errors.New("billing: 金额非法")
	// ErrNegativeBalance 表示调账后余额将为负，拒绝写入。
	ErrNegativeBalance = errors.New("billing: 调账后余额不能为负")
	// ErrInsufficientQuota 表示余额或 KEY 限额不足（→ 402 insufficient_balance）。
	ErrInsufficientQuota = errors.New("billing: 余额或限额不足")
	// ErrKeyLimitBalanceCap 表示托管密钥顶额后自动提额仍达"余额硬顶"：
	// 提额目标 max(used+amount, floor) 已超过 max(用户余额, floor)，无额可提。
	// 与 ErrInsufficientQuota 必须分开——前者语义是"充值即可恢复"，
	// 下游据此给用户明确的行动指引；混在一起会把"KEY 上限"误报成"账户没钱"。
	ErrKeyLimitBalanceCap = errors.New("billing: 密钥消费上限已达账户余额上限")
	// ErrSessionClosed 表示会话已结算/释放，重复操作被拒绝。
	ErrSessionClosed = errors.New("billing: 计费会话已关闭")
	// ErrUsageGone 表示 usages 行已不存在（被归档清理）。
	//
	// 与 ErrSessionClosed 必须分开：前者是「查不到这条账」，后者是「账已了结」。
	// 合并成一句会让调用方在「记录被删」时按「已结算」处理 → 静默不记账，
	// 而这笔钱既没有被收、也没有留痕，对账时两个方向都查不出来。
	ErrUsageGone = errors.New("billing: 计费记录不存在")
	// ErrUserGone 表示用户记录物理不存在（连软删的壳都没了）。
	//
	// 注意：**用户软删不算**。软删的账号账要照平（补收照扣），
	// 用 tx.Unscoped() 就能读到；只有物理删除才会走到这里。
	ErrUserGone = errors.New("billing: 用户记录不存在")
	// ErrAlreadySettled 表示该笔已由别处结算（唯一流水已存在）。
	//
	// 用于迟到补收：撞 uq_transactions_usage_ref 说明另一次 LateSettle 抢先完成，
	// 本次不再动账。这不是错误路径，但必须能被调用方识别出来 ——
	// 当成普通失败处理会变成「每轮重试一个必败动作直到复查窗口结束」。
	ErrAlreadySettled = errors.New("billing: 该笔已结算")
	// ErrBalanceLimitExceeded 表示入账后余额将超出余额上限，拒绝写入。
	ErrBalanceLimitExceeded = errors.New("billing: 入账后超出余额上限")
	// ErrAmountTooLarge 表示金额越界（映射 400 amount_too_large）。
	ErrAmountTooLarge = money.ErrAmountTooLarge
)

// Service 是余额唯一写入口。
// 任何模块禁止直写 users.balance / api_keys.used，必须经本服务。
type Service struct {
	db *gorm.DB
}

// New 构造 billing 服务。
func New(db *gorm.DB) *Service { return &Service{db: db} }

// Session 是一次计费会话：Freeze → Settle/Release。
type Session struct {
	UsageID uint64 // 对应 usages 行（一 session 一终态行）
	UserID  uint64
	KeyID   uint64
	Frozen  int64 // 预扣额（微，0 = 免费模型直接放行）
	closed  bool
}

// FreezeInput 是开启计费会话的入参。
type FreezeInput struct {
	UserID    uint64
	KeyID     uint64
	Model     string
	Modality  string
	Group     string
	IP        string
	RequestID string
	IsStream  bool
	Snapshot  Snapshot
	Amount    int64 // 预扣额（微）；0 表示免费模型（跳过两级预扣，仅建 pending 行）
	// PromptEst/CompletionEst 是预扣时的估算 token（落 usages.est_*，供回收与误差分析使用）。
	// 注意：completion 为 max_tokens 最坏值，**不得**用于回收结算。
	PromptEst     int64
	CompletionEst int64
	// StartedAt 是**请求入口时刻**（handler 收到请求时），总耗时的起点。
	//
	// 为什么必须由调用方传入而不是在这里取 time.Now()：Freeze 发生在鉴权、读体、
	// 定价预检、选路预检之后，用它当起点会漏掉这些阶段。零值回落 now()。
	StartedAt time.Time
	// CallKind 标记记录来源（sync/async/plugin/precheck），空串按 sync 落库。
	CallKind string
	// Estimate 是**预扣时算出的计费维度**（档位/画幅/张数/参考素材/秒数）。
	//
	// 必须在冻结期就落库，理由是**回收期只有这一行可读**：`ReclaimSettle` 拿不到
	// 上游用量，只能按 usages 列重算。改造前这些列只在 Settle 写，pending 行全是 0，
	// 于是「冻结 15 张、实际交付 2 张」的会话被回收时按 imageCharge 的 `n=1` 保底
	// 收 1 张 —— 系统性少收，而且账单上看不出原因。
	//
	// 金额仍然只认 freeze 流水（frozenOf），这里只负责**维度**，不参与金额来源。
	Estimate Usage
	// IdemKey 是客户端声明的幂等键（`Idempotency-Key` 头）。空串 = 不启用。
	//
	// 只在**同步**链路上有意义：异步提交有 tasks 行与自己的幂等键（B4-2），
	// 两条链路各记各的，互不复用（一个 id 在两边撞车会让人误以为能互换）。
	IdemKey string
	// IdemScope 是幂等作用域（端点路径）。同一个 Key 在不同端点上互不影响：
	// 客户端给一批请求复用同一个键是常见写法，只按 Key 判重会误伤。
	IdemScope string
	// ProjectID 是调用归属的云端画布项目（ULID）。用于归属聚合与画布配额统计；
	// 空串 = 未归属（公开 /v1 请求不设置）。
	ProjectID string
	// ActorUserID 是画布操作者（成员）；0 = 非画布或历史请求。
	ActorUserID uint64
	// CanvasOperationID 是画布生成操作标识（任务 ID / 聊天操作号），用于配额按操作去重。
	CanvasOperationID string
}

// normalizeProjectID 把项目归属收敛为「合法 ULID 或空串」。
//
// 写入侧只有这一处判据：usages.project_id 是 varchar(26)，超长或含非法字符
// 直接丢弃，避免一次正常计费因为归属字段写成 DB 错误。它不是权限判据。
func normalizeProjectID(raw string) string {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 26 {
		return ""
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
			continue
		}
		return ""
	}
	return id
}

// ErrIdemReplay 表示「这个幂等键已经用过」，本次请求没有再次扣费。
//
// 它不是错误，而是**重复提交**：调用方超时重试时应该得到与首次一致的结论，
// 而不是被扣第二次钱。UsageID 指向首次那条记录。
type ErrIdemReplay struct {
	// UsageID 是首次请求的计费记录号（排障与对账用）。
	UsageID uint64
}

func (e *ErrIdemReplay) Error() string { return "billing: 幂等键重复，已存在计费记录" }

// SettleInput 是结算/释放的终态信息。
type SettleInput struct {
	StatusCode int
	ChannelID  uint64
	// ChannelKeyID 是实际出站的渠道密钥标识（HMAC 指纹）。只落库溯源，**不参与金额**。
	// 空串 = 不改（迟到补结/回收重算时拿不到当次 key，不能把已有归属抹掉）。
	ChannelKeyID      string
	AdapterID         string
	UpstreamRequestID string
	ErrorMsg          string
	// Cost 是上游自报成本（微，结算币种），仅落 usages.cost 参考，不参与 charge。
	Cost          int64
	RequestDigest string
	Usage         Usage
	// UsageSource 是本次结算的用量来源（upstream/mixed/estimated/none）。
	UsageSource string
	// Anomaly 是逗号分隔的口径异常标记。
	Anomaly string
	// UpstreamSpec 是上游实际交付的图像尺寸原文（拿不到留空，不猜）。
	// 只落库 + 与 ImageSpec 比对打 tier_mismatch，**不参与金额计算**。
	UpstreamSpec string
	// RawUsage 是上游 usage 原文（截断后落库，便于事后复核）。
	RawUsage string

	// ---- 调用记录详情：耗时拆分与分类 ----
	UpstreamMs   int
	Attempts     int
	FirstTokenMs int
	// CallKind 覆盖 Freeze 时写入的分类（空串 = 不改）。
	CallKind string
	// TaskID 非 0 时回填 usages.task_id（0 = 不改，避免把已有的绑定清空）。
	TaskID uint64
	// VideoSecondsSource 说明秒数来源：request / upstream / reclaimed。
	VideoSecondsSource string
	// FixedCharge 非 nil 时按调用方锁定的金额结算（画布统一任务内核在创建时已按快照
	// 精确报价，执行器只做无计费调用；结算不再从零用量反推，避免 per_clip 等口径算成 0）。
	FixedCharge *int64
}

// SettleResult 是结算的实收结果，供调用方展示（如 tasks.settled）。
//
// 为什么必须回传：调用方若自己再算一遍 charge，会与结算内部的两道降额
// （全局截顶 / 余额下限）不一致 —— 任务详情显示 500、调用记录显示 250，永久对不上。
type SettleResult struct {
	Charge    int64  // 实际入账额（截顶/拦截后）
	BeforeCap int64  // 两级降额之前应收
	CapReason string // global / frozen3x / zero_frozen / balance（逗号分隔，空 = 未降额）
	Frozen    int64  // 本次会话的冻结额
	Diff      int64  // charge − frozen（>0 补扣，<0 退还）
	Anomaly   string // 最终落库的异常标记
}

// rawUsageMaxLen 是 usages.raw_usage 的**业务**上限（列已是 text）。
//
// 4000 而不是无限：上游 usage 是给人复核的，正常 usage 对象远小于此；
// 超过 4000 只可能是上游把整段报文塞进了 usage 字段。
const rawUsageMaxLen = 4000

// 调用分类（落 usages.call_kind）。
const (
	CallKindSync     = "sync"
	CallKindAsync    = "async"
	CallKindPlugin   = "plugin"
	CallKindPrecheck = "precheck"
)

// UsageState 是按 usage_id 查到的账务现状（**只读视图**，W1 迟到成功的四态分支用）。
//
// 刻意不带 Frozen：冻结额的唯一真相源是从 freeze 流水反推（frozenOf）。
// 把 usages.frozen 也塞进来，调用方迟早会有一处直接读它，
// 于是同一笔钱有了两个来源 —— 而这一列在 Release 之后是历史值，不是当前值。
type UsageState struct {
	Status string
	Charge int64 // Status=settled 时的实际入账额
	UserID uint64
	KeyID  uint64
}

// anomalyMaxLen 是 usages.anomaly 的列宽。
//
// 255 而不是 128：标记种类已超 20 种，128 会在多标记叠加时截断掉尾部关键项
// （charge_capped 之类的常常排在后面），排障时"有值但看不出是什么"等于没有。
const anomalyMaxLen = 255

// CreditInput 是余额入账入参：充值 / 兑换 / 退款 / 邀请返利转入。
type CreditInput struct {
	UserID  uint64
	Amount  int64  // 正 = 入账（充值/兑换/邀请），负 = 扣减（退款）
	Type    string // recharge / redeem / refund / invite
	RefType string
	RefID   string
	Reason  string
	// Cap > 0 时校验入账后余额不超过该上限（只计 balance，不含 frozen）。
	Cap int64
	// AllowNegative 允许这一笔把余额扣成负数（= 记欠款）。
	//
	// 只给「渠道已退款、本地补扣额度」（upstream_only）用：那笔钱确实已经原路
	// 退给用户了，本地额度必须扣回，即使用户已经把它消费掉。
	// 普通退款**绝不能**开这个口子 —— 已消费额度不支持退款（见 refund.go 注释）。
	AllowNegative bool
}
