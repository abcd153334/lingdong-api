//go:build !windows

package upgrader

import (
	"errors"
	"os/exec"
	"syscall"
)

// commandSysProcAttr 把命令放进独立进程组，才能按组一次性结束整棵树。
func commandSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// killTree 结束整个进程组（负 pid）。
//
// 只杀父进程会留下 go 派生的 compile/link、bash 派生的 docker/git ——
// 它们继续占用文件与端口，下一次构建会以"产物被占用/编译卡住"的形式失败。
func killTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil // 进程组已经退出
	}
	return err
}
