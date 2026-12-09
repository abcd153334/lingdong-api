package upgrader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/pkg/logger"
)

// 命令超时分级。
//
// 为什么必须给 deadline：exec.CommandContext 只跟随进程 ctx，而进程 ctx 是
// "执行器活着的整段时间"。于是远端仓库半开连接、镜像仓库卡住会让单线程的
// 执行器**永久阻塞**，而心跳 goroutine 仍在刷 —— Sweep 永远判不了死，
// 前端 2 秒轮询没有终点。旧 shell 实现有 `timeout 180`，这条保护不能在重写时丢掉。
//
// 数值来源：`git fetch` 慢链路实测 <30s，120s 是 4 倍余量；`tag-release.sh`
// 拉不到镜像就本地构建，实测 3–8 分钟，900s 覆盖冷缓存 + QEMU；`backup.sh`
// 对大库 dump 可能超过 15 分钟，1200s 是安全上限；`upgrade.sh` 在自动更新路径
// 传 `--no-health`（健康由 Go 侧唯一等待），仍需覆盖短排空 + compose + 记账。
const (
	gitTimeout     = 120 * time.Second
	buildTimeout   = 900 * time.Second
	backupTimeout  = 1200 * time.Second
	upgradeTimeout = 900 * time.Second
	defaultTimeout = 300 * time.Second
)

// timeoutFor 决定一条命令的预算。
//
// 按"命令在干什么"分类而不是按名字一刀切：`git rev-parse` 是毫秒级的，
// 给它 120s 只会在真卡住时白等；而 `docker build` 与 `git status` 差三个数量级。
func (p *Params) timeoutFor(name string, args []string) time.Duration {
	switch name {
	case "git":
		for _, a := range args {
			if a == "fetch" || a == "push" || a == "clone" {
				return gitTimeout
			}
		}
	case "go":
		return buildTimeout
	case "bash":
		for _, a := range args {
			if strings.HasSuffix(a, "tag-release.sh") {
				return buildTimeout
			}
			if strings.HasSuffix(a, "backup.sh") {
				return backupTimeout
			}
			// 自动更新路径传 --no-health（健康由 Go 侧等），脚本内仍要做
			// 短排空 + compose + 记账；900s 与 switchTimeout 1200s 保持安全间距。
			if strings.HasSuffix(a, "upgrade.sh") {
				return upgradeTimeout
			}
		}
	}
	return defaultTimeout
}

// withTimeout 在调用方没有 deadline 时补一个；已有则尊重外层预算。
func (p *Params) withTimeout(ctx context.Context, name string, args []string) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, p.timeoutFor(name, args))
}

// run 执行命令，stdout/stderr **直接**进当前进程的输出。
//
// 为什么不做输出捕获后统一打印：编译输出动辄几千行，捕获到内存里再逐行打
// 会在内存里留一份完整的日志，也会把"实时看进度"变成"等它结束才有输出"。
// 执行器的输出本身就是日志（systemd journal / .dev/logs/updater.log）。
//
// DryRun 下只打印将执行的命令：用于在生产真机上先看一遍"它会做什么"。
func (p *Params) run(ctx context.Context, dir, name string, args ...string) error {
	if p.DryRun {
		logger.L().Info("DRY-RUN 将执行", zap.String("dir", dir), zap.String("cmd", formatCmd(name, args)))
		return nil
	}
	logger.L().Info("执行命令", zap.String("dir", dir), zap.String("cmd", formatCmd(name, args)))

	ctx, cmd, cancel := p.newCommand(ctx, name, args)
	defer cancel()
	if dir != "" {
		cmd.Dir = dir
	}
	// 输出仍然实时进日志，同时保留尾部用于失败诊断。
	// 没有这一步时，脚本 die 的那一句只进 journal，任务里只剩 "exit status 1"。
	tail := newTailBuffer(4 << 10)
	cmd.Stdout = io.MultiWriter(os.Stdout, tail)
	cmd.Stderr = io.MultiWriter(os.Stderr, tail)
	if err := cmd.Run(); err != nil {
		return wrapCmdErrTail(ctx, name, args, p.timeoutFor(name, args), err, tail.String())
	}
	return nil
}

// tailBuffer 保留最近 max 字节输出（并发安全，供 MultiWriter 使用）。
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newTailBuffer(max int) *tailBuffer { return &tailBuffer{max: max} }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		// 复制一份，避免长期持有被截断部分的大底层数组。
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// cmdError 是"外部命令失败"的结构化错误：人话 + 可落库的输出尾部。
//
// Error() 只给「脚本名 + 退出码」，不再塞完整 argv —— 完整命令行会占满
// 160 字的消息预算，把真正有用的错误挤出界面。
type cmdError struct {
	Name string
	Err  error
	Tail string
}

func (e *cmdError) Error() string {
	if e.Err == nil {
		return e.Name + " 失败"
	}
	return fmt.Sprintf("%s 失败: %v", e.Name, e.Err)
}

func (e *cmdError) Unwrap() error { return e.Err }

// displayName 把 `bash /path/upgrade.sh ...` 收敛成 `upgrade.sh`。
func displayName(name string, args []string) string {
	if name == "bash" && len(args) > 0 && args[0] != "" {
		return filepath.Base(args[0])
	}
	return name
}

// newCommand 构造一条带命令预算、且超时后连**整棵进程树**一起结束的命令。
//
// 保留 exec.CommandContext 而不是换成裸 exec.Command：命令预算是这里唯一的
// "卡住就放弃"兜底（见文件头注释）。只覆盖 Cmd.Cancel —— 默认行为是先杀父进程，
// 而 go build 会派生 compile/link、bash 会派生 docker/git；父进程死了它们还在，
// 下一次构建会被残留进程/文件锁拖住，正是"本地更新卡死"的成因之一。
//
// WaitDelay 是最后一道保险：Cancel 返回后若仍有子孙握着管道，Wait 也不会无限等待。
func (p *Params) newCommand(ctx context.Context, name string, args []string) (context.Context, *exec.Cmd, context.CancelFunc) {
	ctx, cancel := p.withTimeout(ctx, name, args)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = commandSysProcAttr()
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 5 * time.Second
	return ctx, cmd, cancel
}

// output 执行命令并返回 stdout（用于取 commit、镜像 ID 这类短输出）。
//
// stderr 仍进日志：git / docker 的诊断信息都在 stderr，丢了就只能靠猜。
func (p *Params) output(ctx context.Context, dir, name string, args ...string) (string, error) {
	if p.DryRun {
		logger.L().Info("DRY-RUN 将读取", zap.String("dir", dir), zap.String("cmd", formatCmd(name, args)))
		return "", nil
	}
	ctx, cmd, cancel := p.newCommand(ctx, name, args)
	defer cancel()
	if dir != "" {
		cmd.Dir = dir
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", wrapCmdErrTail(ctx, name, args, p.timeoutFor(name, args), err, "")
	}
	return strings.TrimSpace(stdout.String()), nil
}

// wrapCmdErr 把"被我杀掉"和"它自己失败"分开。
//
// 必须分开的原因：超时的正确失败码是 fetch_failed / build_failed（换个时间重试
// 有意义），而"命令返回非零"可能是 tag_not_found 这类确定性失败。混成一个
// 会让界面把"网络慢"报成"版本不存在"。
//
// 判据用 ctx.Err() 而不是错误文案：exec.CommandContext 杀掉进程后返回的
// 是 "signal: killed"，各平台措辞不同，靠文案判断必然漏。
func wrapCmdErrTail(ctx context.Context, name string, args []string, budget time.Duration, err error, tail string) error {
	ce := &cmdError{Name: displayName(name, args), Err: err, Tail: tail}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		// 仍然包住 context.DeadlineExceeded：调用方用它区分"超时"与"真失败"。
		ce.Err = fmt.Errorf("超时（%s）: %w", budget, context.DeadlineExceeded)
	case errors.Is(ctx.Err(), context.Canceled):
		ce.Err = fmt.Errorf("被中止: %w", context.Canceled)
	}
	return ce
}

// formatCmd 把命令行拼成一行便于检索的形式。
//
// 参数含空格时加引号：日志是排障时唯一能复现现场的东西，
// 把 `git -C C:\Program Files\x` 打成 `git -C C:\Program Files\x` 就复现不了。
func formatCmd(name string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, name)
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t") {
			parts = append(parts, `"`+a+`"`)
			continue
		}
		parts = append(parts, a)
	}
	return strings.Join(parts, " ")
}
