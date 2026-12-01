//go:build windows

package upgrader

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// createNoWindow 让子进程不弹控制台窗口。
//
// 不加它，更新完成后会凭空出现一个黑窗口 —— 用户会以为更新把终端搞坏了。
const createNoWindow = 0x08000000

// sysProcAttr 让后端在新进程里安静地跑（无窗口、无控制台继承）。
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// terminate 结束指定的那一个进程（**不**连带子孙）。
//
// 为什么不能带 /T：dev 的执行器是**后端拉起的子进程**，杀后端进程树会把自己
// 一起杀掉 —— 症状是"更新到一半执行器消失"，而且看不出是谁干的。
// 不带 /T 的代价是 dev.ps1 拉起的 vite 不会被连带停掉，那本来也不该停。
//
// 为什么直接 /F：后端是控制台程序，不处理 WM_CLOSE，`taskkill`（不带 /F）
// 会等 30 秒超时再失败。dev 环境丢一次 calllog flush 是可接受的。
func terminate(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("无效的进程号 %d", pid)
	}
	if pid == os.Getpid() {
		return fmt.Errorf("拒绝停止自己（pid=%d）", pid)
	}
	cmd := exec.Command("taskkill", "/F", "/PID", strconv.Itoa(pid))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_ = cmd.Run() // 失败可能是"进程本来就不在了"，以存活检测为准
	if processAlive(pid) {
		return fmt.Errorf("无法结束进程 %d：%s", pid, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// processAlive 用 OpenProcess 判断进程是否还活着（不依赖本地化的报错文案）。
func processAlive(pid int) bool {
	const processQueryLimitedInformation = 0x1000
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	_ = syscall.CloseHandle(h)
	return true
}

// findPIDByAddr 按监听地址反查 pid（netstat -ano）。
//
// 只在手动 `--once` 且没有注入 pid 时用到：正常路径由父进程注入 LD_BACKEND_PID。
func findPIDByAddr(addr string) int {
	_, port, ok := strings.Cut(addr, ":")
	if !ok || port == "" {
		return 0
	}
	out, err := exec.Command("netstat", "-ano", "-p", "TCP").Output()
	if err != nil {
		return 0
	}
	suffix := ":" + port
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 || !strings.EqualFold(fields[3], "LISTENING") {
			continue
		}
		// 本地地址列：0.0.0.0:8080 / [::]:8080 / 127.0.0.1:8080
		// 按 ":<port>" 后缀匹配，避免把 18080 当成 8080。
		if !strings.HasSuffix(fields[1], suffix) {
			continue
		}
		if pid, err := strconv.Atoi(fields[4]); err == nil {
			return pid
		}
	}
	return 0
}
