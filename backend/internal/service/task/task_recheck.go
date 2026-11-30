package task

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// ─── 终态复查窗口（W1） ───────────────────────────────────────────────────

const (
	// recheckWindowDefault 是复查窗口的默认长度。
	//
	// 6 小时不是拍脑袋：视频任务的上游排队高峰经常在 20 分钟以上，
	// 平台侧 deadline 是 1 小时；超时判失败后上游仍在跑的窗口通常再延 1~2 小时。
	// 给到 6 小时足以覆盖「最慢的那批」，同时把索引里的行数压在同一量级。
	recheckWindowDefault = 6 * time.Hour
	// recheckWindowMax 是硬上限。误配 1000h 会让候选集变成「所有历史失败任务」，
	// 第一次上线就是一次出站洪峰 —— 截断比报警更安全（截断是可见的，洪峰是不可见的）。
	recheckWindowMax = 72 * time.Hour
	// recheckFirstDelay 是进入终态后第一次复查的延迟。
	//
	// 不能是 0：上游在「我们判超时」的同一秒内几乎不可能刚好完成，
	// 立刻查一轮只会制造一次必然落空的出站。
	recheckFirstDelay = 2 * time.Minute
)

// recheckDelays 是复查退避序列，下标 = 已复查次数（tasks.recheck_count）。
//
// 2m → 5m → 5m → 15m → 15m → 30m → 30m → 之后固定 60m。
// 6h 窗口内约 12 次，而不是「每 5 分钟一次」的 72 次：
// 后者在上游集体超时时会把出站量翻倍，而这批任务**没有人在等**。
var recheckDelays = []time.Duration{
	2 * time.Minute, 5 * time.Minute, 5 * time.Minute,
	15 * time.Minute, 15 * time.Minute, 30 * time.Minute, 30 * time.Minute,
}

// recheckDelay 返回第 count 次复查之后应等待多久（超出序列固定 1 小时）。
func recheckDelay(count int) time.Duration {
	if count < 0 {
		count = 0
	}
	if count < len(recheckDelays) {
		return recheckDelays[count]
	}
	return time.Hour
}

// recheckWindow 读 LD_TASK_RECHECK_HOURS（单位小时，可带小数）。
//
// 非法值回落到默认值而不是 0：因为 0 表示「窗口为空」＝该功能静默关闭，
// 一次手滑的配置就会让资金找回能力悄无声息地消失，且没有任何报错。
func recheckWindow() time.Duration {
	raw := strings.TrimSpace(os.Getenv("LD_TASK_RECHECK_HOURS"))
	if raw == "" {
		return recheckWindowDefault
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 {
		logger.L().Warn("LD_TASK_RECHECK_HOURS 非法，按默认值处理",
			zap.String("value", raw), zap.Duration("fallback", recheckWindowDefault))
		return recheckWindowDefault
	}
	d := time.Duration(v * float64(time.Hour))
	if d > recheckWindowMax {
		logger.L().Warn("LD_TASK_RECHECK_HOURS 超过硬上限，已截断",
			zap.String("value", raw), zap.Duration("cap", recheckWindowMax))
		return recheckWindowMax
	}
	return d
}

// recheckFieldsOf 生成「开窗」字段（进入终态时随 CAS 一起写入）。
//
// 只在**有上游单号**时开窗：没单号就没有可复查的对象，
// 开窗只会让 idx_tasks_recheck 里多一批必然查不到东西的垃圾行，
// 而且它们要占满 6 小时的候选名额才自然消失。
//
// 为什么需要 ctx 回查一次库（方案原文只传 *model.Task）：调用方手里的视图可能过期。
// 典型场景是「提交线程刚写完 upstream_task_id，另一条路径拿着旧视图判了失败」，
// 此时内存里看是空串、库里其实有单号 —— 不开窗就等于判了死刑，迟到成功永不可达。
// 为了不在常见路径上产生 N+1，**只在内存值为空时**才回查（罕见分支）。
func recheckFieldsOf(ctx context.Context, t *model.Task) map[string]any {
	if t == nil {
		return nil
	}
	tid := strings.TrimSpace(t.UpstreamTaskID)
	if tid == "" && t.ID > 0 {
		var cur string
		if err := db.DB.WithContext(ctx).Model(&model.Task{}).
			Select("COALESCE(upstream_task_id, '')").Where("id = ?", t.ID).
			Scan(&cur).Error; err == nil {
			tid = strings.TrimSpace(cur)
		}
	}
	if tid == "" {
		return nil
	}
	now := time.Now()
	return map[string]any{
		"recheck_until": now.Add(recheckWindow()),
		"recheck_at":    now.Add(recheckFirstDelay),
		// 每次进入终态都是一次新的复查周期：计数归零，退避从头开始。
		// 不归零会让「重试后又失败」的任务直接从 60m 档起步，白丢一段窗口。
		"recheck_count": 0,
	}
}

// withRecheckWindow 把开窗字段合并进 CAS 的 extra（无单号时原样返回）。
func withRecheckWindow(ctx context.Context, t *model.Task, extra map[string]any) map[string]any {
	f := recheckFieldsOf(ctx, t)
	if f == nil {
		return extra
	}
	if extra == nil {
		extra = make(map[string]any, len(f))
	}
	for k, v := range f {
		extra[k] = v
	}
	return extra
}

// closeRecheckWindow 是「关窗」字段：置 NULL 后该行立即从 idx_tasks_recheck 上消失。
//
// 刻意**不动 recheck_count**：它是「这条任务被复查过几次」的观测值，
// 迟到成功最有价值的信息恰好是「查了 7 次才捞回来」。
// 清掉它，就只能从 `late_success_charged` 知道发生过，说不出过程有多曲折。
func closeRecheckWindow() map[string]any {
	return map[string]any{"recheck_until": nil, "recheck_at": nil}
}

// RecheckLease 是复查任务被领取后的租约时长。
//
// 领取 = 把 recheck_at 推到 now()+lease。进程崩溃或 leader 切换后，
// 这条任务在租约到期时自动重新变成候选，不需要额外的 locked_by 列或清理任务。
// 也正因为租约会自动过期，查上游超时不会让任务永久卡死。
const RecheckLease = 10 * time.Minute

// RecheckableStatuses 返回可复查的终态集合（供 worker 拼 SQL）。
//
// 返回**副本**：调用方改了它不能反过来影响 CAS 用的 lateFrom ——
// 那会让「迟到推进」与「正常推进」的起点重叠，幂等保证被静默破坏，
// 表现为偶发的「同一任务既被正常收尾又被迟到收尾」。
func RecheckableStatuses() []string {
	out := make([]string, len(lateFrom))
	copy(out, lateFrom)
	return out
}

// RecheckDelay 暴露退避序列（worker 需要它来决定下次复查时刻）。
func RecheckDelay(count int) time.Duration { return recheckDelay(count) }
