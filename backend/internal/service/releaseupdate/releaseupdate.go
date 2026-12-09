// Package releaseupdate 是一键更新的**指令与进度**唯一写入/读取点。
//
// 职责边界（很重要）：
//   - 它不执行任何命令，也不知道 docker/git 的存在；
//   - 它只维护"有没有一条更新指令、走到哪一步、结果如何"；
//   - 真正执行的是宿主机上的更新执行器（`lingdong-api updater`），它直接读写这张表。
//
// 为什么状态必须落 PostgreSQL：更新会替换 backend 自己。若状态在进程内或 Redis，
// 新容器起来后无法回答"上次更新到哪一步了"，管理员会看到一个空白弹窗，
// 而机器可能正停在切换中途。
package releaseupdate

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/service/audit"
)

// 状态机（与执行器的写入值逐字对应；契约见 codes.go 与 agent.go）。
const (
	StatusQueued       = "queued"
	StatusFetching     = "fetching"
	StatusBuilding     = "building"
	StatusBackingUp    = "backing_up"
	StatusSwitching    = "switching"
	StatusVerifying    = "verifying"
	StatusSuccess      = "success"
	StatusFailed       = "failed"
	StatusRollingBack  = "rolling_back"
	StatusRolledBack   = "rolled_back"
	StatusManualNeeded = "manual_required"
	// StatusStaged 是"包已就绪、等人点重启"。它不是终态，也不算完成：
	// 占着唯一更新位，所以同一时刻只可能有一个暂存版本。
	StatusStaged = "staged"
	// StatusCancelled 是用户主动撤回（queued）或丢弃暂存（staged）。
	//
	// 为什么不复用 failed：取消不是故障，把它统计成失败会让"最近一次结果"变红，
	// 也会触发同版本 10 分钟防抖 —— 用户丢掉一个暂存包后立刻重下会被自己拦住。
	StatusCancelled = "cancelled"
)

// 任务模式。与 model.ReleaseUpdateJob.Mode 一一对应。
const (
	ModePrepare = "prepare"
	ModeApply   = "apply"
	ModeOneshot = "oneshot"
)

// ActiveStatuses 是"占用全局更新位"的状态集合。
//
// 它同时出现在两处，必须逐字一致：
//  1. db/indexes.go 的部分唯一索引谓词（数据库兜底）；
//  2. 本文件的 IsActive（应用层判断）。
//
// 改一处不改另一处，症状是"库里能插两条 active"或"应用认为没在跑但插不进去"。
var ActiveStatuses = []string{
	StatusQueued, StatusFetching, StatusBuilding, StatusBackingUp,
	StatusSwitching, StatusVerifying, StatusRollingBack, StatusStaged,
}

// 终态：不再变化，也不再占位。
var terminalStatuses = map[string]bool{
	StatusSuccess:      true,
	StatusFailed:       true,
	StatusRolledBack:   true,
	StatusManualNeeded: true,
	StatusCancelled:    true,
}

// 超时与窗口。数值都有具体理由，不要当成"经验值"随手改。
const (
	// queuedTimeout：agent 每 5s 轮询一次。60s 还没被领走，就一定是"没装/没起/连不上库"。
	// 没有这条，一行 queued 会永久占住唯一索引 —— 之后每次点更新都是 409，只能改库恢复。
	queuedTimeout = 60 * time.Second
	// heartbeatTimeout：agent 的心跳是**独立子进程**每 10s 刷一次，构建期间不停。
	// 90s = 连丢 9 次，足以排除"宿主机负载高导致一次卡顿"。
	heartbeatTimeout = 90 * time.Second
	// switchTimeout：切换窗口的判死阈值。**必须大于它要等待的脚本预算**。
	//
	// 依据（此前这里是 180s，比脚本预算还短，判死会先到）：
	//   upgrade.sh 最坏路径 = 备份(pg_dump，大库几十秒) + 短排空(≤120s)
	//   + compose up(几十秒) + 记账；自动更新路径的健康等待在 Go 侧另算 300s；
	//   upgrader 给 bash 的命令超时是 900s。
	//   阈值短于命令预算的唯一后果就是：脚本还在正常跑，库已经判"切换中断"并写
	//   manual_required —— 而这正是"库说中断、机器已是新版"的来源之一。
	// 取 1200s：900s 预算 + 5 分钟余量。宁可晚发现真卡死，也不能误判。
	switchTimeout = 1200 * time.Second
	// recentFailureWindow：同一个 tag 连续失败时的防抖窗口。
	recentFailureWindow = 10 * time.Minute
	// retention：任务表只留最近 200 条（每次提交时顺手清理）。
	retention = 200
	// stallTimeout：状态超过这么久没变，就认为执行器卡住了（心跳仍新鲜）。
	// 必须**大于所有单阶段预算**：本地 go build 900s、生产 tag-release 900s、
	// backup.sh 1200s（大库 dump）、upgrade.sh 900s。取 30 分钟留出明确余量；
	// 再长就把"卡死"的发现时间拖到用户无法接受。
	stallTimeout = 30 * time.Minute
	// retentionWindow：终态记录至少保留这么久才允许被 trim 回收。
	// 依据：排障通常在一周内发生；30 天足够覆盖"更新后隔几天才发现问题"。
	retentionWindow = 30 * 24 * time.Hour
	// stagedTTL：暂存包最多占位 7 天。它占着唯一更新位，不回收的话，
	// "下载完忘了重启"会让这台机器再也提交不了新版本（只能改库）。
	stagedTTL = 7 * 24 * time.Hour
)

// IsActive 报告状态是否占用全局更新位。
func IsActive(status string) bool {
	for _, s := range ActiveStatuses {
		if s == status {
			return true
		}
	}
	return false
}

// IsTerminal 报告状态是否是终态。
func IsTerminal(status string) bool { return terminalStatuses[status] }

// 业务错误（由 controller 映射成 4xx）。
var (
	ErrInProgress     = errors.New("releaseupdate: 已有更新在进行中")
	ErrFailedRecently = errors.New("releaseupdate: 同一版本刚失败过")
	ErrNotCancellable = errors.New("releaseupdate: 当前状态不可取消")
	ErrNotFound       = errors.New("releaseupdate: 任务不存在")
	// ErrManualRequired：同版本最近一次终态是"需人工处理"的危险码（数据已迁移 /
	// 切换中断）。这类状态意味着机器可能停在新旧之间或"旧代码 + 新数据"，
	// 自动重试会把事故再推一遍，必须由人确认后显式 force。
	ErrManualRequired = errors.New("releaseupdate: 上次更新停在需人工处理的状态")
)

// dangerousManual 判断 manual_required 是否属于"不允许自动重试"的危险码。
//
// 只有这两个：data_epoch_changed（回滚会得到旧代码+新数据）、
// interrupted_during_switch（可能停在新旧之间）。rollback_failed 另有界面动作，
// 不在这里重复定义语义。
func dangerousManual(code string) bool {
	return code == CodeDataEpochChanged || code == CodeInterruptedDuringSwitch
}

// SubmitInput 是一次更新提交（已完成格式与策略校验）。
type SubmitInput struct {
	RequestID    string
	TargetTag    string
	TargetCommit string
	FromVersion  string
	AdminID      uint64
	// Force 跳过"同版本 10 分钟内失败过"的防抖。降级判断在 controller 用同一个开关。
	Force bool
	// Mode 为空时按 oneshot 处理（旧调用方不传也不会变语义）。
	Mode string
	// Executor 指定由哪类执行器领取：agent（生产）或 dev（本地）。
	// 空值按 agent 处理 —— 存量调用方（含旧测试）不需要改。
	Executor string
	// TargetHost 是投递目标主机名；空 = 任意一台（单机部署的默认）。
	TargetHost string
}

// Service 是这张表的唯一读写点。
type Service struct{ gdb *gorm.DB }

func New(gdb *gorm.DB) *Service { return &Service{gdb: gdb} }

// Submit 创建一条更新指令。
//
// 幂等：同一 request_id 重复提交返回**原来那一行**（网络重试/连点都安全）。
// 并发：靠部分唯一索引收敛，不靠"先查再插"（那在并发下会两条都通过）。
func (s *Service) Submit(ctx context.Context, in SubmitInput) (*model.ReleaseUpdateJob, error) {
	if err := s.Sweep(ctx); err != nil {
		return nil, err
	}

	// 先按 request_id 查：重试请求不该被下面的"已有进行中"拦下来。
	if job, err := s.byRequestID(ctx, in.RequestID); err != nil {
		return nil, err
	} else if job != nil {
		return job, nil
	}

	if !in.Force {
		var n int64
		err := s.gdb.WithContext(ctx).Model(&model.ReleaseUpdateJob{}).
			Where("target_tag = ? AND status IN ? AND finished_at > ?",
				in.TargetTag, []string{StatusFailed, StatusRolledBack},
				time.Now().Add(-recentFailureWindow)).
			Count(&n).Error
		if err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, ErrFailedRecently
		}
		// 最近一次终态若是危险的人工状态，必须由人确认后 force 重试：
		// data_epoch_changed / interrupted_during_switch 都意味着机器可能停在
		// "旧代码 + 新数据"或"新旧之间"，自动重试会把事故再推一遍。
		var last model.ReleaseUpdateJob
		err = s.gdb.WithContext(ctx).
			Model(&model.ReleaseUpdateJob{}).
			Where("target_tag = ? AND status IN ?", in.TargetTag, []string{
				StatusSuccess, StatusFailed, StatusRolledBack, StatusManualNeeded, StatusCancelled,
			}).
			Order("COALESCE(finished_at, requested_at) DESC").
			Limit(1).Find(&last).Error
		if err != nil {
			return nil, err
		}
		if last.ID != 0 && last.Status == StatusManualNeeded && dangerousManual(last.FailureCode) {
			return nil, ErrManualRequired
		}
	}

	mode := in.Mode
	switch mode {
	case ModePrepare, ModeApply, ModeOneshot:
	case "":
		mode = ModeOneshot
	default:
		return nil, errors.New("releaseupdate: 未知的任务模式")
	}

	executor := in.Executor
	if executor == "" {
		executor = ExecutorAgent
	}
	job := &model.ReleaseUpdateJob{
		RequestID:    in.RequestID,
		TargetTag:    in.TargetTag,
		TargetCommit: in.TargetCommit,
		FromVersion:  in.FromVersion,
		Executor:     executor,
		TargetHost:   in.TargetHost,
		Mode:         mode,
		Status:       StatusQueued,
		Step:         "queued",
		Progress:     0,
		Message:      "已提交，等待更新程序领取",
		RequestedBy:  in.AdminID,
		RequestedAt:  time.Now(),
	}
	if err := s.gdb.WithContext(ctx).Create(job).Error; err != nil {
		if pgerr.IsUnique(err) {
			// 两种可能：并发同 request_id（返回已有行）或已有进行中的任务（409）。
			if old, e := s.byRequestID(ctx, in.RequestID); e == nil && old != nil {
				return old, nil
			}
			return nil, ErrInProgress
		}
		return nil, err
	}

	s.trim(ctx)
	return job, nil
}

// Sweep 把"卡住的任务"收敛到终态。**惰性执行**：只在读/写路径调用，不常驻循环。
//
// 三条规则各有不同的落点，不能合并：
//   - queued 超时 → failed(agent_offline)：没装/没起更新程序，允许人再点；
//   - 其它非切换态心跳超时 → failed(agent_lost)：进程死了，容器可能没动，允许再点；
//   - switching 心跳超时 → manual_required：容器可能停在"旧已停、新未起"，**不能自动重试**。
func (s *Service) Sweep(ctx context.Context) error {
	db := s.gdb.WithContext(ctx)
	now := time.Now()

	if err := db.Model(&model.ReleaseUpdateJob{}).
		Where("status = ? AND requested_at < ?", StatusQueued, now.Add(-queuedTimeout)).
		Updates(map[string]any{
			"status":       StatusFailed,
			"step":         "failed",
			"progress":     ProgDone,
			"failure_code": CodeAgentOffline,
			"message":      "更新程序未响应（未安装或未启动），本次已作废，可重新提交",
			"finished_at":  now,
		}).Error; err != nil {
		return err
	}

	if err := db.Model(&model.ReleaseUpdateJob{}).
		Where("status IN ? AND COALESCE(last_heartbeat_at, started_at, requested_at) < ?",
			[]string{StatusFetching, StatusBuilding, StatusBackingUp, StatusVerifying},
			now.Add(-heartbeatTimeout)).
		Updates(map[string]any{
			"status":       StatusFailed,
			"step":         "failed",
			"progress":     ProgDone,
			"failure_code": CodeAgentLost,
			"message":      "更新程序失去联系，本次已中止；容器未被切换",
			"finished_at":  now,
		}).Error; err != nil {
		return err
	}

	// rolling_back 必须单独判：这条路径上容器**已经**换成新版了（正在往回退）。
	// 原来它与上面共用一句"容器未被切换 + 可再点一次"，会让人在一台
	// "回滚死在半路"的机器上再跑一次更新。
	//
	// 现在落 manual_required 而不是 failed：failed 允许一键重试，而这里的机器
	// 可能停在新旧之间，重试等于再切一遍。step 用独立值，前端据此显示"回滚中断"。
	if err := db.Model(&model.ReleaseUpdateJob{}).
		Where("status = ? AND COALESCE(last_heartbeat_at, started_at, requested_at) < ?",
			StatusRollingBack, now.Add(-heartbeatTimeout)).
		Updates(map[string]any{
			"status":       StatusManualNeeded,
			"step":         "interrupted_rollback",
			"progress":     ProgDone,
			"failure_code": CodeInterruptedDuringSwitch,
			"message":      "回滚过程中失去联系：容器可能停在新旧之间，请先确认服务状态再操作",
			"finished_at":  now,
		}).Error; err != nil {
		return err
	}

	// 第四条：进程还活着，但长时间没有推进。
	//
	// 前三条都用 last_heartbeat_at 判死，而心跳恰恰在"进程活着但卡住"时最健康：
	// docker build 卡在网络上、compose up 卡在拉镜像，主流程阻塞而心跳 goroutine
	// 照刷 —— 前端 2 秒轮询永远没有终点。用 step_at 判"有没有进展"，
	// 用 last_heartbeat_at 判"进程还在不在"，两者缺一不可。
	if err := db.Model(&model.ReleaseUpdateJob{}).
		Where("status IN ? AND COALESCE(step_at, started_at, requested_at) < ? AND COALESCE(last_heartbeat_at, started_at, requested_at) > ?",
			[]string{StatusFetching, StatusBuilding, StatusBackingUp, StatusVerifying},
			now.Add(-stallTimeout), now.Add(-switchTimeout)).
		Updates(map[string]any{
			"status":       StatusFailed,
			"step":         "stalled",
			"progress":     ProgDone,
			"failure_code": CodeAgentStalled,
			"message":      "更新程序还在运行，但长时间没有进展，本次已中止；可重新提交",
			"finished_at":  now,
		}).Error; err != nil {
		return err
	}

	// 切换/回滚阶段的"活着但没进展"：上面那条 stall 规则的白名单不含这两个状态，
	// 而下面那条只看心跳。于是"执行器还在、心跳照刷、但 Switch 挂住"（taskkill 卡死、
	// rename 被文件过滤驱动阻塞）时**两条规则都不命中** —— 前端会永远停在"重启中"。
	// 这里补上，判据用 step_at，与心跳新鲜度组合，语义与通用 stall 一致。
	if err := db.Model(&model.ReleaseUpdateJob{}).
		Where("status IN ? AND COALESCE(step_at, started_at, requested_at) < ? AND COALESCE(last_heartbeat_at, started_at, requested_at) > ?",
			[]string{StatusSwitching, StatusRollingBack},
			now.Add(-stallTimeout), now.Add(-switchTimeout)).
		Updates(map[string]any{
			"status":       StatusManualNeeded,
			"step":         "interrupted",
			"progress":     ProgDone,
			"failure_code": CodeInterruptedDuringSwitch,
			"message":      "切换阶段长时间没有进展（执行器仍在运行）：服务可能停在新旧之间，请按 runbook 人工确认",
			"finished_at":  now,
		}).Error; err != nil {
		return err
	}

	if err := db.Model(&model.ReleaseUpdateJob{}).
		Where("status = ? AND COALESCE(last_heartbeat_at, started_at, requested_at) < ?",
			StatusSwitching, now.Add(-switchTimeout)).
		Updates(map[string]any{
			"status":       StatusManualNeeded,
			"step":         "interrupted",
			"progress":     ProgDone,
			"failure_code": CodeInterruptedDuringSwitch,
			"message":      "在切换容器期间失去联系：服务可能停在新旧之间，请按 runbook 人工确认",
			"finished_at":  now,
		}).Error; err != nil {
		return err
	}
	return s.sweepStaged(ctx, now)
}

// sweepStaged 回收过期暂存。单独一个函数是为了让"回收"与"判死"两条规则
// 在代码上分开读：它们改的状态不同（cancelled vs failed/manual_required）。
func (s *Service) sweepStaged(ctx context.Context, now time.Time) error {
	return s.gdb.WithContext(ctx).Model(&model.ReleaseUpdateJob{}).
		Where("status = ? AND COALESCE(staged_at, requested_at) < ?",
			StatusStaged, now.Add(-stagedTTL)).
		Updates(map[string]any{
			"status":       StatusCancelled,
			"step":         "expired",
			"progress":     ProgDone,
			"failure_code": CodeStagedExpired,
			"message":      "暂存的更新包已过期（超过 7 天未重启），需要重新下载",
			"finished_at":  now,
		}).Error
}

// currentSweepAt 是 Current 侧 Sweep 的进程级节流时间（UnixNano）。
var currentSweepAt atomic.Int64

// currentSweepDue 判断离上次 Current 触发 Sweep 是否已超过 3s。
func currentSweepDue() bool {
	now := time.Now().UnixNano()
	last := currentSweepAt.Load()
	if last != 0 && time.Duration(now-last) < 3*time.Second {
		return false
	}
	currentSweepAt.Store(now)
	return true
}

// Current 返回"进行中的任务"与"最近一次终态任务"。顺带做惰性判死与补写审计。
func (s *Service) Current(ctx context.Context) (active, last *model.ReleaseUpdateJob, err error) {
	// 前端在 preparing/applying 阶段每 2s 轮询一次；Sweep 是 4 条 UPDATE。
	// 3s 内重复调用没有意义，节流掉可显著降低更新期间的 DB 压力。
	// Submit 仍直接调用 Sweep，保证提交时立即判死/清理。
	if currentSweepDue() {
		if err := s.Sweep(ctx); err != nil {
			return nil, nil, err
		}
	}
	var rows []model.ReleaseUpdateJob
	if err := s.gdb.WithContext(ctx).
		Order("id DESC").Limit(20).Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	for i := range rows {
		r := &rows[i]
		if active == nil && IsActive(r.Status) {
			active = r
		}
		if last == nil && IsTerminal(r.Status) {
			last = r
		}
	}
	if last != nil {
		s.auditTerminal(ctx, last)
	}
	return active, last, nil
}

// Get 按 id 取一条任务。
func (s *Service) Get(ctx context.Context, id uint64) (*model.ReleaseUpdateJob, error) {
	var job model.ReleaseUpdateJob
	if err := s.gdb.WithContext(ctx).First(&job, id).Error; err != nil {
		return nil, ErrNotFound
	}
	return &job, nil
}

// ErrNotStaged 表示"没有可应用的暂存包"（已被丢弃、已应用，或从未下载完）。
var ErrNotStaged = errors.New("releaseupdate: 没有可应用的暂存包")

// BeginApply 把一条 staged 任务**原地**推进到 apply。
//
// 为什么不新建一行：唯一索引只允许一个 active，而 staged 自己就占着这一位。
// 新建行要么先释放 staged（历史被切成两段、还要多一个状态），要么改索引语义
// （两条 active 并存）—— 都不如直接复用：一次更新就是一行，prepare 与 apply
// 是同一行的两个阶段，`mode` 决定 agent 接下来做什么。
//
// 幂等：已经在 queued+apply 时直接返回原行（管理员重复点"重启并更新"不会 409）。
func (s *Service) BeginApply(ctx context.Context, id uint64) (*model.ReleaseUpdateJob, error) {
	if err := s.Sweep(ctx); err != nil {
		return nil, err
	}
	job, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if job.Status == StatusQueued && job.Mode == ModeApply {
		return job, nil
	}
	if job.Status != StatusStaged {
		return nil, ErrNotStaged
	}
	res := s.gdb.WithContext(ctx).Model(&model.ReleaseUpdateJob{}).
		Where("id = ? AND status = ?", id, StatusStaged).
		Updates(map[string]any{
			"mode":         ModeApply,
			"status":       StatusQueued,
			"step":         "queued",
			"progress":     0,
			"message":      "已确认重启，等待更新程序执行",
			"requested_at": time.Now(),
			"started_at":   nil,
			"finished_at":  nil,
			// 清掉上一次 prepare 的心跳：不清的话，apply 排队期间会被
			// 判定为"心跳超时"直接判死（时间戳还是几小时前的）。
			"last_heartbeat_at": nil,
			"failure_code":      "",
			"rollback_result":   "",
		})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrNotStaged
	}
	return s.Get(ctx, id)
}

// Discard 丢弃暂存（只允许 staged）。落 cancelled 而不是 failed：
// 取消不是故障，复用 failed 会触发"同版本 10 分钟内失败过"的防抖。
func (s *Service) Discard(ctx context.Context, id uint64) error {
	res := s.gdb.WithContext(ctx).Model(&model.ReleaseUpdateJob{}).
		Where("id = ? AND status = ?", id, StatusStaged).
		Updates(map[string]any{
			"status":       StatusCancelled,
			"step":         "discarded",
			"progress":     ProgDone,
			"message":      "已丢弃暂存的更新包",
			"finished_at":  time.Now(),
			"failure_code": "",
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotStaged
	}
	return nil
}

// Cancel 只能取消 queued：进入执行之后"取消"意味着要杀掉正在构建/切换的进程，
// 那是另一种事故，留给运维按 runbook 处理。暂存态用 Discard，不是 Cancel。
func (s *Service) Cancel(ctx context.Context, id uint64) error {
	res := s.gdb.WithContext(ctx).Model(&model.ReleaseUpdateJob{}).
		Where("id = ? AND status = ?", id, StatusQueued).
		Updates(map[string]any{
			// 必须是 cancelled 而不是 failed：两者都占"终态"，但 failed 会触发
			// 同版本 10 分钟防抖（Submit 的判据是 status IN (failed, rolled_back)），
			// 于是"取消一次"会让用户十分钟内重提被自己拦住，界面还显示"更新失败"。
			"status":       StatusCancelled,
			"step":         "cancelled",
			"progress":     ProgDone,
			"failure_code": CodeCancelled,
			"message":      "已被管理员取消",
			"finished_at":  time.Now(),
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		// 分清"不存在"与"不可取消"，否则前端只能说"失败"。
		if _, err := s.Get(ctx, id); err != nil {
			return err
		}
		return ErrNotCancellable
	}
	return nil
}

// AgentState 返回部署环境对应执行器的最新心跳（从未上报过时返回 nil, nil）。
//
// 心跳表按 (executor, host) 一行存储，首次插入 id=max+1 —— 因而**不能**假设
// 本机心跳固定是 id=1。旧实现只读 id=1：只要出现过第二行（改主机名、dev/agent
// 共库、多机共库），界面就会永久显示"更新程序没在运行"，而进程其实一直在上报。
//
// 统一复用 AgentStateOf 的最新行语义：调用方只需给出本部署环境的 executor。
func (s *Service) AgentState(ctx context.Context, executor string) (*model.ReleaseAgentState, error) {
	return s.AgentStateOf(ctx, executor, "")
}

// RunningTasks 返回当前在途任务数（给确认弹窗用：让人知道"现在更新会打断多少活"）。
func (s *Service) RunningTasks(ctx context.Context) (int64, error) {
	var n int64
	err := s.gdb.WithContext(ctx).Model(&model.Task{}).
		Where("status IN ?", []string{"queued", "running"}).
		Count(&n).Error
	return n, err
}

func (s *Service) byRequestID(ctx context.Context, requestID string) (*model.ReleaseUpdateJob, error) {
	if requestID == "" {
		return nil, nil
	}
	var job model.ReleaseUpdateJob
	err := s.gdb.WithContext(ctx).Where("request_id = ?", requestID).First(&job).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}

// trim 保留最近 retention 条。不做定时任务：写入频率极低，顺手删最省事。
func (s *Service) trim(ctx context.Context) {
	var ids []uint64
	// 只回收**已经结束且放得够久**的记录：
	//   - finished_at IS NOT NULL：进行中的行正是唯一索引要占的位，删了会放开并发提交；
	//   - finished_at < now-30d：刚发生的事故是排障现场（manual_required 尤其如此），
	//     200 条一过就硬删，等于把"为什么这台机器状态不明"的证据丢掉。
	if err := s.gdb.WithContext(ctx).Model(&model.ReleaseUpdateJob{}).
		Where("finished_at IS NOT NULL AND finished_at < ?", time.Now().Add(-retentionWindow)).
		Order("id DESC").Offset(retention).Limit(200).Pluck("id", &ids).Error; err != nil || len(ids) == 0 {
		return
	}
	_ = s.gdb.WithContext(ctx).Where("id IN ?", ids).
		Delete(&model.ReleaseUpdateJob{}).Error
}

// auditTerminal 在**读路径**补写结果审计，用 result_audited_at 保证只写一次。
//
// 为什么由后端写而不是 agent 写：admin_audit 的唯一写入口是 audit.Record（含
// 动作白名单校验）。让 agent 用 psql 直接插行等于绕过白名单，第二份写入路径。
func (s *Service) auditTerminal(ctx context.Context, job *model.ReleaseUpdateJob) {
	if job.ResultAuditedAt != nil {
		return
	}
	detail := map[string]any{
		"job_id":     job.ID,
		"target_tag": job.TargetTag,
		"status":     job.Status,
	}
	if job.FailureCode != "" {
		detail["failure_code"] = job.FailureCode
	}
	if job.RollbackResult != "" {
		detail["rollback_result"] = job.RollbackResult
	}
	audit.RecordOrWarn(s.gdb, job.RequestedBy, audit.ActionReleaseUpdateResult,
		"release_update", strings.TrimSpace(job.TargetTag), detail)

	now := time.Now()
	if err := s.gdb.WithContext(ctx).Model(&model.ReleaseUpdateJob{}).
		Where("id = ? AND result_audited_at IS NULL", job.ID).
		Update("result_audited_at", now).Error; err == nil {
		job.ResultAuditedAt = &now
	}
}

// Staged 读取一条"已就绪、等待应用"的任务。
//
// 只给 apply 的**二次确认**用：确认框要显示"你正在安装 vX"，就必须先知道
// 这一行到底要装什么。BeginApply 仍会自己做原子校验（防并发丢弃/重复提交），
// 这里读到的东西只用于比对与提示，不参与状态推进。
func (s *Service) Staged(ctx context.Context, id uint64) (*model.ReleaseUpdateJob, error) {
	var job model.ReleaseUpdateJob
	err := s.gdb.WithContext(ctx).Where("id = ? AND status = ?", id, StatusStaged).First(&job).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &job, nil
}
