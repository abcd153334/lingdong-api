package upgrader

import (
	"context"
	"strings"

	"go.uber.org/zap"

	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/releasecheck"
	"lingdong-api/internal/service/releaseupdate"
)

// git 在仓库根执行一条 git 命令（输出直接进日志）。
func (p *Params) git(ctx context.Context, args ...string) error {
	full := append([]string{"-C", p.RepoRoot}, args...)
	return p.run(ctx, "", "git", full...)
}

// gitOut 在仓库根执行一条 git 命令并返回 stdout。
func (p *Params) gitOut(ctx context.Context, args ...string) (string, error) {
	full := append([]string{"-C", p.RepoRoot}, args...)
	return p.output(ctx, "", "git", full...)
}

// assertTag 校验 tag 形状。
//
// 复用 releasecheck.ValidTag，**不在这里再写一遍正则**：tag 会被拼进
// `git checkout refs/tags/<tag>` 与镜像名，形状校验是安全边界，只能有一处。
// 历史上三个实现各写一遍，其中 shell 版比后端更严，会把 `v2.5.0-rc-1` 判成非法。
func assertTag(tag string) error {
	if !releasecheck.ValidTag(tag) {
		return failStage(releaseupdate.CodeTagInvalid, "目标版本格式不合法（应为 vX.Y.Z）", nil)
	}
	return nil
}

// fetchTag 拉取远端并解析 tag 指向的提交。
//
// 这是"准备"的第一步，两侧完全一样：先确认远端真的有这个 tag，拿到它的 commit，
// 与发布清单声明的 commit 对齐，再让各平台去干真正的重活。
func (p *Params) fetchTag(ctx context.Context, tag string) (string, error) {
	// --force：tag 可以被移动（重建同名 tag 是常见操作）。不带 force 时
	// `git fetch` 会直接拒绝更新，于是失败码变成 fetch_failed —— 而真正的事实是
	// "tag 被移动过"，那个判据在 assertCommitMatches 里，必须让它有机会跑。
	if err := p.git(ctx, "fetch", "--tags", "--prune", "--force", "origin"); err != nil {
		// 本地开发常常没有 origin、或者离线，而目标 tag 可能早就存在
		// （手工 `git tag vX` 打的那种）。这时"拉不到远端"不代表"这版装不了"，
		// 直接失败会把"本地验证更新"变成必须先联网的动作。
		//
		// 只对 dev 放宽：生产必须看到远端，否则可能装到一个本地残留的同名旧 tag。
		if p.Kind == releaseupdate.ExecutorDev {
			if c, e := p.gitOut(ctx, "rev-parse", "-q", "--verify", "refs/tags/"+tag+"^{commit}"); e == nil && c != "" {
				logger.L().Warn("拉取远端失败，改用本地已有的 tag（dev）",
					zap.String("tag", tag), zap.String("commit", c), zap.Error(err))
				return c, nil
			}
		}
		return "", failStage(releaseupdate.CodeFetchFailed, "拉取远端失败（网络或凭据）", err)
	}
	commit, err := p.gitOut(ctx, "rev-parse", "-q", "--verify", "refs/tags/"+tag+"^{commit}")
	if err != nil {
		return "", failStage(releaseupdate.CodeFetchFailed, "解析 tag 指向的提交失败", err)
	}
	if commit == "" {
		return "", failStage(releaseupdate.CodeTagNotFound, "远端没有这个 tag", nil)
	}
	return commit, nil
}

// assertCommitMatches 核对 tag 指向的提交与清单声明的一致。
//
// 只做前缀比较：清单里可能是完整 40 位，也可能被截成 7 位短号。
// 空值跳过 —— 清单没声明 commit 时不该拦人（那是清单格式问题，不是版本问题）。
func assertCommitMatches(got, want string) error {
	if want == "" || got == "" {
		return nil
	}
	if strings.HasPrefix(got, want) || strings.HasPrefix(want, got) {
		return nil
	}
	return failStage(releaseupdate.CodeCommitMismatch, "tag 指向的提交与发布清单不一致", nil)
}

// assertCleanWorktree 拒绝在有未提交改动的工作区上更新。
//
// 为什么必须拒绝：本地更新会 `git switch --detach` 到目标 tag，未提交的改动
// 要么被带走（构建出"目标 tag + 别人的半成品"），要么被 checkout 覆盖（丢工作）。
// 两种结果都比"拒绝更新"更坏。
func (p *Params) assertCleanWorktree(ctx context.Context) error {
	out, err := p.gitOut(ctx, "status", "--porcelain", "-uall")
	if err != nil {
		return failStage(releaseupdate.CodeCheckoutFailed, "检查工作区状态失败", err)
	}
	if out == "" {
		return nil
	}
	return failStage(releaseupdate.CodeDirtyWorktree,
		"有未提交的改动：先 git stash -u 或提交后再更新", nil)
}
