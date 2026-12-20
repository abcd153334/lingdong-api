package realtime

import (
	"context"
	"time"

	"lingdong-api/internal/db"
)

// FrameBus 是跨实例实时帧广播抽象。
//
// 单实例/未配置 Redis 时 HubOptions.Bus 可为 nil，行为退化为本地广播；
// 多实例（共享 Redis）由 DefaultHub 注入 redisFrameBus，把实时帧与撤销指令
// 同步到所有实例，避免 outbox 只被认领实例的本地连接收到。
type FrameBus interface {
	Publish(ctx context.Context, payload []byte) error
	Subscribe(ctx context.Context, handler func([]byte))
}

const frameBusChannel = "ld:collab:frames"

type redisFrameBus struct{}

func newRedisFrameBus() FrameBus { return &redisFrameBus{} }

func (b *redisFrameBus) Publish(ctx context.Context, payload []byte) error {
	if !db.RedisReady() || db.RDB == nil {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	return db.RDB.Publish(pctx, frameBusChannel, payload).Err()
}

// Subscribe 订阅广播频道；断线后自动重连，上下文取消即退出。
func (b *redisFrameBus) Subscribe(ctx context.Context, handler func([]byte)) {
	for {
		if ctx.Err() != nil {
			return
		}
		if !db.RedisReady() || db.RDB == nil {
			if !sleepCtx(ctx, 3*time.Second) {
				return
			}
			continue
		}
		sub := db.RDB.Subscribe(ctx, frameBusChannel)
		if _, err := sub.Receive(ctx); err != nil {
			_ = sub.Close()
			if !sleepCtx(ctx, 3*time.Second) {
				return
			}
			continue
		}
		ch := sub.Channel()
		closed := false
		for !closed {
			select {
			case <-ctx.Done():
				_ = sub.Close()
				return
			case msg, ok := <-ch:
				if !ok {
					closed = true
					break
				}
				handler([]byte(msg.Payload))
			}
		}
		_ = sub.Close()
		if !sleepCtx(ctx, time.Second) {
			return
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
