// Package task 是异步任务状态推进的唯一入口（v2.0 §4.7）：
// 提交（白名单 → 计价 → 冻结 → 落库 queued → 上游提交 → CAS running）、
// CAS 状态推进、成功结算、失败/超时/取消的全额释放（E3 异步退款）。
package task

import (
	"errors"
	"time"

	"lingdong-api/internal/pkg/taskstate"
	"lingdong-api/internal/service/taskview"
)

// 任务状态机（v2.0 §4.7.1）：queued → running → succeeded | failed | expired | canceled。
//
// 词表只有一份（pkg/taskstate）；这里保留导出名，本包与测试的调用点不用改。
const (
	StatusQueued    = taskstate.Queued
	StatusRunning   = taskstate.Running
	StatusSucceeded = taskstate.Succeeded
	StatusFailed    = taskstate.Failed
	StatusExpired   = taskstate.Expired
	StatusCanceled  = taskstate.Canceled
)

// advanceFrom 是 CAS 允许推进的起始状态（终态不可回退，迟到结果被拒）。
var advanceFrom = []string{StatusQueued, StatusRunning}

// lateFrom 是「迟到成功」允许推进的起始状态（终态复查窗口）。
//
// 与 advanceFrom **不相交**是整条复查链路幂等性的结构性保证：
// 同一个 `UPDATE ... WHERE status IN (from)` 永远只可能在一条路径上命中，
// 不需要额外的锁来防「正常收尾」与「迟到复查」同时推进同一条任务
// （Redis 不可用时 lockSucceed 会放行，那时就只剩这层保证在兜底）。
//
// 改这个变量必须同时跑 TestLateFromDisjointAdvanceFrom。
// canceled 也必须在里面：取消与提交存在竞态窗口 —— Cancel 读到 queued 且无单号，
// CAS 成功并全额退款，而提交线程刚刚把 upstream_task_id 写进去（它随后的
// queued→running CAS 会失败，走 cancel_race 分支只留痕）。上游可能真的在跑，
// 此时只有复查能把产物捞回来并补收；不进 lateFrom 就永远没有候选。
var lateFrom = []string{StatusExpired, StatusFailed, StatusCanceled}

// IsTerminal 判断是否已是终态（终态任务不再推进、不再轮询，completed_at 才算有意义）。
// IsTerminal 判断任务是否已到终态（不再推进）。
//
// 判据只有 taskview.IsTerminal 一处：调用记录详情（logs 包）也要判断同一个问题，
// 两处各写一份 switch，新增一个终态就会漏掉一边。
func IsTerminal(status string) bool {
	return taskview.IsTerminal(status)
}

// 任务类别（§4.7.3：kind=video 常规；kind=timeout 为轮询网络失败超限）。
const (
	KindVideo   = "video"
	KindTimeout = "timeout"
)

// TaskTimeout 是任务投递超时（提交时写 deadline_at）；S10 接入 system_config.task.timeout_s。
const TaskTimeout = time.Hour

// statusClientClosed 是用户取消的 http_status 语义值（门户调用记录口径）。
const statusClientClosed = 499

// 任务域错误（由控制器映射为对外错误码）。
var (
	ErrInvalidParam       = errors.New("task: 参数不合法")
	ErrReferenceInvalid   = errors.New("task: 素材链接不合法")
	ErrModelNotFound      = errors.New("task: 模型不存在或未启用")
	ErrModelNotAllowed    = errors.New("task: 模型不在 KEY 白名单")
	ErrModalityNotAllowed = errors.New("task: 模态不在 KEY 白名单")
	ErrNoChannel          = errors.New("task: 无可用渠道")
	// ErrAsyncUnsupported 表示「这个模型的渠道只做同步，接不了 async:true 的任务」。
	//
	// 必须与 ErrUpstreamSubmit(502) 分开：这不是服务故障，是调用方式与模型能力不匹配。
	// 以前它表现为一个 502「渠道配置错误」——用户以为是平台挂了，运维去查渠道，
	// 而真实答案在请求体里（去掉 async 就能用）。
	ErrAsyncUnsupported = errors.New("task: 该模型的渠道不支持异步任务")
	// ErrSyncUnsupported 表示「这个模型的渠道接不了同步端点」（画布图片走同步执行）。
	//
	// 与 ErrAsyncUnsupported 对称：同步/异步是两类互斥的渠道能力，
	// 预检必须按实际执行方式判定，不能拿异步能力去拦同步调用。
	ErrSyncUnsupported = errors.New("task: 该模型的渠道不支持同步调用")
	ErrUpstreamSubmit  = errors.New("task: 上游提交失败")
	// ErrRateLimited 表示候选渠道全部被限流（一次上游都没打出去）。
	// 与 ErrUpstreamSubmit 必须分开：前者对外 429（等几秒再来），后者 5xx（报障）。
	ErrRateLimited   = errors.New("task: 渠道限流")
	ErrNotCancelable = errors.New("task: 任务不可取消")
	ErrNotRetryable  = errors.New("task: 任务不可重试")
	ErrNotFound      = errors.New("task: 任务不存在")
	ErrContentGone   = errors.New("task: 产物不可用")
	// ErrNotTerminal 表示任务还在 queued/running，不允许物理删除（B7）。
	ErrNotTerminal = errors.New("task: 任务尚未终结，不可物理删除")
	// ErrArtifactPurgeFailed 表示产物对象删不掉，任务行已保留待下轮重试（B7）。
	ErrArtifactPurgeFailed = errors.New("task: 任务产物删除失败，请稍后重试")
	// ErrArtifactsLost 表示上游声称成功、但一个产物都没转存到本地。
	//
	// 与普通失败分开：此时上游**已经出图并计费**，判失败退款就是纯亏。
	// 迟到复查路径据此「不判成功、不扣款、按退避再试」——
	// 很多情况下只是上游签名链接暂时不可达，几分钟后就正常了。
	ErrArtifactsLost = errors.New("task: 上游产物全部转存失败")
	// ErrArtifactsRetryable 表示产物交付遇到网络/存储瞬时故障，任务保持运行等待下一轮重试。
	ErrArtifactsRetryable = errors.New("task: 产物转存暂不可用，等待重试")
)
