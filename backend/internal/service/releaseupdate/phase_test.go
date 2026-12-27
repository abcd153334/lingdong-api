package releaseupdate

import (
	"testing"

	"lingdong-api/internal/model"
)

func job(status string, mode string, progress int, tag string) *model.ReleaseUpdateJob {
	return &model.ReleaseUpdateJob{
		Status: status, Mode: mode, Progress: int16(progress), TargetTag: tag,
	}
}

// TestEvaluatePhases 守住"阶段只在一处判定"。
//
// 这些分支以前分散在前端（STAGES/TERMINAL）与后端（blocked_reason switch）两处，
// 加一个状态就会漏掉一边。现在全部收敛到这里，改规则必须改这张表。
func TestEvaluatePhases(t *testing.T) {
	cases := []struct {
		name   string
		in     EvalInput
		phase  string
		reason string
		stage  string
		pct    int
		stale  bool
	}{
		{
			name:  "未配置清单",
			in:    EvalInput{Configured: false},
			phase: PhaseOff, reason: ReasonNotConfigured,
		},
		{
			// 刚启动 / 非 leader 副本 / 清单地址刚改：必须说"还没检查"，
			// 而不是"已是最新" —— 后者会让人以为不需要升级。
			name:  "还没检查过",
			in:    EvalInput{Configured: true},
			phase: PhaseUnchecked, reason: ReasonUnchecked,
		},
		{
			// 发布窗口（镜像已推/未推完）：既不是最新也不是可更新。
			name:  "清单显示正在发布",
			in:    EvalInput{Configured: true, Checked: true, ManifestPublishing: true},
			phase: PhasePublishing, reason: ReasonPublishing,
		},
		{
			name:  "清单抓取失败",
			in:    EvalInput{Configured: true, Checked: true, ManifestErr: true},
			phase: PhaseBlocked, reason: ReasonManifestError,
		},
		{
			name:  "有新版本但更新程序离线",
			in:    EvalInput{Configured: true, Checked: true, Comparable: true, AgentOnline: false, UpdateAvailable: true},
			phase: PhaseBlocked, reason: ReasonAgentOffline,
		},
		{
			name:  "有新版本但更新程序太旧",
			in:    EvalInput{Configured: true, Checked: true, Comparable: true, AgentOnline: true, AgentModeReady: false, UpdateAvailable: true},
			phase: PhaseBlocked, reason: ReasonAgentOutdated,
		},
		{
			name:  "可下载",
			in:    EvalInput{Configured: true, Checked: true, Comparable: true, AgentOnline: true, AgentModeReady: true, UpdateAvailable: true},
			phase: PhaseAvailable,
		},
		{
			name:  "已是最新（更新程序离线也不算被挡）",
			in:    EvalInput{Configured: true, Checked: true, Comparable: true, AgentOnline: false},
			phase: PhaseIdle, reason: ReasonNoUpdate,
		},
		{
			name:  "下载中：进度按 prepare 段归一化",
			in:    EvalInput{Configured: true, Checked: true, Active: job(StatusBuilding, ModePrepare, 30, "v2.4.0")},
			phase: PhasePreparing, stage: StagePrepare, pct: 50,
		},
		{
			name:  "备份中：进度按 apply 段归一化",
			in:    EvalInput{Configured: true, Checked: true, Active: job(StatusBackingUp, ModeApply, 70, "v2.4.0")},
			phase: PhaseApplying, stage: StageBackup, pct: 50,
		},
		{
			name:  "已就绪",
			in:    EvalInput{Configured: true, Checked: true, Active: job(StatusStaged, ModePrepare, 100, "v2.4.0"), LatestTag: "v2.4.0"},
			phase: PhaseReady, stage: StageRestart, pct: 100,
		},
		{
			name:  "已就绪但清单有更新版本",
			in:    EvalInput{Configured: true, Checked: true, Active: job(StatusStaged, ModePrepare, 100, "v2.4.0"), LatestTag: "v2.4.1"},
			phase: PhaseReady, stage: StageRestart, pct: 100, stale: true,
		},
		{
			name:  "上次失败优先于可更新",
			in:    EvalInput{Configured: true, Checked: true, Comparable: true, AgentOnline: true, AgentModeReady: true, UpdateAvailable: true, Last: job(StatusFailed, ModeOneshot, 100, "v2.4.0")},
			phase: PhaseFailed,
		},
		{
			name:  "上次回滚",
			in:    EvalInput{Configured: true, Checked: true, Last: job(StatusRolledBack, ModeOneshot, 100, "v2.4.0")},
			phase: PhaseRolledBack,
		},
		{
			name:  "需人工处理",
			in:    EvalInput{Configured: true, Checked: true, Last: job(StatusManualNeeded, ModeOneshot, 100, "v2.4.0")},
			phase: PhaseManualRequired,
		},
		{
			name:  "取消过（不是失败）应回到可更新",
			in:    EvalInput{Configured: true, Checked: true, Comparable: true, AgentOnline: true, AgentModeReady: true, UpdateAvailable: true, Last: job(StatusCancelled, ModePrepare, 100, "v2.4.0")},
			phase: PhaseAvailable,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Evaluate(c.in)
			if got.Phase != c.phase {
				t.Fatalf("phase=%q，期望 %q", got.Phase, c.phase)
			}
			if c.reason != "" && got.Reason != c.reason {
				t.Fatalf("reason=%q，期望 %q", got.Reason, c.reason)
			}
			if got.Stage != c.stage {
				t.Fatalf("stage=%q，期望 %q", got.Stage, c.stage)
			}
			if c.stage != "" && got.Percent != c.pct {
				t.Fatalf("percent=%d，期望 %d", got.Percent, c.pct)
			}
			if got.Stale != c.stale {
				t.Fatalf("stale=%v，期望 %v", got.Stale, c.stale)
			}
		})
	}
}

// TestEvaluateNeverReportsIdleWhileActive 守住最危险的一类错误：
// 有进行中的任务时绝不能判成"已是最新"（旧实现里前后端各一套状态，就出过这种漂移）。
func TestEvaluateNeverReportsIdleWhileActive(t *testing.T) {
	for _, st := range []string{StatusQueued, StatusFetching, StatusBuilding, StatusBackingUp, StatusSwitching, StatusVerifying, StatusRollingBack, StatusStaged} {
		got := Evaluate(EvalInput{Configured: true, Checked: true, Active: job(st, ModePrepare, 10, "v2.4.0")})
		if got.Phase == PhaseIdle || got.Phase == PhaseAvailable {
			t.Fatalf("status=%s 被判定为 %q", st, got.Phase)
		}
	}
}

func TestBuildLocalIndeterminate(t *testing.T) {
	j := &model.ReleaseUpdateJob{
		Status:    StatusFetching,
		Mode:      ModePrepare,
		Step:      StepBuildLocal,
		Progress:  ProgPullStart,
		TargetTag: "v2.5.0",
	}
	v := Evaluate(EvalInput{Configured: true, Checked: true, Active: j})
	if v.Phase != PhasePreparing || !v.Indeterminate {
		t.Fatalf("build_local 应显示 preparing + indeterminate: %+v", v)
	}
}
