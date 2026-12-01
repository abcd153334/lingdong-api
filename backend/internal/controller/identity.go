package controller

import (
	"runtime/debug"
	"strings"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/service/releasecheck"
)

// 运行身份（version / commit / dirty）的**唯一**解析点。
//
// 为什么需要它：同一个二进制在不同构建方式下能拿到的版本事实并不一样 ——
//   - 发布镜像：`.dockerignore` 排除了 `**/.git`，构建期读不到 VCS 信息，
//     版本号只能靠 `backend.Dockerfile` 的 `-X controller.Version=${VERSION}` 注入；
//   - 本地 `go build`（`scripts/dev-up.ps1` 用 `go run`）：不传 `-ldflags`，但 Go 1.18+ 会**自动**
//     把 `vcs.revision` / `vcs.modified` 写进二进制，`debug.ReadBuildInfo()` 就能读到。
//
// 旧实现只认 `Version` 这个变量，于是本地永远报源码字面量 `v2.3.0`：
// 明明跑的是 v2.4.0 的代码，界面上却"永远有新版本"，更新完还提示有新版本。
// 现在两条来源在这里归一，其余任何地方都只读本函数的结果。
//
// 判据是**不可变标识优先**：先比 commit（精确），再退回版本号（有序）。
// tag 只是别名，可能被移动；commit 不会。
const (
	// IdentitySourceLD：-X 注入的正式发布 tag。
	IdentitySourceLD = "ldflags"
	// IdentitySourceVCS：Go 构建期 stamping（本地 dev 构建）。
	IdentitySourceVCS = "vcs"
	// IdentitySourceNil：两个来源都没有 —— 这个二进制的版本不可信。
	IdentitySourceNil = "none"
)

// Identity 是一次运行的身份事实。
type Identity struct {
	// Version 是展示与排序用的版本串：v2.4.1 / dev+180b1bd / unknown。
	Version string
	// Commit 是完整提交号（拿不到时为空），用于"是否同一份代码"的精确认定。
	Commit string
	// Dirty 表示构建时工作区有未提交改动（只可能来自本地构建）。
	Dirty bool
	// Source 说明 Version 是从哪来的，排障时一眼看出"这个版本号可不可信"。
	Source string
}

// vcsRev / vcsDirty 只在进程启动时读一次：buildinfo 是不可变的，反复解析没有意义。
var vcsRev, vcsDirty = func() (revision string, modified bool) {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "", false
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			revision = strings.TrimSpace(s.Value)
		case "vcs.modified":
			modified = strings.EqualFold(strings.TrimSpace(s.Value), "true")
		}
	}
	return revision, modified
}()

// devVersion 把提交号渲染成本地构建的展示版本。
func devVersion(rev string, dirty bool) string {
	short := rev
	if len(short) > 7 {
		short = short[:7]
	}
	v := "dev+" + short
	if dirty {
		v += "-dirty"
	}
	return v
}

// CurrentIdentity 返回本次运行的身份。
//
// Source 的判定**只看 Version 的形状**，不依赖 buildinfo 是否存在：
// 测试要能把版本固定成任意值并断言行为，而 buildinfo 取决于"测试二进制是谁编的"。
// commit/dirty 仍然来自 buildinfo（拿不到就留空，不影响判定）。
func CurrentIdentity() Identity {
	v := strings.TrimSpace(Version)

	switch {
	case v == "":
		// 没注入也没初始化：有 buildinfo 就用它，否则承认"不知道"。
		if vcsRev != "" {
			return Identity{Version: devVersion(vcsRev, vcsDirty), Commit: vcsRev, Dirty: vcsDirty, Source: IdentitySourceVCS}
		}
		return Identity{Version: "unknown", Source: IdentitySourceNil}
	case releasecheck.ValidVersion(v):
		// 正式发布：-X 注入的 tag（也用 `v2.4.1-3-gabc` 这种 describe 输出）。
		return Identity{Version: v, Commit: vcsRev, Dirty: vcsDirty, Source: IdentitySourceLD}
	case strings.HasPrefix(v, "dev"):
		return Identity{Version: v, Commit: vcsRev, Dirty: vcsDirty, Source: IdentitySourceVCS}
	default:
		return Identity{Version: v, Commit: vcsRev, Dirty: vcsDirty, Source: IdentitySourceNil}
	}
}

// 让 `main.go` 里那句启动横幅也能看到解析后的版本，而不必改调用点。
// 只在 Version 为空时兜底：显式注入的值（-X）在 init 之前就已经就位，不会被覆盖。
func init() {
	if strings.TrimSpace(Version) == "" {
		Version = CurrentIdentity().Version
	}
}

// isDevLike 报告当前进程是否运行在开发/测试环境。
//
// 只用于**文案分流**（"装更新程序"该给 ld.sh updater 还是 scripts/dev.ps1），
// 不参与任何权限或安全判断 —— 那种判据必须落在服务端事实（执行器种类）上，
// 而不是一个可以被改写的环境变量。
func isDevLike() bool {
	switch strings.ToLower(strings.TrimSpace(conf.EnvConfig().AppEnv)) {
	case "dev", "test":
		return true
	}
	return false
}
