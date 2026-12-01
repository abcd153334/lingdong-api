package upgrader

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/releaseupdate"
)

// devPlatform 是本地（无 Docker）侧的 Platform 实现：go build + 换二进制 + 重启进程。
//
// 它**不调用任何 shell 脚本**：本地更新的每一步都可以在 Go 里做对，而每外挂一个
// .ps1 就多一份只能在 Windows 上验证的实现（历史包袱正是"本地一条链、生产另一条"）。
//
// 三条不变式（违反任何一条都会表现成"更新成功但服务没了"）：
//  1. 所有可能失败的操作（读 HEAD、写库、切 git、编译）都在停进程**之前**做完；
//  2. 之后只剩原子 rename 与 spawn —— 这两步失败面最小；
//  3. 任何时刻磁盘上必须存在一个能跑的二进制（exe 或 .prev），不允许出现"两个都不在"。
type devPlatform struct {
	p   *Params
	gdb *gorm.DB
	// preHead 是**切换前**的提交，由 Capture 记录。
	//
	// 为什么存字段而不是只写库：Prepare 会把工作区切到目标 tag，切完再读 HEAD
	// 就是新版本了；而失败时要还原到"切换前"，只能靠这一刻读到的值。
	preHead string
}

// newDevPlatform 装配本地平台。
func newDevPlatform(p *Params, gdb *gorm.DB) *devPlatform {
	return &devPlatform{p: p, gdb: gdb}
}

// Kind 返回执行器种类。
func (d *devPlatform) Kind() string { return releaseupdate.ExecutorDev }

// stagedExe 是 prepare 阶段的编译产物路径。
//
// 带 tag 命名（而不是固定 stage.exe）：`--once` 重跑同一个 tag 时不会覆盖上一次
// 的产物，出问题还能拿它手工验一次。
func (d *devPlatform) stagedExe(tag string) string {
	name := tag
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(d.p.StageDir(), name)
}

// checkout 切换工作区到某个 tag。
func (d *devPlatform) checkout(ctx context.Context, tag string) error {
	if tag == "" {
		return errNoTag
	}
	return d.p.git(ctx, "checkout", "--detach", "refs/tags/"+tag)
}

// restoreCheckout 把工作区还原到切换前的提交（只告警，不返回错误）。
func (d *devPlatform) restoreCheckout(ctx context.Context) {
	if d.preHead == "" {
		return
	}
	if err := d.p.git(ctx, "checkout", "--detach", d.preHead); err != nil {
		logger.L().Warn("工作区检出还原失败（运行中的后端不受影响）",
			zap.String("commit", d.preHead), zap.Error(err))
	}
}

// Capture 记录回退点：旧二进制的路径 + **切换前**的提交。
//
// 必须在 git 检出之前调用 —— 它与 Agent 侧不同的地方就在这里：那边回退点是
// 一个不会变的镜像 ID，这边是"代码 + 二进制"，而代码会被检出改掉。
func (d *devPlatform) Capture(ctx context.Context, job *model.ReleaseUpdateJob) (RollbackRef, error) {
	commit, err := d.p.gitOut(ctx, "rev-parse", "HEAD")
	if err != nil || commit == "" {
		return RollbackRef{}, failStage(releaseupdate.CodeRollbackUnavailable, "读不到当前提交（不是 git 仓库？）", err)
	}
	if _, err := os.Stat(d.p.ExePath()); err != nil {
		return RollbackRef{}, failStage(releaseupdate.CodeRollbackUnavailable,
			"找不到正在运行的后端二进制 "+d.p.ExePath()+"（先跑一次 scripts/dev.ps1）", err)
	}
	d.preHead = commit
	return RollbackRef{
		Kind:  releaseupdate.RollbackKindFile,
		Value: releaseupdate.FormatFileRef(d.p.ExePath(), commit),
	}, nil
}

// Prepare 编译出目标版本，产物落 `<dev>/stage/<tag>[.exe]`。
//
// 顺序与生产一致：先做所有"不破坏任何东西的判定"，再动工作区，最后编译。
// 编译失败时把工作区还原 —— 否则用户会停在"代码是新版、跑的是旧版"的状态里，
// 而 git 上没有任何痕迹说明这件事发生过。
func (d *devPlatform) Prepare(ctx context.Context, job *model.ReleaseUpdateJob) (Stage, error) {
	if err := assertTag(job.TargetTag); err != nil {
		return Stage{}, err
	}
	commit, err := d.p.fetchTag(ctx, job.TargetTag)
	if err != nil {
		return Stage{}, err
	}
	if err := assertCommitMatches(commit, job.TargetCommit); err != nil {
		return Stage{}, err
	}
	if err := d.p.assertCleanWorktree(ctx); err != nil {
		return Stage{}, err
	}
	if err := checkDisk(d.p.DevDir, minFreeGBDev); err != nil {
		return Stage{}, err
	}
	if err := d.checkout(ctx, job.TargetTag); err != nil {
		return Stage{}, failStage(releaseupdate.CodeCheckoutFailed, "检出 "+job.TargetTag+" 失败", err)
	}
	done := false
	defer func() {
		if !done {
			d.restoreCheckout(ctx)
		}
	}()

	out, err := d.build(ctx, job.TargetTag)
	if err != nil {
		return Stage{}, err
	}
	done = true

	// 只编译不切换：工作区要回到"正在运行的版本"，否则用户在几小时后点重启之前，
	// 任何一次 `git status` / 手工 `go build` 用的都是新版本代码。
	if job.Mode == releaseupdate.ModePrepare {
		d.restoreCheckout(ctx)
	}
	return Stage{Tag: job.TargetTag, Commit: commit, Artifact: out}, nil
}

// build 编译目标版本到 stage 目录。
//
// 版本号用 `-X` 注入目标 tag：/api/health 报的 Version 与"跑的到底是哪一版"
// 必须能对上，否则切换后的健康校验只能退回"进程活着就算成功"。
func (d *devPlatform) build(ctx context.Context, tag string) (string, error) {
	if err := os.MkdirAll(d.p.StageDir(), 0o755); err != nil {
		return "", failStage(releaseupdate.CodeBuildFailed, "创建暂存目录失败", err)
	}
	out := d.stagedExe(tag)
	ld := fmt.Sprintf("-X 'lingdong-api/internal/controller.Version=%s'", tag)
	err := d.p.run(ctx, d.p.BackendDir, d.goExe(), "build", "-trimpath", "-ldflags", ld, "-o", out, ".")
	if err != nil {
		return "", failStage(releaseupdate.CodeBuildFailed,
			"编译失败（编译输出见 .dev/logs/updater.log 或终端）", err)
	}
	if !d.p.DryRun {
		if _, statErr := os.Stat(out); statErr != nil {
			return "", failStage(releaseupdate.CodeBuildFailed, "编译完成但产物不存在："+out, statErr)
		}
	}
	return out, nil
}

// goExe 定位 go。优先 PATH，其次 LD_TOOLS 下的固定位置。
//
// 为什么要有兜底：执行器可能是被 systemd/计划任务拉起来的，PATH 比交互式终端窄，
// 而"go: command not found"会被记成 build_failed —— 看起来像代码编译不过，
// 实际是工具链没找到，是最浪费时间的一类误报。
func (d *devPlatform) goExe() string {
	if lp, err := exec.LookPath("go"); err == nil {
		return lp
	}
	name := "go"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(d.p.ToolsDir, "go", "bin", name)
}

// Backup 在本地是空实现。
//
// 理由：本地更新的"备份"就是 .prev 那份旧二进制（Switch 里保留），数据库是开发者
// 自己的测试库，备份它既没有语义上的"可恢复点"，也会让每次更新多花几十秒。
// 返回空串而不是编一个路径：`backup_path` 为空正是"本次没有数据备份"的表达，
// 回滚判定会据此拒绝在 epoch 变化时自动回滚。
func (d *devPlatform) Backup(ctx context.Context, job *model.ReleaseUpdateJob) (string, error) {
	return "", nil
}

// Switch 换二进制并重启后端。
func (d *devPlatform) Switch(ctx context.Context, st Stage) error {
	if err := d.checkout(ctx, st.Tag); err != nil {
		return failSwitch(releaseupdate.CodeSwitchFailed, "检出 "+st.Tag+" 失败，未做任何替换", err)
	}
	if err := d.stopAndWait(); err != nil {
		return err
	}
	if err := swapExe(d.p, st.Artifact); err != nil {
		return failSwitch(releaseupdate.CodeSwitchFailed, "替换二进制失败（旧版本仍在 .prev）", err)
	}
	pid, err := spawnBackend(d.p)
	if err != nil {
		return failSwitch(releaseupdate.CodeSwitchFailed, "启动新版本失败", err)
	}
	writePID(d.p, pid)
	return nil
}

// Rollback 恢复旧二进制与旧检出，然后重启。
//
// 只试一次：回滚失败再回滚没有意义，而且会把状态搅乱（与生产侧同一口径）。
func (d *devPlatform) Rollback(ctx context.Context, job *model.ReleaseUpdateJob, ref RollbackRef) error {
	_, commit, err := releaseupdate.ParseFileRef(ref.Value)
	if err != nil {
		return failSwitch(releaseupdate.CodeRollbackUnavailable, "回退点记录不可解析", err)
	}
	if err := d.stopAndWait(); err != nil {
		return err
	}
	// .prev 存在 = 替换已经发生过，旧二进制在它那里；
	// 不存在 = 替换还没做（Switch 在更早的步骤就失败了），当前的 exe 仍是旧版。
	if _, statErr := os.Stat(d.p.PrevExePath()); statErr == nil {
		if err := os.Remove(d.p.ExePath()); err != nil && !os.IsNotExist(err) {
			return failSwitch(releaseupdate.CodeRollbackFailed, "删除新版本二进制失败："+err.Error(), err)
		}
		if err := moveFile(d.p.PrevExePath(), d.p.ExePath()); err != nil {
			return failSwitch(releaseupdate.CodeRollbackFailed, "恢复旧版本二进制失败", err)
		}
	}
	if err := d.p.git(ctx, "checkout", "--detach", commit); err != nil {
		// 工作区没还原不该阻断"把服务救回来"：二进制已经对了，代码只是排障时的参考。
		logger.L().Warn("回滚后还原工作区失败（服务已恢复，请手工 git checkout）",
			zap.String("commit", commit), zap.Error(err))
	}
	pid, err := spawnBackend(d.p)
	if err != nil {
		return failSwitch(releaseupdate.CodeRollbackFailed, "旧版本启动失败，请立即人工介入", err)
	}
	writePID(d.p, pid)
	return nil
}

// stopAndWait 停掉后端并等端口释放。
func (d *devPlatform) stopAndWait() error {
	if pid := backendPID(d.p); pid > 0 {
		if err := stopBackend(pid); err != nil {
			return failSwitch(releaseupdate.CodeSwitchFailed, "停止旧后端失败", err)
		}
	}
	if err := waitPortFree(healthAddr(d.p), portFreeTimeout); err != nil {
		return err
	}
	return nil
}

// swapExe 原子替换：exe → exe.prev，stage/<tag> → exe。
//
// 为什么必须用 rename 而不是"先删再拷"：执行器自己正从 exe 运行。
// Windows 允许给运行中的映像改名，但不允许写入它 —— 直接覆盖会
// ERROR_SHARING_VIOLATION，而"先删"会让执行器自己变成一个没有文件的进程。
//
// 失败时的补偿：把 .prev 放回原位。任何时刻磁盘上都必须有一个能跑的二进制。
func swapExe(p *Params, staged string) error {
	exe, prev := p.ExePath(), p.PrevExePath()
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		return err
	}
	// 上一次留下的 .prev 先清掉：重命名到一个已存在的目标会失败。
	if err := os.Remove(prev); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("清理旧备份 %s 失败: %w", prev, err)
	}
	if _, err := os.Stat(exe); err == nil {
		if err := os.Rename(exe, prev); err != nil {
			return fmt.Errorf("重命名正在运行的后端失败: %w", err)
		}
	}
	if err := moveFile(staged, exe); err != nil {
		// 补偿：旧二进制放回去，不留"两个都不在"的状态。
		if _, statErr := os.Stat(prev); statErr == nil {
			_ = moveFile(prev, exe)
		}
		return fmt.Errorf("放入新版本二进制失败: %w", err)
	}
	return nil
}

// moveFile 优先 rename；跨卷（.dev 与工具目录不在同一个盘）时退化为拷贝 + 删除。
func moveFile(from, to string) error {
	if err := os.Rename(from, to); err == nil {
		return nil
	}
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	return os.Remove(from)
}
