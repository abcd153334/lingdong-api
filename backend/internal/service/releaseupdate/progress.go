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
	ProgFetch      int16 = 15 // 已拉到远端 tag 列表
	ProgCheckout   int16 = 20 // 已检出目标提交 / 已确认镜像 tag 存在
	ProgPreflight  int16 = 25 // 体检通过（工作区、配置、磁盘）
	ProgStageStart int16 = 30 // 开始干重活：本地编译 / 生产构建或拉镜像
	ProgStageDone  int16 = 60 // 产物就绪（本地为 exe，生产为本地镜像）

	// 备份段（backing_up）。
	ProgBackupStart int16 = 65
	ProgBackupDone  int16 = 75 // 与 ProgSwitchStart 同值：段边界，见文件头注释

	// 切换段（switching / rolling_back）。这一段是唯一"服务不可用"的窗口，要尽量短。
	ProgSwitchStart int16 = 75
	// ProgRollback 是回滚中。它与切换同段：回滚同样是一次"停新的、起旧的"。
	// 取值在段内而不取 95：状态一旦变成 rolling_back，ProgressOf 只会在 [75,90] 里换算。
	ProgRollback   int16 = 85
	ProgSwitchDone int16 = 90 // 与 ProgVerifyStart 同值

	// 校验段（verifying）。进程起来了不算成功，健康检查过了才算。
	ProgVerifyStart int16 = 90
	ProgDone        int16 = 100
)
