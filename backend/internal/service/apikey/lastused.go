package apikey

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// last_used_at 的唯一写管线：Authenticate 热路径 → touchKey（节流）→ 单行 UPDATE。

const (
	// touchInterval 是同一 KEY 两次 last_used_at 落库的最小间隔。
	// 热路径每请求都会路过这里，落库必须按 KEY 节流；5 分钟精度对
	// 展示语义绰绰有余，写放大 ≈ 活跃 KEY 数 × 12/h/副本。
	touchInterval = 5 * time.Minute
	// touchMaxEntries 是节流 map 的软上限，超过即顺带清理陈旧条目，
	// 防止海量低频 KEY 把进程内 map 撑大（条目 16B 级，8192 仅 128KB，纯防御）。
	touchMaxEntries = 8192
	// touchStale 是清理时保留条目的最大年龄。
	touchStale = time.Hour
	// sweepInterval 是两次陈旧条目清理之间的最小间隔。
	//
	// 没有它的话，map 一旦越过软上限，"每次 touch 都全量遍历"——活跃期就是
	// 每请求一次 O(8192)。条目只有 16B 级，5 分钟的膨胀完全可以忽略。
	sweepInterval = 5 * time.Minute
	// touchTimeout 是节流写的单条超时；超时只放弃本次，不影响请求结果。
	touchTimeout = 2 * time.Second
)

var (
	touchMu   sync.Mutex
	touchAt   = map[uint64]time.Time{}
	lastSweep time.Time
)

// touchKey 节流落库 last_used_at。
//
// 同步执行且不开 goroutine：单行主键 UPDATE 带 2s 超时，最坏拖慢请求 2s 一次
// （每 KEY 每 5 分钟至多一次）；异步则要为退出flush和并发上限各付一套复杂度。
// 错误只记日志：last_used_at 丢失最坏后果是"最近使用时间展示偏旧"，
// 不值得为它让请求失败。
//
// 历史注：本函数曾顺带给临期托管密钥续期（renewExpiredAt/markExpired），
// 托管密钥现在有显式 expired_at（默认 180 天），但续期仍只由轮换/重签触发，
// 不在 last_used 路径上静默续期。
func touchKey(k *model.APIKey, now time.Time) {
	touchMu.Lock()
	last, seen := touchAt[k.ID]
	if seen && now.Sub(last) < touchInterval {
		touchMu.Unlock()
		return
	}
	touchAt[k.ID] = now
	// 超限后**不是每次**都全量扫：那会让活跃期的每个请求都付一次 O(n)。
	if len(touchAt) > touchMaxEntries && now.Sub(lastSweep) > sweepInterval {
		for id, t := range touchAt {
			if now.Sub(t) > touchStale {
				delete(touchAt, id)
			}
		}
		lastSweep = now
	}
	touchMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), touchTimeout)
	defer cancel()
	if err := db.DB.WithContext(ctx).Model(&model.APIKey{}).
		Where("id = ?", k.ID).
		Update("last_used_at", now).Error; err != nil {
		logger.L().Debug("记录密钥最近使用失败（下次使用会重试）",
			zap.Uint64("key_id", k.ID), zap.Error(err))
		return
	}
	k.LastUsedAt = &now
}
