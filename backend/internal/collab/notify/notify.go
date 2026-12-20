// Package notify 是 worker/后端内部的通知总线：优先 Redis Pub/Sub，Redis 不可用时由调用方退化为退避查询。
package notify

import (
	"context"
	"errors"
	"time"

	"lingdong-api/internal/db"
)

const (
	prefixTaskMsg = "canvas:notify:taskmsg:"
	prefixTaskAny = "canvas:notify:task:any"
	prefixCall    = "canvas:notify:call:"
	prefixCallAny = "canvas:notify:call:any"
)

func TaskMsgChannel(taskID string) string { return prefixTaskMsg + taskID }
func TaskAnyChannel() string              { return prefixTaskAny }
func CallChannel(callID string) string    { return prefixCall + callID }
func CallAnyChannel() string              { return prefixCallAny }

// Publish 尽力广播通知；Redis 不可用时静默跳过（调用方有查询兜底）。
func Publish(ctx context.Context, channel, payload string) {
	rdb := db.RDB
	if rdb == nil || !db.RedisReady() || channel == "" {
		return
	}
	pctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_ = rdb.Publish(pctx, channel, payload).Err()
}

// Wait 在 channel 上等待通知或超时；check 返回 true 表示条件已满足（由调用方在开始时/收到通知后执行）。
// 返回 context.DeadlineExceeded 表示等待超时；Redis 不可用时退化为 500ms 间隔查询（仍有上限）。
func Wait(ctx context.Context, channel string, timeout time.Duration, check func() (bool, error)) error {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	rdb := db.RDB
	if rdb == nil || !db.RedisReady() || channel == "" {
		return pollWait(wctx, check)
	}
	sub := rdb.Subscribe(wctx, channel)
	defer func() { _ = sub.Close() }()
	if _, err := sub.Receive(wctx); err != nil {
		return pollWait(wctx, check)
	}
	// 先订阅再检查，避免检查与订阅之间发布的消息丢失。
	if done, err := check(); err != nil || done {
		return err
	}
	ch := sub.Channel()
	for {
		select {
		case <-wctx.Done():
			return wctx.Err()
		case _, ok := <-ch:
			if !ok {
				return pollWait(wctx, check)
			}
			if done, err := check(); err != nil || done {
				return err
			}
		}
	}
}

func pollWait(ctx context.Context, check func() (bool, error)) error {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	if done, err := check(); err != nil || done {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if done, err := check(); err != nil || done {
				return err
			}
		}
	}
}

// IsTimeout 判断是否等待超时（供 handler 返回空结果）。
func IsTimeout(err error) bool {
	return errors.Is(err, context.DeadlineExceeded)
}
