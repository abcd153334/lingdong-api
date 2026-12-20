package notify

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestChannels(t *testing.T) {
	if TaskMsgChannel("t1") != "canvas:notify:taskmsg:t1" {
		t.Fatalf("任务消息频道命名错误: %s", TaskMsgChannel("t1"))
	}
	if CallChannel("c1") != "canvas:notify:call:c1" {
		t.Fatalf("调用频道命名错误: %s", CallChannel("c1"))
	}
	if CallAnyChannel() != "canvas:notify:call:any" {
		t.Fatalf("任意调用频道命名错误: %s", CallAnyChannel())
	}
}

// TestWaitImmediateAndTimeout 守：条件一开始就满足时立即返回；未满足时按超时返回 DeadlineExceeded。
func TestWaitImmediateAndTimeout(t *testing.T) {
	started := time.Now()
	if err := Wait(context.Background(), "ch", time.Second, func() (bool, error) {
		return true, nil
	}); err != nil {
		t.Fatalf("条件已满足应立即返回，实际 %v", err)
	}
	if time.Since(started) > 200*time.Millisecond {
		t.Fatalf("立即满足不应等待: %v", time.Since(started))
	}

	calls := 0
	err := Wait(context.Background(), "ch", 60*time.Millisecond, func() (bool, error) {
		calls++
		return false, nil
	})
	if !IsTimeout(err) {
		t.Fatalf("超时应返回 DeadlineExceeded，实际 %v", err)
	}
	if calls < 1 {
		t.Fatalf("check 至少应执行一次")
	}

	boom := errors.New("boom")
	if err := Wait(context.Background(), "ch", time.Second, func() (bool, error) {
		return false, boom
	}); !errors.Is(err, boom) {
		t.Fatalf("check 报错应原样返回，实际 %v", err)
	}
	if IsTimeout(nil) || !IsTimeout(fmt.Errorf("wrap: %w", context.DeadlineExceeded)) {
		t.Fatal("IsTimeout 判定错误")
	}
}
