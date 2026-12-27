package releaseupdate

import (
	"testing"

	"lingdong-api/internal/model"
)

// progressBand 描述"某个常量属于哪一段、该段的原始区间是什么"。
//
// 区间是**闭区间**：段边界值被相邻两段共用（见 progress.go 文件头）。
// lo/hi 与 phase.go:ProgressOf 里 scale(p, lo, hi) 的两个实参逐字对应 ——
// 刻意在测试里再写一遍：如果 phase.go 的区间被改动，这里会失败，逼人回来同步，
// 而不是让"常量落在旧区间"悄悄生效。
type progressBand struct {
	name   string
	val    int16
	status string // 该常量被写入时，任务应处于的状态
	lo     int16
	hi     int16
	stage  string // ProgressOf 在该状态下应报的阶段名
}

var progressBands = []progressBand{
	{"ProgFetch", ProgFetch, StatusFetching, 0, 60, StagePrepare},
	{"ProgArchiveDone", ProgArchiveDone, StatusFetching, 0, 60, StagePrepare},
	{"ProgPullStart", ProgPullStart, StatusFetching, 0, 60, StagePrepare},
	{"ProgPullDone", ProgPullDone, StatusFetching, 0, 60, StagePrepare},
	{"ProgStageDone", ProgStageDone, StatusBuilding, 0, 60, StagePrepare},

	{"ProgBackupStart", ProgBackupStart, StatusBackingUp, 65, 75, StageBackup},
	{"ProgBackupDone", ProgBackupDone, StatusBackingUp, 65, 75, StageBackup},

	{"ProgSwitchStart", ProgSwitchStart, StatusSwitching, 75, 90, StageRestart},
	{"ProgRollback", ProgRollback, StatusRollingBack, 75, 90, StageRestart},
	{"ProgSwitchDone", ProgSwitchDone, StatusSwitching, 75, 90, StageRestart},

	{"ProgVerifyStart", ProgVerifyStart, StatusVerifying, 90, 100, StageVerify},
	{"ProgDone", ProgDone, StatusVerifying, 90, 100, StageVerify},
}

// TestProgressConstantsInBands 守住"每个常量落在自己那一段内"。
//
// 这是 building/70 恒 100% 那个 bug 的回归：写端越界，读端夹紧，进度条永远不满。
func TestProgressConstantsInBands(t *testing.T) {
	for _, b := range progressBands {
		if b.val < b.lo || b.val > b.hi {
			t.Errorf("%s = %d 落在 [%d,%d] 之外；它会被 scale 夹紧，进度条将不再前进",
				b.name, b.val, b.lo, b.hi)
		}
	}
}

// TestProgressConstantsMonotonic 守住书写顺序即时间顺序。
//
// 反过来（后写的常量值更小）不会立刻出错，但会让"照着常量顺序读代码"的人
// 误判执行顺序 —— 这个包里的常量顺序就是里程碑顺序。
func TestProgressConstantsMonotonic(t *testing.T) {
	for i := 1; i < len(progressBands); i++ {
		if progressBands[i].val < progressBands[i-1].val {
			t.Errorf("%s(%d) 小于前一个 %s(%d)，常量顺序应与执行顺序一致",
				progressBands[i].name, progressBands[i].val,
				progressBands[i-1].name, progressBands[i-1].val)
		}
	}
}

// TestProgressBandsCoverStages 守住每一段都被常量铺满到 100%。
//
// 只铺到一半的症状：进度条走到 60% 就不动了，然后突然跳到"完成"。
// 只检查上界：下界往往不需要常量（prepare 段从 queued 的 0 开始，而不是从某个里程碑开始）。
func TestProgressBandsCoverStages(t *testing.T) {
	maxOf := map[string]int16{}
	hiOf := map[string]int16{}
	for _, b := range progressBands {
		if v, ok := maxOf[b.stage]; !ok || b.val > v {
			maxOf[b.stage] = b.val
		}
		hiOf[b.stage] = b.hi
	}
	for _, stage := range []string{StagePrepare, StageBackup, StageRestart, StageVerify} {
		top, ok := maxOf[stage]
		if !ok {
			t.Errorf("阶段 %s 没有任何进度常量", stage)
			continue
		}
		if top != hiOf[stage] {
			t.Errorf("阶段 %s 的最大常量是 %d，应铺到区间上界 %d", stage, top, hiOf[stage])
		}
	}
}

// TestProgressOfBands 是 ProgressOf 与常量表的**行为**交叉验证。
//
// 三个点足以定位问题：下界 → 0%、上界 → 100%、中点 → 严格居中。
func TestProgressOfBands(t *testing.T) {
	for _, b := range progressBands {
		if stage, pct := ProgressOf(&model.ReleaseUpdateJob{Status: b.status, Progress: b.lo}); stage != b.stage || pct != 0 {
			t.Errorf("%s: ProgressOf(%s, %d) = (%s, %d%%)，期望 (%s, 0%%)", b.name, b.status, b.lo, stage, pct, b.stage)
		}
		if stage, pct := ProgressOf(&model.ReleaseUpdateJob{Status: b.status, Progress: b.hi}); stage != b.stage || pct != 100 {
			t.Errorf("%s: ProgressOf(%s, %d) = (%s, %d%%)，期望 (%s, 100%%)", b.name, b.status, b.hi, stage, pct, b.stage)
		}
		// 中点只要求"严格在中间"，不要求恰好 50：区间宽度不总是偶数。
		mid := b.lo + (b.hi-b.lo)/2
		if _, pct := ProgressOf(&model.ReleaseUpdateJob{Status: b.status, Progress: mid}); pct <= 0 || pct >= 100 {
			t.Errorf("%s: ProgressOf(%s, %d) = %d%%，应严格位于 0 与 100 之间", b.name, b.status, mid, pct)
		}
	}
}

// TestProgressOfStageHandoff 守住"段边界处进度条归零而不是留缺口"。
//
// 生产上表现为：备份做完停在 100%，切到 switching 后从头开始 —— 用户看到的是
// "这一步完成了、进入下一步"，而不是"卡在 90% 再跳回 0%"。
func TestProgressOfStageHandoff(t *testing.T) {
	cases := []struct {
		status string
		p      int16
		stage  string
		pct    int
	}{
		{StatusBuilding, ProgStageDone, StagePrepare, 100},
		{StatusBackingUp, ProgBackupDone, StageBackup, 100},
		{StatusSwitching, ProgSwitchStart, StageRestart, 0},
		{StatusSwitching, ProgSwitchDone, StageRestart, 100},
		{StatusVerifying, ProgVerifyStart, StageVerify, 0},
		{StatusVerifying, ProgDone, StageVerify, 100},
	}
	for _, c := range cases {
		stage, pct := ProgressOf(&model.ReleaseUpdateJob{Status: c.status, Progress: c.p})
		if stage != c.stage || pct != c.pct {
			t.Errorf("ProgressOf(%s, %d) = (%s, %d)，期望 (%s, %d)",
				c.status, c.p, stage, pct, c.stage, c.pct)
		}
	}
}

// TestStageIndeterminate 锁住"哪些阶段没有可信百分比"。
//
// 这条不变式最危险的地方是：改坏了**永远不会报错** —— 前端只会重新显示一个
// 恒定的 0%，用户以为卡死。切换（Switch 是阻塞调用，且切的就是 API 自己）
// 与校验（通过/未通过是二元事件）都没有中间值，只能是"不确定"。
func TestStageIndeterminate(t *testing.T) {
	cases := map[string]bool{
		StagePrepare: false, // 有 fetch/archive/pull/stage-done 真实端点（build_local 单独判定为不确定）
		StageBackup:  false, // 有开始(65) / 完成(75)
		StageRestart: true,  // 无中间回传点
		StageVerify:  true,  // 只有通过/未通过
	}
	for stage, want := range cases {
		if got := StageIndeterminate(stage); got != want {
			t.Errorf("StageIndeterminate(%q) = %v, want %v", stage, got, want)
		}
	}
}
