//go:build windows

package upgrader

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"
)

// TestKillTreeStopsTimedOutCommand 守住"命令超时后进程真的被结束"。
//
// 历史缺陷：go build 超时只被 CommandContext 杀掉父进程，派生的 compile 进程
// 还在，下一次构建被残留进程拖住。这里用一条长命令验证 Cancel → killTree 生效，
// 并确认超时仍然映射为 context.DeadlineExceeded（失败码要靠它区分 build_timeout）。
func TestKillTreeStopsTimedOutCommand(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()

	cmd := exec.CommandContext(ctx, "cmd", "/c", "ping -n 30 127.0.0.1 >nul")
	cmd.SysProcAttr = commandSysProcAttr()
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动假命令失败: %v", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err == nil {
		t.Fatal("超时命令不应成功返回")
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("ctx.Err() = %v，期望 DeadlineExceeded（失败码依赖它）", ctx.Err())
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("命令 %d 在超时后仍存活：killTree 没有结束进程", pid)
}
