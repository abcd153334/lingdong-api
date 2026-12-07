//go:build windows

package upgrader

import (
	"os/exec"
	"strconv"
	"syscall"
)

// commandSysProcAttr 让外部命令（go/git/bash/docker）不弹控制台窗口。
//
// 与 sysProcAttr() 分开：那个是"拉起后端进程"用的（隐藏 + 无控制台继承），
// 这里是"跑一条命令"用的，两者语义不同，混用会让其中一条路径出现意外行为。
func commandSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// killTree 结束整棵进程树。
//
// 只杀父进程会留下 go 派生的 compile/link、bash 派生的 docker/git ——
// 它们继续占用文件与端口，下一次构建会以"产物被占用/编译卡住"的形式失败。
// taskkill 失败通常意味着进程已经退出，退回 Process.Kill 兜底即可。
func killTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run(); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}
