package releaseupdate

// 进度刻度：写进 `release_update_jobs.progress` 的**原始值**。
//
// 它是一根统一的 0-100 刻度和"四个阶段"，由 phase.go 的 ProgressOf 按状态切段再归一化：
//
//	prepare [0,60]   backup [65,75]   switch [75,90]   verify [90,100]
//
// 所以每个常量都必须落在**自己那一段**内。越界的症状是进度条卡在 100% 不动：
// 旧实现让本地执行器在 building 阶段写了 70，而 building 属于 prepare 段（[0,60]），
// 归一化后恒为 100% —— 用户看到的是"卡在 100% 但一直没重启"。
//
// 段边界 75 与 90 被相邻两段共用是有意的：`scale` 的夹紧让"上一段写 75"显示 100%、
// "下一段写 75"显示 0%，状态一翻篇进度条就归零，不会留下一个永远填不满的 10% 缺口。
//
// 这里**只放原始值**。归一化、阶段名、夹紧全部归 phase.go，两处都算等于埋第二个真相源。
const (
	// 准备段（queued / fetching / building）。本地与生产都在这一段完成"把新版本准备好"。
	//
	// 只有两个里程碑：执行器把"检出/体检/构建"当作一个整体（Platform.Prepare），
	// 中间不回调进度。曾经定义过 Checkout/Preflight/StageStart 三个更细的点，
	// 但没有任何代码写它们 —— 死常量比"进度不够细"更糟：读代码的人会以为
	// 这些里程碑真的会发生。
	ProgFetch       int16 = 15 // 已开始准备（开始下载发布包）
	ProgArchiveDone int16 = 25 // 源码包下载/解压校验完成
	ProgPullStart   int16 = 25 // 开始拉取镜像（与下载完成衔接）
	ProgPullDone    int16 = 55 // 镜像拉取完成（本地已有镜像直接到 55）
	ProgStageDone   int16 = 60 // 产物就绪（本地为 exe，生产为本地镜像）

	// 备份段（backing_up）。
	ProgBackupStart int16 = 65
	ProgBackupDone  int16 = 75 // 与 ProgSwitchStart 同值：段边界，见文件头注释

	// 切换段（switching / rolling_back）。这一段是唯一"服务不可用"的窗口，要尽量短。
	ProgSwitchStart int16 = 75
	// ProgRollback 是回滚中。它与切换同段：回滚同样是一次"停新的、起旧的"。
	// 取值在段内而不取 95：状态一旦变成 rolling_back，ProgressOf 只会在 [75,90] 里换算。
	ProgRollback int16 = 85
	// ProgSwitchDone 是切换段的**区间上界**，不是一个会被写入的里程碑：
	// 切换期间没有任何中间回传点（Switch 是一次阻塞调用，而且切的就是 API 自己），
	// 所以 [75,90] 这段永远不会被遍历 —— 它是给 scale() 用的边界，不是进度值。
	// 前端因此把这一段呈现为"不确定进度"（StageIndeterminate），不显示百分比。
	ProgSwitchDone int16 = 90 // 与 ProgVerifyStart 同值

	// 校验段（verifying）。进程起来了不算成功，健康检查过了才算。
	ProgVerifyStart int16 = 90
	ProgDone        int16 = 100
)

// Band 是一段进度区间：某个状态下的原始进度落在哪一段、映射到哪个阶段名。
type Band struct {
	Stage string
	Lo    int
	Hi    int
}

// BandOf 是"状态 → 进度段"的**唯一**映射。
//
// 为什么必须集中在这里：phase.go 的 ProgressOf 曾经直接写字面量
// `scale(p, 65, 75)`，与本文件的常量各说各的 —— 改常量对行为毫无影响，
// 而读代码的人会以为改了有效。这是"同一事实两处表达"的典型症状。
//
// 返回零值（Stage == ""）表示"这个状态没有进度段"（未知状态），
// 调用方必须兜底成"进行中"，绝不能悄悄显示成"已是最新"。
func BandOf(status string) Band {
	switch status {
	case StatusQueued, StatusFetching, StatusBuilding:
		return Band{Stage: StagePrepare, Lo: 0, Hi: int(ProgStageDone)}
	case StatusBackingUp:
		return Band{Stage: StageBackup, Lo: int(ProgBackupStart), Hi: int(ProgBackupDone)}
	case StatusSwitching, StatusRollingBack:
		return Band{Stage: StageRestart, Lo: int(ProgSwitchStart), Hi: int(ProgSwitchDone)}
	case StatusVerifying:
		return Band{Stage: StageVerify, Lo: int(ProgVerifyStart), Hi: int(ProgDone)}
	}
	return Band{}
}

// StageIndeterminate 报告该阶段**是否存在可信的百分比**。
//
// 依据是现实，不是"我们想不想显示":
//   - prepare 有 fetch(15) / build-done(60) 两个真实事件；
//   - backup 有开始(65) / 完成(75)；
//   - switching / verifying **一个中间值都没有**——Switch 是一次阻塞调用，
//     而切换的对象正是 API 自己，浏览器在这段时间根本读不到后端。
//
// 给不可观测的段画百分比，等于编一个数字让用户盯着看（曾经 0% 卡两分钟）。
func StageIndeterminate(stage string) bool {
	return stage == StageRestart || stage == StageVerify
}
