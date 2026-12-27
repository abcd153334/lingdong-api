package upgrader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/releaseupdate"
)

// agentPlatform 是生产（Docker Compose）侧的 Platform 实现。
//
// 它**不重写**任何部署机制：拉镜像/构建、备份、切换、体检仍然是
// deploy/scripts/* 里的那几支脚本，Go 只决定"按什么顺序调、失败算什么码"。
// 把 shell 翻成 Go 的代价不是写一遍，而是从此要维护两份对同一件事的解释 ——
// 而这两份必然会分叉（历史上一键更新与手工发版就是这么走散的）。
type agentPlatform struct{ p *Params }

// newAgentPlatform 装配生产平台。
func newAgentPlatform(p *Params) *agentPlatform { return &agentPlatform{p: p} }

// Kind 返回执行器种类。
func (a *agentPlatform) Kind() string { return releaseupdate.ExecutorAgent }

// script 拼出 deploy/scripts/<name> 的绝对路径。
func (a *agentPlatform) script(name string) string {
	return filepath.Join(a.p.DeployDir, "scripts", name)
}

// bash 执行一支部署脚本。
//
// 一律用 bash 显式调用而不是靠 shebang 直接执行：脚本可能从 git 检出的
// Windows 副本同步过来（无执行位），`bash x.sh` 两种情况下都能跑。
func (a *agentPlatform) bash(ctx context.Context, name string, args ...string) error {
	return a.p.run(ctx, a.p.RepoRoot, "bash", append([]string{a.script(name)}, args...)...)
}

// ---- deploy/.release 读数 ----

// releaseInfo 是 `deploy/.release` 里更新链路关心的字段。
//
// 只读文件、不重算：那份文件由 tag-release.sh 唯一写入（image_id 与 data_epoch
// 的算法都在那里）。在这里"自己去 docker inspect 一遍"就等于开了第二个真相源，
// 而且两边一定会有一边忘记同步。
type releaseInfo struct {
	Version string
	Commit  string
	Image   string
	ImageID string
	// Previous 是"上一版"（.release 的 previous=），镜像回收必须保留它 ——
	// 那是下一次回滚唯一可用的目标。
	Previous string
}

// readKV 读一个 `key=value` 行格式的文件（.release / .release.staged / .env 同族）。
//
// 不 source、不 trim 引号：这些文件由脚本用 echo 写出，没有引号也没有转义。
func readKV(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, 12)
	for _, line := range strings.Split(strings.TrimPrefix(string(raw), "\ufeff"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}

// SyncReleaseEpoch 在一键更新成功后校正 deploy/.release 的 data_epoch。
//
// 自动更新走 `upgrade.sh --no-health`：切换后脚本立即记账，此时新后端可能还在
// 执行数据迁移，tag-release --record-only 读到的仍是迁移前的旧指纹。健康校验
// 通过后由 Go 用真实的迁移指纹覆盖，避免机器记录与库内 data_migrations 漂移。
func (a *agentPlatform) SyncReleaseEpoch(epoch string) error {
	epoch = strings.TrimSpace(epoch)
	if epoch == "" {
		return nil
	}
	// .release 是单行字段集；.release.history 是追加块，最后一次迁移指纹在末块。
	for _, name := range []string{".release", ".release.history"} {
		p := filepath.Join(a.p.DeployDir, name)
		raw, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		text := string(raw)
		changed := false
		if name == ".release" {
			lines := strings.Split(text, "\n")
			for i, line := range lines {
				if strings.HasPrefix(line, "data_epoch=") {
					lines[i] = "data_epoch=" + epoch
					changed = true
				}
			}
			if changed {
				text = strings.Join(lines, "\n")
			}
		} else {
			i := strings.LastIndex(text, "data_epoch=")
			if i >= 0 {
				j := strings.IndexByte(text[i:], '\n')
				if j < 0 {
					text = text[:i] + "data_epoch=" + epoch
				} else {
					text = text[:i] + "data_epoch=" + epoch + text[i+j:]
				}
				changed = true
			}
		}
		if !changed {
			continue
		}
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, p); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	return nil
}

// releaseInfo 读 `deploy/.release`（"这台机器现在跑的是哪一版"）。
func (a *agentPlatform) releaseInfo() (releaseInfo, error) {
	kv, err := readKV(filepath.Join(a.p.DeployDir, ".release"))
	if err != nil {
		return releaseInfo{}, err
	}
	return releaseInfo{
		Version:  kv["version"],
		Commit:   kv["commit"],
		Image:    kv["image"],
		ImageID:  kv["image_id"],
		Previous: kv["previous"],
	}, nil
}

// stagedImage 读 `deploy/.release.staged` 里的镜像引用。
//
// 这是 prepare 与 apply 之间**唯一**的交接面：prepare 写、apply 读，
// 中间隔着用户按下"重启"的那一下，进程早就不在了。
func (a *agentPlatform) stagedImage() (version, image string, err error) {
	kv, err := readKV(filepath.Join(a.p.DeployDir, ".release.staged"))
	if err != nil {
		return "", "", err
	}
	return kv["version"], kv["image"], nil
}

// ---- 检出 ----

// checkout 把工作区切到目标 tag。
//
// 为什么生产也要检出：镜像只决定"跑什么代码"，而 compose 编排、.env 样例、
// 脚本本身都在工作区里。只切镜像会得到"跑着 v2.3.1、编排还是 v2.2.14"，
// 新版本新增的环境变量传不进容器（v2.2.14 → v2.3.1 实测踩过）。
//
// 不加 `-f`：脏工作区在动手之前就已被 assertCleanWorktree 拦下，
// 这里再加 force 只会把"该报错的情况"变成"静默丢改动"。
func (a *agentPlatform) checkout(ctx context.Context, tag string) error {
	if tag == "" {
		return errNoTag
	}
	return a.p.git(ctx, "checkout", "--detach", "refs/tags/"+tag)
}

// restoreCheckout 把工作区还原到"正在运行的版本"。
//
// 不变式：**工作区 = 运行版本**。破坏它的后果不会立刻显现 —— 下一次更新、
// 手工 `bash deploy/scripts/upgrade.sh` 或者任何读 compose 的操作都会
// 以"新编排 + 旧镜像"的方式跑偏。
//
// 失败只告警不返回错误：此刻容器是好的，回滚一个 git 检出不该把一次
// 成功的更新判成失败（真正的失败已经由前面的步骤决定）。
func (a *agentPlatform) restoreCheckout(ctx context.Context) {
	rel, err := a.releaseInfo()
	if err != nil || rel.Version == "" {
		logger.L().Warn("无法确定运行版本，工作区检出未还原", zap.Error(err))
		return
	}
	if err := a.checkout(ctx, rel.Version); err != nil {
		logger.L().Warn("工作区检出还原失败（容器不受影响，下次更新前请手工 git checkout）",
			zap.String("version", rel.Version), zap.Error(err))
	}
}

// ---- Docker 查询 ----

// dockerRoot 返回 Docker 数据盘，用于磁盘校验。查不到就退回 deploy 目录所在盘。
func (a *agentPlatform) dockerRoot(ctx context.Context) string {
	root, err := a.p.output(ctx, "", "docker", "info", "--format", "{{.DockerRootDir}}")
	if err != nil || root == "" {
		logger.L().Warn("取 DockerRootDir 失败，按 deploy 目录所在盘校验空间", zap.Error(err))
		return a.p.DeployDir
	}
	return root
}

// imageID 返回镜像 ID（`sha256:...`）；镜像不存在时返回空串。
func (a *agentPlatform) imageID(ctx context.Context, ref string) string {
	id, err := a.p.output(ctx, "", "docker", "image", "inspect", "-f", "{{.Id}}", ref)
	if err != nil {
		return ""
	}
	return id
}

// imageExists 判断本地是否有这个镜像引用。
func (a *agentPlatform) imageExists(ctx context.Context, ref string) bool {
	_, err := a.p.output(ctx, "", "docker", "image", "inspect", ref)
	return err == nil
}

// repoOf 去掉镜像引用末尾的 tag，只留仓库名（含 registry 端口/命名空间）。
//
// 存在的理由只有一个：回滚兜底要把旧镜像**重新打一个 tag**，而 tag 只能打回
// 原来的仓库。这里刻意不从 deploy/.env 推算 `app_image`（那是 common.sh 的
// 职责）—— 一旦 Go 也学会了那套推导，两台机器就可能算出不同的镜像名。
func repoOf(image string) string {
	image = strings.TrimSpace(image)
	if i := strings.LastIndex(image, "/"); i >= 0 {
		if j := strings.LastIndex(image[i:], ":"); j > 0 {
			return image[:i+j]
		}
		return image
	}
	if j := strings.LastIndex(image, ":"); j > 0 {
		return image[:j]
	}
	return image
}

// ---- Platform 实现 ----

// Capture 记下"回滚到哪"。
//
// 记的是**镜像 ID + 它自报的版本**，不是 tag：tag 可以被覆盖（重建同名 tag 是
// 常见操作），ID 不会；而版本是回滚后健康校验的期望值（严格相等比较）。
//
// 读不到就**拒绝切换**：没有回退点的更新等于把唯一一次救援机会丢掉。
// 这是旧 agent 就有的行为（`rollback_unavailable` 且不动任何东西），保留。
func (a *agentPlatform) Capture(ctx context.Context, job *model.ReleaseUpdateJob) (RollbackRef, error) {
	rel, err := a.releaseInfo()
	if err != nil {
		return RollbackRef{}, failStage(releaseupdate.CodeRollbackUnavailable,
			"读不到 deploy/.release，无法确定回退目标", err)
	}
	if rel.Version == "" || rel.Image == "" {
		return RollbackRef{}, failStage(releaseupdate.CodeRollbackUnavailable,
			"deploy/.release 缺 version 或 image（这台机器不是由 tag-release 发布的？）", nil)
	}
	imageID := rel.ImageID
	if imageID == "" && !a.p.DryRun {
		imageID = a.imageID(ctx, rel.Image)
	}
	if imageID == "" {
		if a.p.DryRun {
			return RollbackRef{Kind: releaseupdate.RollbackKindImage,
				Value: releaseupdate.FormatImageRef("sha256:dryrun", rel.Version)}, nil
		}
		return RollbackRef{}, failStage(releaseupdate.CodeRollbackUnavailable,
			"上一版镜像 "+rel.Image+" 不在本地，回退将无路可走", nil)
	}
	// 顺手备份 `.release`：回滚时 `upgrade.sh --record-only` 会把 version=
	// 写成 `revert-<id>`（那是"回滚用的标签"，不是"正在跑的版本"）。不还原的话，
	// 下一次 Capture 会读到这个假版本，再回滚时 `--expect-version` 与
	// healthcheck.sh 的**严格相等**必然对不上 → 一次能成功的回滚被判 rollback_failed。
	a.snapshotRelease(job.ID)

	return RollbackRef{
		Kind:  releaseupdate.RollbackKindImage,
		Value: releaseupdate.FormatImageRef(imageID, rel.Version),
	}, nil
}

// Prepare 准备更新包：检出 → 体检 → 拉取或构建镜像 → 只写 .release.staged。
//
// 顺序是与旧 agent 逐条对齐的（读过的坑都在注释里）：
//  1. tag 形状 / commit 对齐 / 工作区干净 —— 三者都在"动工作区之前"判定；
//  2. 磁盘 —— 构建中途空间不足是最难收拾的失败（留下半个镜像层）；
//  3. 检出 —— 从这一步起工作区不再等于运行版本，所以失败必须还原；
//  4. preflight —— 体检 .env/端口/必填项，在花 3–8 分钟构建之前；
//  5. tag-release --stage —— **只写 .release.staged**，不碰 .release，
//     于是"下载完成"不会让界面版本、回滚点、data_epoch 提前跳到新版本。
func (a *agentPlatform) Prepare(ctx context.Context, job *model.ReleaseUpdateJob) (Stage, error) {
	if err := assertTag(job.TargetTag); err != nil {
		return Stage{}, err
	}
	// 兜底清理非 current/previous/active-staged 的旧镜像/容器/旧更新文件，避免丢弃暂存后残留。
	a.CleanupStale(ctx)
	if err := checkDisk(a.dockerRoot(ctx), minFreeGBAgent); err != nil {
		return Stage{}, err
	}

	// 发布包 = 唯一更新来源：git / ZIP 都下载同一个 tag archive，
	// 不再要求生产目录是 git 工作区，也不再用 checkout 改工作区。
	if err := a.prepareArchive(ctx, job); err != nil {
		return Stage{}, err
	}

	version, image, err := a.stagedImage()
	if err != nil {
		return Stage{}, failStage(releaseupdate.CodeBuildFailed, "缺少 deploy/.release.staged（暂存未落盘）", err)
	}
	if version != job.TargetTag || image == "" {
		return Stage{}, failStage(releaseupdate.CodeBuildFailed,
			"暂存记录与目标不一致：staged="+version+"，目标="+job.TargetTag, nil)
	}
	return Stage{Tag: job.TargetTag, Commit: job.TargetCommit, Artifact: image}, nil
}

// stagedRoot 是发布包解压目录；使用确定性路径，Prepare 与 Apply 两个进程都能重建。
func (a *agentPlatform) stagedRoot(tag string) string {
	return filepath.Join(a.p.DeployDir, ".update", tag)
}

func (a *agentPlatform) stagedDeploy(tag string) string {
	return filepath.Join(a.stagedRoot(tag), "deploy")
}

// prepareArchive 下载 tag 发布包，在包内完成体检与镜像准备。
func (a *agentPlatform) prepareArchive(ctx context.Context, job *model.ReleaseUpdateJob) error {
	tag := job.TargetTag
	base := a.p.ArchiveBaseURL
	if base == "" {
		base = archiveBaseURL()
	}
	src := archiveURL(base, tag)
	root, err := downloadArchive(ctx, src, a.stagedRoot(tag), tag)
	if err != nil {
		return failStage(releaseupdate.CodeFetchFailed, "发布包下载或校验失败，未做任何切换", err)
	}
	stagedDeploy := filepath.Join(root, "deploy")
	if _, err := os.Stat(filepath.Join(stagedDeploy, "scripts", "preflight.sh")); err != nil {
		return failStage(releaseupdate.CodeFetchFailed, "发布包缺少 deploy/scripts", err)
	}
	// .env 是机器状态，不进发布包；把当前值复制到暂存目录供体检与 compose 使用。
	if err := copyFileMode(filepath.Join(a.p.DeployDir, ".env"), filepath.Join(stagedDeploy, ".env"), 0o600); err != nil {
		return failStage(releaseupdate.CodeFetchFailed, "复制 deploy/.env 到暂存目录失败", err)
	}
	// .release 是机器状态：复制进暂存目录，upgrade.sh/tag-release 才能保留 previous 与 data_epoch。
	releaseSrc := filepath.Join(a.p.DeployDir, ".release")
	if err := copyFileMode(releaseSrc, filepath.Join(stagedDeploy, ".release"), 0o644); err != nil && !errors.Is(err, os.ErrNotExist) {
		return failStage(releaseupdate.CodeFetchFailed, "复制 deploy/.release 到暂存目录失败", err)
	}
	if err := a.p.run(ctx, root, "bash", filepath.Join(stagedDeploy, "scripts", "preflight.sh")); err != nil {
		return failStage(releaseupdate.CodePreflightFailed, "环境体检未通过，未做任何切换", err)
	}
	reportProgress(ctx, releaseupdate.ProgArchiveDone, releaseupdate.StepFetchArchive, "发布包校验通过，准备镜像")
	// 预拉镜像只用于展示真实字节进度；任何失败都回退原脚本路径（脚本自己拉取/构建），不阻断更新。
	if images, lerr := a.listImages(ctx, stagedDeploy, tag); lerr != nil {
		logger.L().Warn("读取镜像清单失败，回退脚本准备路径", zap.Error(lerr))
		reportProgress(ctx, releaseupdate.ProgPullStart, releaseupdate.StepBuildLocal,
			"准备镜像中（脚本拉取或本地构建，无字节进度）")
	} else {
		reportProgress(ctx, releaseupdate.ProgPullStart, releaseupdate.StepPullImages, "检查本地镜像")
		if perr := a.prepullImages(ctx, images); perr != nil {
			logger.L().Warn("预拉镜像失败，回退脚本准备路径", zap.Error(perr))
			reportProgress(ctx, releaseupdate.ProgPullStart, releaseupdate.StepBuildLocal,
				"准备镜像中（脚本拉取或本地构建，无字节进度）")
		}
	}
	tagArgs := []string{tag, "--pull", "--stage"}
	if commit := strings.TrimSpace(job.TargetCommit); commit != "" {
		tagArgs = append(tagArgs, "--commit", commit)
	}
	if err := a.p.run(ctx, root, "bash", append([]string{filepath.Join(stagedDeploy, "scripts", "tag-release.sh")}, tagArgs...)...); err != nil {
		code := releaseupdate.CodeBuildFailed
		msg := "更新包准备失败（拉取与本地构建都失败），未做任何切换"
		if errors.Is(err, context.DeadlineExceeded) {
			code = releaseupdate.CodeBuildTimeout
			msg = "更新包准备超时（下载或构建超过 15 分钟），未做任何切换，可重试"
		}
		return failStage(code, msg, err)
	}
	// apply 进程只认真实 deploy/.release.staged；暂存文件复制回来，内容仍来自目标包。
	if err := copyFileMode(filepath.Join(stagedDeploy, ".release.staged"), filepath.Join(a.p.DeployDir, ".release.staged"), 0o644); err != nil {
		return failStage(releaseupdate.CodeBuildFailed, "暂存记录复制失败", err)
	}
	return nil
}

// Backup 在切换前备份数据库，返回 dump 路径。
//
// 必须在切换**之前**、且在准备**之后**：切换前是为了让可回滚的数据是"刚刚"，
// 而不是几小时前下载时的；准备之后是因为没准备好就不该占一份备份的磁盘。
func (a *agentPlatform) Backup(ctx context.Context, job *model.ReleaseUpdateJob) (string, error) {
	dir := filepath.Join(a.p.DeployDir, "backups")
	if err := a.bash(ctx, "backup.sh", "--out", dir); err != nil {
		return "", failStage(releaseupdate.CodeBackupFailed,
			"备份失败，已中止（无备份不升级）；暂存包仍保留，可稍后重试", err)
	}
	if a.p.DryRun {
		return "", nil
	}
	return newestDump(dir), nil
}

// Switch 应用暂存包：**只认本机已有镜像**，不联网、不重建。
//
// --no-backup：备份已由 Backup 做过（这里再做一次会白占一份磁盘，也让
// `backup_path` 与"实际用于恢复的那份"对不上）。
// --app-only：不带服务名的 `up -d` 会重新评估 postgres/redis，新 tag 一旦改了
// 那两段编排就会**重建数据库容器** —— 在有连接的情况下重建 PG 是纯风险。
// --no-preflight：preflight 已在 Prepare 里跑过（同一份 .env、同一台机器）。
// --no-health：脚本内不再等健康，由 loop.go 的 healthWait 做**唯一**一次等待。
// 两处都等会让自动更新路径变成双倍超时，且失败码被脚本统一成 switch_failed，
// 丢掉"起来了但不健康（verify_failed）"这个关键区分。
func (a *agentPlatform) Switch(ctx context.Context, st Stage) error {
	// 发布包路径：apply 与 prepare 是两个进程，暂存目录按 tag 确定，不依赖内存。
	stagedDeploy := a.stagedDeploy(st.Tag)
	if _, err := os.Stat(filepath.Join(stagedDeploy, "scripts", "upgrade.sh")); err == nil {
		// 暂存到重启之间用户可能改过 .env/.release：切换前刷新一次机器状态。
		if err := copyFileMode(filepath.Join(a.p.DeployDir, ".env"), filepath.Join(stagedDeploy, ".env"), 0o600); err != nil {
			return failSwitch(releaseupdate.CodeSwitchFailed, "刷新暂存 .env 失败，未做任何切换", err)
		}
		if err := copyFileMode(filepath.Join(a.p.DeployDir, ".release"), filepath.Join(stagedDeploy, ".release"), 0o644); err != nil && !errors.Is(err, os.ErrNotExist) {
			return failSwitch(releaseupdate.CodeSwitchFailed, "刷新暂存 .release 失败，未做任何切换", err)
		}
		// 先备份当前 deploy：切换脚本可能在镜像已切后失败，回滚必须能恢复旧编排。
		if err := a.backupDeploy(st.Tag); err != nil {
			return failSwitch(releaseupdate.CodeSwitchFailed, "备份当前 deploy 失败，未做任何切换", err)
		}
		if err := a.p.run(ctx, a.stagedRoot(st.Tag), "bash", filepath.Join(stagedDeploy, "scripts", "upgrade.sh"),
			st.Tag, "--from-staged", "--app-only", "--no-backup", "--no-preflight", "--no-health"); err != nil {
			return failSwitch(releaseupdate.CodeSwitchFailed, "新版本未能起来", err)
		}
		if err := a.promoteDeploy(st.Tag, stagedDeploy); err != nil {
			return failSwitch(releaseupdate.CodeSwitchFailed, "新版本已启动但部署文件落盘失败", err)
		}
		return nil
	}

	// 兼容旧 updater 留下的暂存任务：没有发布包目录时仍走 git 检出路径。
	// 新任务的 Prepare 不会再生成这种状态；它只用于平滑迁移。
	if err := a.checkout(ctx, st.Tag); err != nil {
		return failSwitch(releaseupdate.CodeSwitchFailed, "检出 "+st.Tag+" 失败，未做任何切换", err)
	}
	if err := a.bash(ctx, "upgrade.sh", st.Tag,
		"--from-staged", "--app-only", "--no-backup", "--no-preflight", "--no-health"); err != nil {
		return failSwitch(releaseupdate.CodeSwitchFailed, "新版本未能起来", err)
	}
	return nil
}

// backupDeploy 在切换前保存当前部署文件与 VERSION，供失败回滚。
func (a *agentPlatform) backupDeploy(tag string) error {
	backup := filepath.Join(a.p.DeployDir, ".update", "backup-"+tag)
	if err := os.RemoveAll(backup); err != nil {
		return err
	}
	if err := os.MkdirAll(backup, 0o755); err != nil {
		return err
	}
	skipState := map[string]bool{".env": true, "backups": true, ".update": true, ".release.staged": true}
	if err := copyTree(a.p.DeployDir, backup, skipState); err != nil {
		return fmt.Errorf("备份当前 deploy 失败: %w", err)
	}
	if err := copyFileMode(filepath.Join(a.p.RepoRoot, "VERSION"), filepath.Join(backup, "VERSION"), 0o644); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("备份 VERSION 失败: %w", err)
	}
	return nil
}

// promoteDeploy 把暂存包里的 deploy 运行时文件落回真实 deploy 目录。
// .env / backups / .update 是机器状态，不覆盖；旧文件已由 backupDeploy 备份。
func (a *agentPlatform) promoteDeploy(tag, stagedDeploy string) error {
	skip := map[string]bool{".env": true, "backups": true, ".update": true, ".release.staged": true}
	if err := copyTree(stagedDeploy, a.p.DeployDir, skip); err != nil {
		_ = a.restoreDeploy(tag)
		return fmt.Errorf("写入新 deploy 失败: %w", err)
	}
	if err := copyFileMode(filepath.Join(a.stagedRoot(tag), "VERSION"), filepath.Join(a.p.RepoRoot, "VERSION"), 0o644); err != nil {
		_ = a.restoreDeploy(tag)
		return fmt.Errorf("写入 VERSION 失败: %w", err)
	}
	// 真实目录里的暂存标记已不再需要；.release 已由 upgrade.sh 在暂存目录写好并复制过来。
	_ = os.Remove(filepath.Join(a.p.DeployDir, ".release.staged"))
	return nil
}

// restoreDeploy 把 promote 前的 deploy 文件恢复，供回滚使用。
func (a *agentPlatform) restoreDeploy(tag string) error {
	backup := filepath.Join(a.p.DeployDir, ".update", "backup-"+tag)
	if _, err := os.Stat(backup); err != nil {
		return nil
	}
	entries, err := os.ReadDir(a.p.DeployDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		switch e.Name() {
		case ".env", "backups", ".update":
			continue
		}
		if err := os.RemoveAll(filepath.Join(a.p.DeployDir, e.Name())); err != nil {
			return err
		}
	}
	if err := copyTree(backup, a.p.DeployDir, nil); err != nil {
		return err
	}
	if err := copyFileMode(filepath.Join(backup, "VERSION"), filepath.Join(a.p.RepoRoot, "VERSION"), 0o644); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Rollback 切回上一版镜像，只试一次。
//
// 优先用上一版的 **tag**（镜像通常还在，prune 保留最近几个）；不在本地了就按
// Capture 记下的镜像 ID 重新打一个 `revert-<job>` 的 tag。
//
// --expect-version 必须传上一版**自报的版本**：走兜底分支时 tag 是 `revert-<job>`，
// 拿它当期望值会让健康校验永远不通过 —— 于是"回滚其实成功了"被记成
// rollback_failed，把一次能自愈的事故升级成人工介入。
func (a *agentPlatform) Rollback(ctx context.Context, job *model.ReleaseUpdateJob, ref RollbackRef) error {
	imageID, wantVersion, err := releaseupdate.ParseImageRef(ref.Value)
	if err != nil {
		return failSwitch(releaseupdate.CodeRollbackUnavailable, "回退点记录不可解析", err)
	}
	rel, err := a.releaseInfo()
	if err != nil || rel.Image == "" {
		return failSwitch(releaseupdate.CodeRollbackUnavailable, "读不到 deploy/.release，无法确定镜像仓库", err)
	}
	repo := repoOf(rel.Image)

	rbTag := wantVersion
	if !a.p.DryRun && !a.imageExists(ctx, repo+":"+wantVersion) {
		// 上一版 tag 已不在：按镜像 ID 重新打 tag。名字里带 job 号，
		// 避免与真实发布 tag 混淆（它只活到下一次 prune）。
		rbTag = "revert-" + shortID(imageID)
		if err := a.p.run(ctx, "", "docker", "tag", imageID, repo+":"+rbTag); err != nil {
			return failSwitch(releaseupdate.CodeRollbackUnavailable, "回退镜像已被清理，无法自动回滚", err)
		}
	}

	// 回滚必须**整体**回退：镜像与编排同源。
	// 发布包更新没有 git 可 checkout，改用 promote 前的 deploy 文件备份。
	backup := filepath.Join(a.p.DeployDir, ".update", "backup-"+job.TargetTag)
	archiveUpdate := false
	if _, statErr := os.Stat(backup); statErr == nil {
		archiveUpdate = true
		if err := a.restoreDeploy(job.TargetTag); err != nil {
			return failSwitch(releaseupdate.CodeRollbackFailed, "回滚前无法恢复上一版 deploy 文件", err)
		}
	} else if err := a.checkout(ctx, wantVersion); err != nil {
		// 不能 Warn 后继续：工作区停在新 tag 时，回滚就是拿"旧镜像 + 新编排"
		// 重启 —— 2026-12-02 事故正是这么把一次可自愈的失败变成"回滚也失败"。
		// 宁可明确判失败让人介入，也不要制造一个"看起来回滚过"的中间态。
		return failSwitch(releaseupdate.CodeRollbackFailed,
			"回滚前无法把编排切回 "+wantVersion+"，放弃自动回滚（避免「旧镜像+新编排」）", err)
	}

	if err := a.bash(ctx, "upgrade.sh", rbTag,
		"--expect-version", wantVersion, "--app-only", "--no-backup", "--no-preflight"); err != nil {
		return failSwitch(releaseupdate.CodeRollbackFailed, "回滚切换也失败，请立即人工介入", err)
	}
	// 先把"跑的是哪一版"的记录还原回去，再还原工作区：
	// restoreCheckout 要按 .release 的 version 检出，顺序反了会检出到 revert-<id>。
	a.restoreRelease(job.ID)
	if !archiveUpdate {
		// 镜像回去了，工作区也要跟着回去（否则"工作区 = 运行版本"这条不变式留下一个反例）。
		a.restoreCheckout(ctx)
	}
	return nil
}

// ---- 暂存复核与回滚现场 ----

// VerifyStage 复核"库里的产物记录"与"磁盘上的暂存记录"一致。
//
// 生产有**两个**产物来源：DB 的 `staged_image`（prepare 写的）与磁盘的
// `deploy/.release.staged`（tag-release.sh 写的，也正是 upgrade.sh 真正读的那个）。
// 两者不一致的典型场景是"暂存期间又下了一次别的版本"或"人工删了文件"。
// 不校验就直接备份+切换，会白备份一次、再在 switch_failed 里失败。
func (a *agentPlatform) VerifyStage(ctx context.Context, job *model.ReleaseUpdateJob, st Stage) error {
	version, image, err := a.stagedImage()
	if err != nil {
		return failStage(releaseupdate.CodeStagedExpired,
			"暂存记录缺失（deploy/.release.staged 不见了），请重新下载", err)
	}
	if version != st.Tag {
		return failStage(releaseupdate.CodeStagedExpired,
			"暂存版本（"+version+"）与目标（"+st.Tag+"）不一致，请重新下载", nil)
	}
	if image != "" && st.Artifact != "" && image != st.Artifact {
		return failStage(releaseupdate.CodeStagedExpired,
			"暂存镜像与库里的记录不一致（可能被新一次下载覆盖），请重新下载", nil)
	}
	return nil
}

// rollbackReleasePath 是"回滚前的 .release"备份位置（按 job 隔离）。
//
// 按 job 命名而不是固定 `.release.bak`：两个任务并发（多机共库时的极端情况）
// 不会互相覆盖，排障时也能对上"是哪一次更新留下的现场"。
func (a *agentPlatform) rollbackReleasePath(jobID uint64) string {
	return filepath.Join(a.p.DeployDir, fmt.Sprintf(".release.rollback-%d", jobID))
}

// snapshotRelease 把当前 .release 存一份；失败只告警（不阻断更新）。
func (a *agentPlatform) snapshotRelease(jobID uint64) {
	if a.p.DryRun {
		return
	}
	src := filepath.Join(a.p.DeployDir, ".release")
	if _, err := os.Stat(src); err != nil {
		return // 没有 .release：这台机器不是通过 tag-release 发布的，回滚本来也没有依据
	}
	if err := copyFile(src, a.rollbackReleasePath(jobID)); err != nil {
		logger.L().Warn("备份 deploy/.release 失败（回滚后版本号可能不准）", zap.Error(err))
	}
}

// restoreRelease 用回滚前的备份覆盖 .release，并删掉备份。
//
// 必须在 restoreCheckout **之前**调用：后者按 .release 的 version 检出，
// 顺序反了会检出到 `revert-<id>`（那不是 tag）。
func (a *agentPlatform) restoreRelease(jobID uint64) {
	src := a.rollbackReleasePath(jobID)
	if _, err := os.Stat(src); err != nil {
		return // 没有备份不是错误：可能是人工回的滚，或这一步之前就失败了
	}
	if err := copyFile(src, filepath.Join(a.p.DeployDir, ".release")); err != nil {
		logger.L().Warn("还原 deploy/.release 失败（下次更新可能取到错误版本号）", zap.Error(err))
		return
	}
	_ = os.Remove(src)
}

// copyFile 复制文件（内容覆盖，权限 0644）。
func copyFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}

// SelfUpgrade 把运行中的执行器换成新镜像里的 `/app/server`。
//
// 为什么必须做：执行器与后端同源。切换完成后如果它还是旧二进制，
// 就进入"新版产物 + 旧版执行逻辑"的漂移；更糟的是 `AgentModeVersion` 一旦上调，
// 老执行器永远上报旧协议号 → `Evaluate` 永久 `agent_outdated`，
// 线上再也点不动更新，只能人工重装。
//
// 为什么 rename 而不是覆盖：Linux 允许 rename 覆盖正在运行的可执行文件
// （进程持有旧 inode，继续跑完），但不允许直接写它（ETXTBSY）。
//
// 失败只返回错误、由调用方记 Warn：更新本身已经成功，换不换执行器不该影响任务终态。
func (a *agentPlatform) SelfUpgrade(ctx context.Context, st Stage) error {
	if a.p.DryRun {
		logger.L().Info("DRY-RUN 将把执行器替换为新镜像里的 /app/server",
			zap.String("image", st.Artifact))
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("取自身路径失败: %w", err)
	}
	next := self + ".next"
	_ = os.Remove(next) // 上一次留下的半截文件

	// 从新镜像里抽二进制。`docker create` 只建容器不启动，避免跑起一个抢占端口的进程。
	cid, err := a.p.output(ctx, "", "docker", "create", st.Artifact)
	if err != nil {
		return fmt.Errorf("创建临时容器失败: %w", err)
	}
	defer func() {
		_ = a.p.run(context.WithoutCancel(ctx), "", "docker", "rm", "-f", cid)
	}()
	if err := a.p.run(ctx, "", "docker", "cp", cid+":/app/server", next); err != nil {
		return fmt.Errorf("从镜像抽取执行器失败: %w", err)
	}
	if err := os.Chmod(next, 0o755); err != nil {
		return fmt.Errorf("设置可执行位失败: %w", err)
	}
	// 换入前先自检：新二进制不可执行/架构不符时，绝不能覆盖正在工作的旧版本。
	// 否则 systemd 会陷入 203/EXEC 重启循环，管理台永久离线。
	vctx, vcancel := context.WithTimeout(ctx, 10*time.Second)
	verr := exec.CommandContext(vctx, next, "--version").Run()
	vcancel()
	if verr != nil {
		_ = os.Remove(next)
		return fmt.Errorf("新执行器自检失败（保留旧版本）: %w", verr)
	}
	if f, err := os.Open(next); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
	// 先留一份 .prev：替换后如果新版起不来，启动自检靠它救回来。
	if err := copyFile(self, self+".prev"); err != nil {
		logger.L().Warn("备份旧执行器失败（新版本异常时无法自动恢复）", zap.Error(err))
	}
	if err := os.Rename(next, self); err != nil {
		return fmt.Errorf("替换执行器二进制失败: %w", err)
	}
	logger.L().Info("执行器已替换为新版本（本进程退出后由 systemd 拉起新版）",
		zap.String("self", self), zap.String("image", st.Artifact))
	return nil
}

// appImageRepos 返回本项目应用镜像仓库集合（backend + 辅助服务）。
// 仓库名与 init-env.sh / compose 同一来源（.env），缺失时用脚本默认值。
func (a *agentPlatform) appImageRepos(rel releaseInfo) []string {
	set := make(map[string]bool)
	if rel.Image != "" {
		set[repoOf(rel.Image)] = true
	}
	envKV, _ := readKV(filepath.Join(a.p.DeployDir, ".env"))
	for _, item := range []struct{ key, def string }{
		{"LD_RUNNER_IMAGE", "lingdong-plugin-runner"},
		{"LD_CANVAS_WORKER_IMAGE", "lingdong-canvas-worker"},
	} {
		v := strings.TrimSpace(envKV[item.key])
		if v == "" {
			v = item.def
		}
		set[repoOf(v)] = true
	}
	out := make([]string, 0, len(set))
	for repo := range set {
		if repo != "" {
			out = append(out, repo)
		}
	}
	sort.Strings(out)
	return out
}

// composeProject 取当前部署的 compose project 名（从运行中的 backend 容器标签读取，兜底 lingdong-api）。
func (a *agentPlatform) composeProject(ctx context.Context) string {
	out, err := a.p.output(ctx, "", "docker", "ps", "-q", "--filter", "label=com.docker.compose.service=backend")
	if err == nil {
		for _, cid := range strings.Fields(out) {
			proj, ierr := a.p.output(ctx, "", "docker", "inspect", "-f",
				`{{index .Config.Labels "com.docker.compose.project"}}`, cid)
			if ierr == nil && strings.TrimSpace(proj) != "" {
				return strings.TrimSpace(proj)
			}
		}
	}
	return "lingdong-api"
}

// cleanupOldContainers 清理本项目内已退出/创建失败/死掉的应用容器。
// 只删除镜像仓库属于应用镜像的容器，绝不触碰 postgres/redis 等数据容器。
func (a *agentPlatform) cleanupOldContainers(ctx context.Context, project string, appRepos []string) {
	if project == "" {
		return
	}
	repoSet := make(map[string]bool, len(appRepos))
	for _, r := range appRepos {
		repoSet[r] = true
	}
	out, err := a.p.output(ctx, "", "docker", "ps", "-aq",
		"--filter", "label=com.docker.compose.project="+project)
	if err != nil || out == "" {
		return
	}
	for _, cid := range strings.Fields(out) {
		status, serr := a.p.output(ctx, "", "docker", "inspect", "-f", "{{.State.Status}}", cid)
		if serr != nil || strings.TrimSpace(status) == "running" {
			continue
		}
		image, ierr := a.p.output(ctx, "", "docker", "inspect", "-f", "{{.Config.Image}}", cid)
		if ierr != nil || !repoSet[repoOf(strings.TrimSpace(image))] {
			continue
		}
		if err := a.p.run(ctx, "", "docker", "rm", "-f", cid); err != nil {
			logger.L().Warn("清理旧应用容器失败（不影响本次更新）", zap.String("cid", cid), zap.Error(err))
		}
	}
}

// cleanupImageRepos 只保留 current/previous/active-staged 对应 tag，清理其余旧 tag。
func (a *agentPlatform) cleanupImageRepos(ctx context.Context, rel releaseInfo, stagedTag string) {
	keepTags := map[string]bool{rel.Version: true, rel.Previous: true}
	if stagedTag != "" {
		keepTags[stagedTag] = true
	}
	keepIDs := make(map[string]bool)
	for _, tag := range []string{rel.Version, rel.Previous, stagedTag} {
		if tag == "" {
			continue
		}
		if id := a.imageID(ctx, repoOf(rel.Image)+":"+tag); id != "" {
			keepIDs[id] = true
		}
	}
	if stagedTag != "" {
		if _, img, err := a.stagedImage(); err == nil && img != "" {
			if id := a.imageID(ctx, img); id != "" {
				keepIDs[id] = true
			}
		}
	}
	for _, repo := range a.appImageRepos(rel) {
		out, err := a.p.output(ctx, "", "docker", "images", repo, "--format", "{{.Tag}}")
		if err != nil || out == "" {
			continue
		}
		for _, tag := range strings.Fields(out) {
			if tag == "<none>" || keepTags[tag] {
				continue
			}
			if tag == "latest" {
				// 只有指向保留镜像 ID 的 latest 才有意义；旧 latest 一并移除避免误导。
				if id := a.imageID(ctx, repo+":latest"); id != "" && keepIDs[id] {
					continue
				}
			}
			if err := a.p.run(ctx, "", "docker", "rmi", repo+":"+tag); err != nil {
				logger.L().Warn("回收旧镜像失败（不影响本次更新）", zap.String("repo", repo), zap.String("tag", tag), zap.Error(err))
			}
		}
	}
}

// cleanupFiles 清理 .update 旧源码/备份与 .release.rollback-* 现场。
// keepStaged=true 时保留 .release.staged 对应版本的 .update 目录（供后续 apply）。
func (a *agentPlatform) cleanupFiles(keepStaged bool) {
	updateDir := filepath.Join(a.p.DeployDir, ".update")
	keepDir := ""
	if keepStaged {
		if kv, err := readKV(filepath.Join(a.p.DeployDir, ".release.staged")); err == nil {
			keepDir = strings.TrimSpace(kv["version"])
		}
	}
	if entries, err := os.ReadDir(updateDir); err == nil {
		for _, e := range entries {
			name := e.Name()
			if keepDir != "" && name == keepDir {
				continue
			}
			// 兜底清理（keepStaged）保留失败/回滚现场备份，避免删除人工恢复所需文件；
			// 成功清理（keepStaged=false）才连同 backup-* 一并清掉。
			if keepStaged && strings.HasPrefix(name, "backup-") {
				continue
			}
			if err := os.RemoveAll(filepath.Join(updateDir, name)); err != nil {
				logger.L().Warn("清理 .update 旧目录失败", zap.String("name", name), zap.Error(err))
			}
		}
	}
	if !keepStaged {
		if entries, err := os.ReadDir(a.p.DeployDir); err == nil {
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".release.rollback-") {
					_ = os.Remove(filepath.Join(a.p.DeployDir, e.Name()))
				}
			}
		}
	}
}

// PruneImages 成功更新后的资源清理：旧容器、旧镜像 tag、悬空镜像、构建缓存与磁盘旧产物。
// 只在更新成功落终态后调用；失败/回滚路径保留旧镜像与现场。
func (a *agentPlatform) PruneImages(ctx context.Context) {
	if a.p.DryRun {
		logger.L().Info("DRY-RUN 将回收旧镜像/容器/旧更新文件")
		return
	}
	rel, err := a.releaseInfo()
	if err != nil || rel.Image == "" {
		return
	}
	// 成功时 .release.staged 已删除；若仍存在则保留其暂存 tag。
	stagedTag := ""
	if _, img, e := a.stagedImage(); e == nil && img != "" && repoOf(img) == repoOf(rel.Image) {
		if i := strings.LastIndex(img, ":"); i > 0 {
			stagedTag = img[i+1:]
		}
	}
	repos := a.appImageRepos(rel)
	project := a.composeProject(ctx)
	a.cleanupOldContainers(ctx, project, repos)
	a.cleanupImageRepos(ctx, rel, stagedTag)
	if os.Getenv("LD_PRUNE_DANGLING") != "0" {
		if err := a.p.run(ctx, "", "docker", "image", "prune", "-f", "--filter", "dangling=true"); err != nil {
			logger.L().Warn("清理悬空镜像失败（不影响本次更新）", zap.Error(err))
		}
	}
	if hours := builderPruneHours(); hours > 0 {
		if err := a.p.run(ctx, "", "docker", "builder", "prune", "-f", "--filter", "until="+strconv.Itoa(hours)+"h"); err != nil {
			logger.L().Warn("清理构建缓存失败（不影响本次更新）", zap.Error(err))
		}
	}
	a.cleanupFiles(false)
}

// CleanupStale 兜底清理：启动/每次 Prepare 前清理非 current/previous/active-staged 的旧资源与旧文件。
func (a *agentPlatform) CleanupStale(ctx context.Context) {
	if a.p.DryRun {
		return
	}
	rel, err := a.releaseInfo()
	if err != nil || rel.Image == "" {
		return
	}
	stagedTag := ""
	if kv, e := readKV(filepath.Join(a.p.DeployDir, ".release.staged")); e == nil {
		stagedTag = strings.TrimSpace(kv["version"])
	}
	repos := a.appImageRepos(rel)
	a.cleanupOldContainers(ctx, a.composeProject(ctx), repos)
	a.cleanupImageRepos(ctx, rel, stagedTag)
	a.cleanupFiles(true)
}

func builderPruneHours() int {
	raw := strings.TrimSpace(os.Getenv("LD_BUILDER_PRUNE_HOURS"))
	if raw == "" {
		return 168
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 168
	}
	return n
}

// ---- 小工具 ----

// newestDump 返回目录里最新的 pg_dump 产物。
//
// backup.sh 不打印产物路径（它只打日志），所以按修改时间取最新一个：
// 依赖"刚跑完的那次是最新的"，而不是去解析日志文案。
func newestDump(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	type item struct {
		path string
		mod  int64
	}
	var dumps []item
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".dump") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		dumps = append(dumps, item{path: filepath.Join(dir, e.Name()), mod: info.ModTime().UnixNano()})
	}
	if len(dumps) == 0 {
		return ""
	}
	sort.Slice(dumps, func(i, j int) bool { return dumps[i].mod > dumps[j].mod })
	return dumps[0].path
}

// shortID 从 `sha256:abcd...` 里取 12 位短号（与 docker 展示口径一致）。
func shortID(imageID string) string {
	s := imageID
	if _, rest, ok := strings.Cut(s, ":"); ok {
		s = rest
	}
	if len(s) > 12 {
		s = s[:12]
	}
	return s
}
