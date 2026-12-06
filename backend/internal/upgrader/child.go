package upgrader

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/pkg/logger"
)

// 本文件是「本地进程生命周期」的唯一实现：停后端、等端口、拉起来。
//
// 为什么必须由执行器自己做，而不是复用 scripts/dev.ps1：更新时**后端会被杀掉**，
// 一个跑在后端进程树里的脚本会跟着死；而 dev.ps1 是"人在终端里跑"的交互式工具，
// 它的生命周期由人决定。执行器是唯一能在"后端已死"的窗口里继续干活的进程。

// stopBackend 停掉后端进程（连同它拉起的子进程）。
//
// 先停再改名，顺序不能反：Windows 上"正在运行的 exe"不能写入但**可以改名**，
// 所以理论上可以先改名；但那样一来后端还在往旧 exe 的日志里写、还在占用端口，
// 新版本会因为端口被占而启动失败，表现为"更新成功但服务没起来"。
func stopBackend(pid int) error {
	if pid <= 0 {
		return errNoPID
	}
	logger.L().Info("停止后端进程", zap.Int("pid", pid))
	return terminate(pid)
}

// waitPortFree 等到端口不再被监听。
//
// 判据是"连不上"而不是"进程列表里没有它"：进程可能已经退出但 socket 还在
// TIME_WAIT（Windows 上是 SO_EXCLUSIVEADDRUSE 的报错），也可能有僵尸子进程
// 继承了监听句柄。只有真的连不上，新进程才绑得上。
func waitPortFree(addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err != nil {
			return nil // 连不上 = 没人监听
		}
		_ = conn.Close()
		if time.Now().After(deadline) {
			return failSwitch("", fmt.Sprintf("端口 %s 在 %s 内没有释放", addr, timeout), nil)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// spawnBackend 用指定的二进制拉起后端，返回子进程 pid。
//
// 环境变量必须**显式补齐**敏感键：主进程在 conf.Load 之后已经把它们从自己的
// environ 里删掉了（防插件/同 UID 进程读取）。不补的话，新后端会以"缺少
// DATABASE_URL"拒绝启动 —— 而那时更新已经切完了，只能算一次失败的回滚。
func spawnBackend(p *Params) (int, error) {
	exe := p.ExePath()
	if _, err := os.Stat(exe); err != nil {
		return 0, fmt.Errorf("找不到后端二进制 %s: %w", exe, err)
	}
	if err := os.MkdirAll(p.LogDir(), 0o755); err != nil {
		return 0, err
	}
	out, err := os.OpenFile(filepath.Join(p.LogDir(), "backend.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	defer func() { _ = out.Close() }()
	errf, err := os.OpenFile(filepath.Join(p.LogDir(), "backend.err.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	defer func() { _ = errf.Close() }()

	cmd := exec.Command(exe)
	cmd.Dir = p.BackendDir
	cmd.Stdout = out
	cmd.Stderr = errf
	cmd.Env = append(os.Environ(), p.Env...)
	cmd.SysProcAttr = sysProcAttr()
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("启动后端失败: %w", err)
	}
	logger.L().Info("后端已启动", zap.Int("pid", cmd.Process.Pid), zap.String("exe", exe))
	// 不 Wait：执行器不是后端的父进程守护者（它马上要退出让新版接管）。
	// 子进程退出后由 OS 回收，pid 记在 .dev/pids 里供人工排障。
	return cmd.Process.Pid, nil
}

// writePID 把 pid 落到 `.dev/pids/backend.pid`（与 scripts/dev.ps1 同一约定）。
//
// 这个文件不参与决策，只为人服务：出问题时第一句话是"后端 pid 是多少"。
func writePID(p *Params, pid int) {
	dir := filepath.Join(p.DevDir, "pids")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(dir, "backend.pid"), []byte(strconv.Itoa(pid)), 0o644)
}

// healthAddr 从健康检查地址里取出 host:port（停进程、等端口都用它）。
func healthAddr(p *Params) string {
	u, err := url.Parse(p.HealthURL)
	if err != nil || u.Host == "" {
		return "127.0.0.1:8080"
	}
	return u.Host
}

// backendPID 确定"要停哪一个进程"。
//
// 优先用父进程注入的 pid（唯一可靠来源）；没有时按监听端口反查 —— 手动
// `updater --once` 就没有注入值，而"按名字找进程"在有多个实例时是错的。
func backendPID(p *Params) int {
	if p.BackendPID > 0 {
		return p.BackendPID
	}
	addr := healthAddr(p)
	pid := findPIDByAddr(addr)
	if pid > 0 {
		logger.L().Info("按端口反查到后端进程", zap.String("addr", addr), zap.Int("pid", pid))
	}
	return pid
}
