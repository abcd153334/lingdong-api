//go:build !windows

package upgrader

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// terminateGrace 是 SIGTERM 之后等它自己退出的时间。
//
// 给 10s 而不是立刻 SIGKILL：Linux 侧的后端真的处理 SIGTERM（main.go 有 30s 的
// 优雅停机预算），秒杀会让在途请求全变成"客户端断开"。等 10s 后仍在的才 KILL。
const terminateGrace = 10 * time.Second

// sysProcAttr 让后端进新会话：**不受执行器所在终端 Ctrl+C 影响**。
//
// 反过来的后果很具体：执行器被打断时连带杀掉刚起的新后端，
// 用户看到的是"更新成功后服务又没了"。
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// terminate 先 TERM 后 KILL。
func terminate(pid int) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return nil // 已经不在，视为成功
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		return nil // 同上：ESRCH
	}
	deadline := time.Now().Add(terminateGrace)
	for time.Now().Before(deadline) {
		if proc.Signal(syscall.Signal(0)) != nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := proc.Signal(syscall.SIGKILL); err != nil {
		return nil
	}
	if proc.Signal(syscall.Signal(0)) == nil {
		return fmt.Errorf("进程 %d 在 SIGKILL 之后仍存活", pid)
	}
	return nil
}

// findPIDByAddr 按监听地址反查 pid。
//
// 生产侧不需要它（执行器不负责拉起后端，systemd 负责），本地也只在手动
// `--once` 且没注入 pid 时才走到。取不到就返回 0，让调用方给出
// "请显式传 --backend-pid" 的提示 —— 不发明第三套进程发现逻辑。
func findPIDByAddr(addr string) int {
	script := fmt.Sprintf(
		"lsof -nP -iTCP -sTCP:LISTEN 2>/dev/null | awk '$9 ~ /%s$/ {print $2; exit}'", addr)
	out, err := exec.Command("sh", "-c", script).Output()
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0
	}
	return pid
}
