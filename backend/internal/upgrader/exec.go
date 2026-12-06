package upgrader

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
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
// 拉不到镜像就本地构建，实测 3–8 分钟，900s 覆盖冷缓存 + QEMU；其余脚本
// （preflight/backup/upgrade/healthcheck）内部已有自己的等待预算，300s 足够。
const (
	gitTimeout     = 120 * time.Second
	buildTimeout   = 900 * time.Second
	upgradeTimeout = 600 * time.Second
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
			// upgrade.sh 内含备份 + 短排空 + compose + 180s 健康等待，
			// 300s 不够；600s 与 switchTimeout 720s 保持安全间距。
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

	ctx, cancel := p.withTimeout(ctx, name, args)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return wrapCmdErr(ctx, name, args, p.timeoutFor(name, args), err)
	}
	return nil
}

// output 执行命令并返回 stdout（用于取 commit、镜像 ID 这类短输出）。
//
// stderr 仍进日志：git / docker 的诊断信息都在 stderr，丢了就只能靠猜。
func (p *Params) output(ctx context.Context, dir, name string, args ...string) (string, error) {
	if p.DryRun {
		logger.L().Info("DRY-RUN 将读取", zap.String("dir", dir), zap.String("cmd", formatCmd(name, args)))
		return "", nil
	}
	ctx, cancel := p.withTimeout(ctx, name, args)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", wrapCmdErr(ctx, name, args, p.timeoutFor(name, args), err)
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
func wrapCmdErr(ctx context.Context, name string, args []string, budget time.Duration, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s 超时（%s）: %w", formatCmd(name, args), budget, context.DeadlineExceeded)
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return fmt.Errorf("%s 被中止: %w", formatCmd(name, args), context.Canceled)
	}
	return fmt.Errorf("%s 失败: %w", formatCmd(name, args), err)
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
