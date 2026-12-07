package upgrader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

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
	for _, line := range strings.Split(string(raw), "\n") {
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
	commit, err := a.p.fetchTag(ctx, job.TargetTag)
	if err != nil {
		return Stage{}, err
	}
	if err := assertCommitMatches(commit, job.TargetCommit); err != nil {
		return Stage{}, err
	}
	if err := a.p.assertCleanWorktree(ctx); err != nil {
		return Stage{}, err
	}
	if err := checkDisk(a.dockerRoot(ctx), minFreeGBAgent); err != nil {
		return Stage{}, err
	}

	// 从这里开始工作区被动过：无论后面哪一步失败，都要还原到运行版本。
	if err := a.checkout(ctx, job.TargetTag); err != nil {
		return Stage{}, failStage(releaseupdate.CodeCheckoutFailed, "检出 "+job.TargetTag+" 失败", err)
	}
	done := false
	defer func() {
		if !done {
			a.restoreCheckout(ctx)
		}
	}()

	// preflight.sh 自身会幂等补齐旧 .env 的新增必填键（旧版 updater 没有 init 阶段，
	// 但检出的目标 tag 会带上这个迁移逻辑；例如 v2.9.8 的 LD_IMAGE）。
	if err := a.bash(ctx, "preflight.sh"); err != nil {
		return Stage{}, failStage(releaseupdate.CodePreflightFailed, "环境体检未通过，未做任何切换", err)
	}
	// --pull：优先用 GHCR 上的发布镜像（几十秒），拉不到才本地构建（3–8 分钟）。
	// 生产的宿主通常没有 Go/pnpm 工具链，本地构建只是兜底。
	if err := a.bash(ctx, "tag-release.sh", job.TargetTag, "--pull", "--stage"); err != nil {
		// 超时与真正的构建失败必须分开：前者换个时间重试有意义，后者要看构建输出。
		// 文案也要分开 —— 界面上 message 优先于 FAIL_HINT。
		code := releaseupdate.CodeBuildFailed
		msg := "更新包准备失败（拉取与本地构建都失败），未做任何切换"
		if errors.Is(err, context.DeadlineExceeded) {
			code = releaseupdate.CodeBuildTimeout
			msg = "更新包准备超时（下载或构建超过 15 分钟），未做任何切换，可重试"
		}
		return Stage{}, failStage(code, msg, err)
	}
	done = true

	// 只下载不应用时，把工作区还原成运行版本：用户可能几小时后才点"重启"，
	// 中间这段时间"工作区 = 运行版本"必须成立（手工执行任何 deploy 脚本都靠它）。
	if job.Mode == releaseupdate.ModePrepare {
		a.restoreCheckout(ctx)
	}

	version, image, err := a.stagedImage()
	if err != nil {
		return Stage{}, failStage(releaseupdate.CodeBuildFailed, "缺少 deploy/.release.staged（暂存未落盘）", err)
	}
	if version != job.TargetTag || image == "" {
		return Stage{}, failStage(releaseupdate.CodeBuildFailed,
			"暂存记录与目标不一致：staged="+version+"，目标="+job.TargetTag, nil)
	}
	return Stage{Tag: job.TargetTag, Commit: commit, Artifact: image}, nil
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
	// apply 是另一个进程的另一次执行：暂存期间工作区已被还原，这里要重新检出。
	if err := a.checkout(ctx, st.Tag); err != nil {
		return failSwitch(releaseupdate.CodeSwitchFailed, "检出 "+st.Tag+" 失败，未做任何切换", err)
	}
	if err := a.bash(ctx, "upgrade.sh", st.Tag,
		"--from-staged", "--app-only", "--no-backup", "--no-preflight", "--no-health"); err != nil {
		return failSwitch(releaseupdate.CodeSwitchFailed, "新版本未能起来", err)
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
	// 生产事故（2026-12-02）：一键更新失败后回滚，工作区还停在新 tag，
	// 于是拿"新编排 + 旧镜像"重启 —— 编排里的 DB 地址/环境与旧镜像不匹配，
	// 容器进崩溃循环，而库里的结论是 rollback_failed。
	if err := a.checkout(ctx, wantVersion); err != nil {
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
	// 镜像回去了，工作区也要跟着回去（否则"工作区 = 运行版本"这条不变式留下一个反例）。
	a.restoreCheckout(ctx)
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

// PruneImages 回收旧镜像，只保留"还可能被用到"的几个。
//
// 为什么必须做：每版镜像 1–2GB，而磁盘阈值是 12GB（checks.go:19）。不回收的话
// 十几次更新后必然撞上 `disk_low` —— 而那时连回滚都可能因为磁盘满而失败。
// 旧 shell 实现有 prune_images，重写时漏了（审计发现的 B7）。
//
// 保留集合（缺一个都会出事）：
//   - 当前版本：正在跑，删了 `docker tag` 都来不及；
//   - .release 的 previous：下一次回滚的唯一目标；
//   - staged_image：已下载、等用户点"重启并安装"，删了要重下几十分钟；
//   - 最近 2 个 tag：给人手工排查/回退的余量。
//
// 只在**更新成功之后**调用：失败/回滚路径正需要旧镜像。
func (a *agentPlatform) PruneImages(ctx context.Context) {
	if a.p.DryRun {
		logger.L().Info("DRY-RUN 将回收旧镜像")
		return
	}
	rel, err := a.releaseInfo()
	if err != nil || rel.Image == "" {
		return
	}
	repo := repoOf(rel.Image)
	out, err := a.p.output(ctx, "", "docker", "images", repo, "--format", "{{.Tag}}")
	if err != nil || out == "" {
		return
	}
	// 暂存镜像的 tag 也要保留（它可能不是当前版本）。
	stagedTag := ""
	if _, img, e := a.stagedImage(); e == nil && img != "" && repoOf(img) == repo {
		if i := strings.LastIndex(img, ":"); i > 0 {
			stagedTag = img[i+1:]
		}
	}
	keep := map[string]bool{rel.Version: true, rel.Previous: true, "latest": true}
	if stagedTag != "" {
		keep[stagedTag] = true
	}

	// docker images 默认按创建时间倒序：前两个非保留项就是"最近两版"，留着。
	spare := 2
	for _, tag := range strings.Fields(out) {
		if keep[tag] {
			continue
		}
		if spare > 0 {
			spare--
			continue
		}
		if err := a.p.run(ctx, "", "docker", "rmi", repo+":"+tag); err != nil {
			// 删不掉不是失败：镜像可能正被一个已停止的容器引用。
			logger.L().Warn("回收旧镜像失败（不影响本次更新）", zap.String("tag", tag), zap.Error(err))
		}
	}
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
