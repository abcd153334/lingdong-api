package upgrader

import (
	"context"
	"errors"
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

// Capture 记录回退点：旧二进制的路径 + **切换前**的提交。
//
// 与 Agent 侧不同的是：那边回退点是一个不会变的镜像 ID，这边是"代码 + 二进制"，
// 所以必须把 commit 一起记下来（回滚时用它把工作区拉回去）。
func (d *devPlatform) Capture(ctx context.Context, job *model.ReleaseUpdateJob) (RollbackRef, error) {
	commit, err := d.p.gitOut(ctx, "rev-parse", "HEAD")
	if err != nil || commit == "" {
		return RollbackRef{}, failStage(releaseupdate.CodeRollbackUnavailable, "读不到当前提交（不是 git 仓库？）", err)
	}
	if _, err := os.Stat(d.p.ExePath()); err != nil {
		return RollbackRef{}, failStage(releaseupdate.CodeRollbackUnavailable,
			"找不到正在运行的后端二进制 "+d.p.ExePath()+"（先跑一次 scripts/dev.ps1）", err)
	}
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
	// 在**独立 worktree** 里构建，不碰主工作区。
	//
	// 为什么：主工作区必须始终等于"正在运行的版本"。以前在活工作区里
	// `git checkout` 目标 tag，构建失败就停在"代码是新版、跑的是旧版"，
	// 而且 git 上没有任何痕迹说明这件事发生过；几小时后用户点重启，
	// 用的还是那份被改过的工作区。
	out, err := d.buildInWorktree(ctx, job.TargetTag, job.ID)
	if err != nil {
		return Stage{}, err
	}
	return Stage{Tag: job.TargetTag, Commit: commit, Artifact: out}, nil
}

// buildInWorktree 在一个临时的 git worktree 里编译目标版本。
//
// 为什么用 worktree 而不是 `git checkout`：checkout 会改主工作区，而构建可能失败
// （缺依赖、编译错、磁盘满）。失败后主工作区就停在目标 tag 上，"代码"与"正在跑的
// 二进制"分叉，且没有任何提示。worktree 把这份风险关在一个用完就删的目录里。
//
// 只编译不切换：主工作区要等到 Switch（真正换二进制）之后才跟上目标版本 ——
// 那时"工作区 = 运行版本"这条不变式才重新成立。
func (d *devPlatform) buildInWorktree(ctx context.Context, tag string, jobID uint64) (string, error) {
	if err := os.MkdirAll(d.p.StageDir(), 0o755); err != nil {
		return "", failStage(releaseupdate.CodeBuildFailed, "创建暂存目录失败", err)
	}
	wt := worktreeDir(d.p.DevDir, tag, jobID)
	// 残留目录必须删掉。删不掉时**明确报错并带上路径**，不继续 add：
	// 继续下去只会在 git 层得到一个更难读懂的错误，且路径信息丢失。
	if err := os.RemoveAll(wt); err != nil {
		return "", failStage(releaseupdate.CodeBuildFailed,
			"清理上次构建目录失败（请手工删除后重试）："+wt, err)
	}
	// 目录已经删掉，此时 prune 才能回收指向它的失效记录；
	// 顺序反过来会让 `worktree add` 撞上"已注册"。
	if err := d.p.git(ctx, "worktree", "prune"); err != nil {
		logger.L().Warn("清理失效构建工作树记录失败（继续尝试）", zap.Error(err))
	}
	if err := os.MkdirAll(filepath.Dir(wt), 0o755); err != nil {
		return "", failStage(releaseupdate.CodeBuildFailed, "创建构建目录失败", err)
	}
	if err := d.p.git(ctx, "worktree", "add", "--detach", wt, "refs/tags/"+tag); err != nil {
		return "", failStage(releaseupdate.CodeBuildFailed,
			"创建构建工作树失败（git worktree add）", err)
	}
	// 清理必须用 WithoutCancel：编译超时会把 ctx 取消，而那条路径上恰恰最需要清理，
	// 否则构建目录会一直留着并挡住下一次同名构建。
	defer func() {
		cleanup := context.WithoutCancel(ctx)
		if err := d.p.git(cleanup, "worktree", "remove", "--force", wt); err != nil {
			logger.L().Warn("清理构建工作树失败（可手工 rm -rf）", zap.String("dir", wt), zap.Error(err))
		}
		// worktree remove 之后仍可能有锁文件/残留文件占着目录，补一次删除。
		if err := os.RemoveAll(wt); err != nil {
			logger.L().Warn("清理构建目录残留失败（可手工 rm -rf）", zap.String("dir", wt), zap.Error(err))
		}
	}()

	out := d.stagedExe(tag)
	ld := fmt.Sprintf("-X 'lingdong-api/internal/controller.Version=%s'", tag)
	err := d.p.run(ctx, filepath.Join(wt, "backend"), d.goExe(), "build", "-trimpath", "-ldflags", ld, "-o", out, ".")
	if err != nil {
		// 超时与真正的编译失败必须分开：前者换个时间重试有意义，后者要看编译输出。
		// 文案也要分开 —— 界面上 message 优先于 FAIL_HINT，写错会让人去翻编译日志。
		code := releaseupdate.CodeBuildFailed
		msg := "编译失败（编译输出见 .dev/logs/updater.log 或终端）"
		if errors.Is(err, context.DeadlineExceeded) {
			code = releaseupdate.CodeBuildTimeout
			msg = "编译超时（机器太慢或网络太慢），可重试"
		}
		return "", failStage(code, msg, err)
	}
	if !d.p.DryRun {
		if _, statErr := os.Stat(out); statErr != nil {
			return "", failStage(releaseupdate.CodeBuildFailed, "编译完成但产物不存在："+out, statErr)
		}
	}
	return out, nil
}

// worktreeDir 是"一次性构建工作树"的路径。
//
// 带 jobID：同一个 tag 重试（失败重下、模拟超时）时不会复用上一次的残留目录，
// 排障时也能从目录名对上"是哪一次更新留下的现场"。
func worktreeDir(devDir, tag string, jobID uint64) string {
	return filepath.Join(devDir, "build", fmt.Sprintf("%s-%d", tag, jobID))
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
		return failSwitch(releaseupdate.CodeSwitchFailed, "启动新版本失败："+err.Error(), err)
	}
	// 内存态必须同步：Rollback 会再走一次 stopAndWait，若它拿到的还是旧 pid，
	// 杀的就是一个已经死掉的进程，新起的那个继续占着端口 → 端口永不释放 → 回滚必失败。
	d.p.BackendPID = pid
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
			// 只记日志，不据此下结论：terminate 的"存活判据"是弱判据，
			// 真正的判据是端口有没有释放（waitPortFree 的注释自己就是这么写的）。
			// 在这里 return 会让强判据永远跑不到 —— 这正是"更新卡在第一步"的成因。
			logger.L().Warn("停止后端进程返回错误，以端口释放为准",
				zap.Int("pid", pid), zap.Error(err))
		}
	}
	return waitPortFree(healthAddr(d.p), portFreeTimeout())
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
