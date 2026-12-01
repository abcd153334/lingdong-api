package releaseupdate

import (
	"lingdong-api/internal/model"
)

// 对外阶段（管理台只认这一个字段，前端不再自己拼）。
//
// 为什么要在后端算：状态集合（queued/fetching/building/…）是 agent 与后端的契约，
// 让前端再维护一份映射表，等于同一事实两处表达 —— 后端加一个状态，旧页面就落到
// "未知原因"。这里把"状态 + 清单 + 更新程序在线"合成一个 phase，前端只做渲染。
const (
	PhaseOff            = "off"             // 没启用更新检查
	PhaseBlocked        = "blocked"         // 想更新但被规则挡住（清单/程序/版本号）
	PhaseIdle           = "idle"            // 已是最新
	PhaseAvailable      = "available"       // 有新版本可下载
	PhasePreparing      = "preparing"       // 下载/构建镜像
	PhaseReady          = "ready"           // 已就绪，等重启
	PhaseApplying       = "applying"        // 备份/切换/校验
	PhaseFailed         = "failed"          // 上一次失败
	PhaseRolledBack     = "rolled_back"     // 上一次自动回滚
	PhaseManualRequired = "manual_required" // 需要人工处理
	// PhaseUnchecked 还没有任何一次成功的检查结论（刚起、非 leader 副本、清单地址刚改）。
	//
	// 它必须与 PhaseIdle 分开：把"不知道"显示成"已是最新"，是这个功能里
	// 最危险的一类静默错误 —— 方向恰好是"让人以为不需要升级"。
	PhaseUnchecked = "unchecked"
	// PhasePublishing 清单自己说"正在发布"（镜像可能还没推完）。
	PhasePublishing = "publishing"
)

// 进度阶段（决定进度条旁的一句话，不参与任何判断）。
const (
	StagePrepare = "prepare"
	StageBackup  = "backup"
	StageRestart = "restart"
	StageVerify  = "verify"
)

// 不能更新的原因。与历史字段 `update.blocked_reason` 的取值逐字一致（旧前端还在读）。
const (
	ReasonNone           = ""
	ReasonAlreadyRunning = "already_running"
	ReasonNotConfigured  = "not_configured"
	ReasonManifestError  = "manifest_error"
	// ReasonManifestRegression：清单抓到了，但版本比本库见过的最高版本还旧。
	// 多半是 CDN 缓存（实测 raw 源曾连续十几分钟回旧清单），也可能是清单被改回旧值。
	// 绝不能当成"已是最新" —— 那等于把回退伪装成正常。
	ReasonManifestRegression = "manifest_regression"
	ReasonVersionUnparsable  = "version_unparsable"
	ReasonNoUpdate           = "no_update"
	ReasonAgentOffline       = "agent_offline"
	ReasonAgentOutdated      = "agent_outdated"
	// ReasonUnchecked 还没检查过；ReasonPublishing 清单显示正在发布。
	ReasonUnchecked  = "unchecked"
	ReasonPublishing = "publishing"
)

// AgentModeVersion 是支持"下载/重启分两步"的更新程序版本。
//
// 版本号是脚本里的整数（ld-updater.sh 的 AGENT_VERSION）。低于它的 agent 收到
// prepare 任务会按老流程一路切到底 —— 用户以为只下载了，实际已经重启，所以必须挡住。
const AgentModeVersion = 2

// EvalInput 是判定所需的全部事实。全部来自已有查询，不额外访问数据库/网络。
type EvalInput struct {
	Configured  bool // 清单地址已配置（含出厂默认）
	ManifestErr bool // 本次抓取失败
	// ManifestRegressed 为 true 表示本次抓到的版本低于水位（见 ObserveLatest）。
	ManifestRegressed bool
	Comparable        bool // 当前版本是可比较的版本号
	AgentOnline       bool
	// AgentModeReady 为 false 表示更新程序太旧，不认识 prepare/apply 两段式。
	AgentModeReady  bool
	UpdateAvailable bool
	Active          *model.ReleaseUpdateJob
	Last            *model.ReleaseUpdateJob
	// LatestTag 是清单里的最新 tag，用来判断"暂存的版本是否已被取代"。
	LatestTag string
	// Checked 表示"有过一次成功的检查结论"（本进程缓存或库里落库的快照）。
	Checked bool
	// ManifestPublishing 表示清单声明本次发布还在进行中。
	ManifestPublishing bool
}

// View 是一次判定的结果：阶段 + 原因 + 进度。
type View struct {
	Phase   string
	Reason  string
	Stage   string
	Percent int
	// Stale 只在 PhaseReady 时有意义：暂存的版本已经不是清单里的最新版本。
	Stale bool
}

// Evaluate 是**唯一**的阶段判定入口。
func Evaluate(in EvalInput) View {
	if !in.Configured {
		return View{Phase: PhaseOff, Reason: ReasonNotConfigured}
	}

	// 进行中的任务优先：此时"要不要更新"已经不是问题，用户要看的是进度。
	if in.Active != nil {
		return activeView(in.Active, in.LatestTag)
	}

	if in.ManifestErr {
		return View{Phase: PhaseBlocked, Reason: ReasonManifestError}
	}

	// 清单说"正在发布"：镜像可能还没推完。它既不是"已是最新"也不是"可以更新"，
	// 必须有独立表达 —— 否则发布窗口里界面显示"已是最新"，看起来像发版没生效。
	if in.ManifestPublishing {
		return View{Phase: PhasePublishing, Reason: ReasonPublishing}
	}

	// 清单退版本：先于"有没有更新"判断。若把它漏下去，`UpdateAvailable=false`
	// 会让界面显示"已是最新"，而这正是回退最危险的伪装。
	if in.ManifestRegressed {
		return View{Phase: PhaseBlocked, Reason: ReasonManifestRegression}
	}

	// 从来没有一次成功的检查：刚启动、非 leader 副本、清单地址刚改过。
	// 这时唯一正确的表达是"还没检查"，而不是"已是最新"。
	if !in.Checked {
		return View{Phase: PhaseUnchecked, Reason: ReasonUnchecked}
	}

	// 上一次的失败要先说：用户点过更新、它失败了，把界面切回"可更新"等于装作没发生。
	if in.Last != nil {
		switch in.Last.Status {
		case StatusFailed:
			return View{Phase: PhaseFailed}
		case StatusRolledBack:
			return View{Phase: PhaseRolledBack}
		case StatusManualNeeded:
			return View{Phase: PhaseManualRequired}
		}
	}

	// 版本不可比（镜像自称 dev/unknown，或版本形状非法）必须先于 UpdateAvailable：
	// `IsNewer` 在不可比时返回 (false,false)，UpdateAvailable 已经是 false，
	// 把它写在下面那个 switch 里永远进不去 —— 于是 dev 镜像一律显示"已是最新"。
	if !in.Comparable {
		return View{Phase: PhaseBlocked, Reason: ReasonVersionUnparsable}
	}

	if in.UpdateAvailable {
		switch {
		case !in.AgentOnline:
			return View{Phase: PhaseBlocked, Reason: ReasonAgentOffline}
		case !in.AgentModeReady:
			return View{Phase: PhaseBlocked, Reason: ReasonAgentOutdated}
		}
		return View{Phase: PhaseAvailable}
	}

	// 没有新版本：即使更新程序离线也不算"被挡住"，因为此刻不需要它。
	return View{Phase: PhaseIdle, Reason: ReasonNoUpdate}
}

// activeView 把进行中的任务翻成 phase + 归一化进度。
//
// 归一化在**后端**做：prepare 与 apply 两段的原始进度是同一根 0-100 的刻度
// （prepare 到 60、apply 从 65 起）。让前端按阈值换算，等于把脚本的里程碑
// 再复制一份到浏览器里。这里按阶段切开，前端只画 0-100。
func activeView(job *model.ReleaseUpdateJob, latestTag string) View {
	switch job.Status {
	case StatusStaged:
		return View{
			Phase:   PhaseReady,
			Stage:   StageRestart,
			Percent: 100,
			Stale:   latestTag != "" && latestTag != job.TargetTag,
		}
	case StatusQueued, StatusFetching, StatusBuilding:
		// 排队中的 apply 不属于"准备"：镜像早就下好了，它在等 agent 领取去重启。
		if job.Status == StatusQueued && job.Mode == ModeApply {
			return View{Phase: PhaseApplying, Stage: StageBackup, Percent: 0}
		}
		stage, pct := ProgressOf(job)
		return View{Phase: PhasePreparing, Stage: stage, Percent: pct}
	case StatusBackingUp, StatusSwitching, StatusRollingBack, StatusVerifying:
		stage, pct := ProgressOf(job)
		return View{Phase: PhaseApplying, Stage: stage, Percent: pct}
	}
	// 兜底：未知状态仍按"进行中"呈现，绝不显示成"已是最新"。
	return View{Phase: PhasePreparing, Stage: StagePrepare}
}

// ProgressOf 把原始 progress（同一根 0-100 的刻度：prepare 到 60、apply 从 65 起）
// 归一化到"当前阶段内的 0-100"。
//
// 两处复用：/release 的快照与 /update/current 的 2 秒轮询。如果只在一处归一化，
// 另一处就得让前端再换算一遍 —— 那正是要消掉的第二真相源。
func ProgressOf(job *model.ReleaseUpdateJob) (stage string, percent int) {
	p := int(job.Progress)
	switch job.Status {
	case StatusQueued, StatusFetching, StatusBuilding:
		if job.Status == StatusQueued && job.Mode == ModeApply {
			return StageBackup, 0
		}
		return StagePrepare, scale(p, 0, 60)
	case StatusBackingUp:
		return StageBackup, scale(p, 65, 75)
	case StatusSwitching, StatusRollingBack:
		return StageRestart, scale(p, 75, 90)
	case StatusVerifying:
		return StageVerify, scale(p, 90, 100)
	case StatusStaged:
		return StageRestart, 100
	}
	return StagePrepare, scale(p, 0, 60)
}

// scale 把 [lo,hi] 区间内的原始进度映射到 0-100，并夹紧。
func scale(p, lo, hi int) int {
	if hi <= lo {
		return 0
	}
	v := (p - lo) * 100 / (hi - lo)
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}
