package upgrader

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/releaseupdate"
)

// Runner 是执行器的主循环：**本地与生产共用这一份**。
//
// 平台差异全部收在 Platform 的五个动作里；这里只写"顺序、CAS、失败码、进度"，
// 因为它们与操作系统无关。历史上这两条链各有一份 shell 实现，于是同一个 bug
// （进度的段边界、回退点的记录时机）要修两遍，还各自漏了一半。
type Runner struct {
	p    *Params
	gdb  *gorm.DB
	svc  *releaseupdate.Service
	plat Platform
	host string
	// lock 是"本机执行器席位"的 advisory lock 句柄。长任务期间由 keepLease
	// 周期校验，丢失后重建；跨 goroutine 访问，必须加锁。
	lockMu sync.Mutex
	lock   *db.LockHandle
	// lastLoop 是主循环最近一次推进的时间（UnixNano）。看门狗用它区分
	// "在长任务里阻塞"（jobActive）和"空闲却彻底卡死"。
	lastLoop atomic.Int64
	// jobActive 表示当前是否正在执行一条任务。执行期间看门狗不退出进程，
	// 租约丢失也保持既有安全策略（立即停止，避免两个执行器并发切换）。
	jobActive atomic.Bool
	// lastHeartbeatOK / lastErr 用于 /run/lingdong-updater.state：
	// 现场一眼能区分“心跳成功但界面读错行”和“DB 一直连不上”。
	lastHeartbeatOK atomic.Int64
	lastErrMu       sync.Mutex
	lastErr         string
}

// statePath 是执行器自检状态文件（root 可读，不含任何密钥）。
const statePath = "/run/lingdong-updater.state"

// NewRunner 装配主循环。
func NewRunner(p *Params, gdb *gorm.DB) (*Runner, error) {
	var plat Platform
	switch p.Kind {
	case releaseupdate.ExecutorAgent:
		plat = newAgentPlatform(p)
	case releaseupdate.ExecutorDev:
		plat = newDevPlatform(p, gdb)
	default:
		return nil, errBadKind
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		return nil, errNoHostname
	}
	return &Runner{p: p, gdb: gdb, svc: releaseupdate.New(gdb), plat: plat, host: host}, nil
}

// Run 跑到 ctx 结束，或者在"真的切换过二进制/容器"之后主动返回。
//
// 返回即退出进程 —— 这不是偷懒，而是自升级的唯一做法：执行器与后端同源，
// 切换完成后**它自己也得换成新版**，否则就进入"新版产物 + 旧版执行逻辑"的漂移，
// 而那正是这套方案要消灭的东西。本地由新后端从同一路径重新拉起，生产由 systemd 重拉。
func (r *Runner) Run(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	r.lastLoop.Store(time.Now().UnixNano())

	// 心跳必须在拿锁之前就独立跑起来：
	//   - 等锁期间也要让管理台看到"执行器在线但在等锁"；
	//   - 进入 execute（分钟级构建/备份/切换）后主循环不再刷新节点心跳，
	//     只有独立 goroutine 能继续上报，否则 60s 后必然被误判离线。
	go r.reportLoop(ctx)
	go r.watchdog(ctx)

	// 锁必须持有到 Run 返回：释放由这里 defer，不能放进 acquireLock ——
	// 放在里面会在那个函数返回的瞬间解锁（一个真实发生过的缺陷），
	// 于是 systemd 与手动各起一个时它们并不互斥，会并发切同一台机器。
	lock, err := r.acquireLock(ctx)
	if err != nil {
		return err
	}
	if lock == nil {
		return nil // ctx 在等锁期间结束
	}
	r.setLock(lock)
	defer r.releaseLock()
	if sc, ok := r.plat.(staleCleaner); ok {
		sc.CleanupStale(ctx)
	}

	// 会话级锁可能被中间层断连静默释放，而主循环在构建/切换期间是阻塞的 ——
	// 必须由独立 goroutine 周期校验；丢失且抢不回来就取消整个 runner，
	// 让 systemd/supervisor 重启，避免两个执行器并发切同一台机器。
	go r.keepLease(ctx, stop)

	for {
		if ctx.Err() != nil {
			return nil
		}
		r.lastLoop.Store(time.Now().UnixNano())

		qctx, cancel := context.WithTimeout(ctx, dbOpTimeout)
		job, err := r.svc.ClaimNext(qctx, r.p.Kind, r.host)
		cancel()
		if err != nil {
			// 库抖动不该让执行器退出：退出后没人会立刻把它拉起来（生产靠 systemd 的
			// 重启间隔，本地要等下一次后端启动），期间点更新就是 agent_offline。
			logger.L().Error("领取任务失败，稍后重试", zap.Error(err))
			if !sleepCtx(ctx, r.p.Interval) {
				return nil
			}
			continue
		}
		if job == nil {
			if r.p.Once {
				return nil
			}
			if !sleepCtx(ctx, r.p.Interval) {
				return nil
			}
			continue
		}

		logger.L().Info("领取到更新任务",
			zap.Uint64("id", job.ID), zap.String("tag", job.TargetTag),
			zap.String("mode", job.Mode), zap.Int("attempt", job.Attempt))
		r.jobActive.Store(true)
		exit := r.execute(ctx, job)
		r.jobActive.Store(false)
		if exit {
			// 切换后写一次最终心跳：新 client 起来的 60s 窗口内不显示离线。
			// 此刻 ctx 可能已被租约/信号取消，用 WithoutCancel 保证这次上报仍能发出。
			r.reportState(context.WithoutCancel(ctx))
			return nil
		}
		if r.p.Once {
			return nil
		}
	}
}

// dbctx 给单次数据库操作加统一预算。
func dbctx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, dbOpTimeout)
}

// reportLoop 独立刷新节点心跳，直到 ctx 结束。
func (r *Runner) reportLoop(ctx context.Context) {
	r.reportState(ctx)
	t := time.NewTicker(agentSeenEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.reportState(ctx)
		}
	}
}

// watchdog 只在“空闲且主循环长时间没有推进”时退出，避免把正在执行的
// 构建/切换打断；退出后由 systemd 重拉，且日志带 goroutine 栈便于定位。
func (r *Runner) watchdog(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if r.jobActive.Load() {
				continue
			}
			last := time.Unix(0, r.lastLoop.Load())
			if time.Since(last) < 90*time.Second {
				continue
			}
			logger.L().Error("执行器空闲但主循环长时间无进展，主动退出交由 systemd 重启",
				zap.Duration("idle", time.Since(last).Round(time.Second)))
			_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 1)
			os.Exit(3)
		}
	}
}

// acquireLock 抢占本机执行器的唯一席位。
//
// 拿不到锁**不是错误**：另一个执行器正在跑（systemd 与手动各起了一个、或后端重复
// 拉起），正确的反应是等着，而不是退出 —— 退出会让"谁在跑"取决于启动顺序。
//
// 返回 nil 表示 ctx 在等锁期间结束，调用方直接收工。
func (r *Runner) acquireLock(ctx context.Context) (*db.LockHandle, error) {
	for {
		// 等锁可能持续很久；同步推进看门狗时间，避免把"正常等待"误判成卡死。
		r.lastLoop.Store(time.Now().UnixNano())
		lctx, cancel := context.WithTimeout(ctx, dbOpTimeout)
		lock, ok, err := db.TryAdvisoryLockCtx(lctx, r.gdb, db.UpdaterLockID)
		cancel()
		if err != nil {
			// 库暂时不可达不等于“配置错误”：保持进程活着并重试，
			// 否则 systemd 会在 DB 抖动期间反复重拉（表现为执行器“经常停止”）。
			logger.L().Warn("获取执行器锁失败，稍后重试", zap.Error(err))
			if r.p.Once {
				return nil, err
			}
			if !sleepCtx(ctx, 10*time.Second) {
				return nil, nil
			}
			continue
		}
		if ok {
			return lock, nil
		}
		if r.p.Once {
			// 排障场景必须**立刻**给出原因：静默等锁 120 秒会被误读成"执行器卡了"。
			return nil, errUpdaterRunning
		}
		logger.L().Warn("已有另一个更新执行器在运行，等待其退出")
		if !sleepCtx(ctx, 10*time.Second) {
			return nil, nil
		}
	}
}

// setLock 替换当前锁句柄并释放旧句柄。
func (r *Runner) setLock(h *db.LockHandle) {
	r.lockMu.Lock()
	old := r.lock
	r.lock = h
	r.lockMu.Unlock()
	if old != nil && old != h {
		old.Release()
	}
}

// currentLock 取当前锁句柄。
func (r *Runner) currentLock() *db.LockHandle {
	r.lockMu.Lock()
	defer r.lockMu.Unlock()
	return r.lock
}

// releaseLock 释放当前锁（幂等）。
func (r *Runner) releaseLock() {
	r.lockMu.Lock()
	h := r.lock
	r.lock = nil
	r.lockMu.Unlock()
	h.Release()
}

// keepLease 周期校验 advisory lock 仍在本连接上。
//
// 为什么需要它：advisory lock 是会话级的，PgBouncer/LB/网络抖动断开连接时锁会
// 静默释放，而进程仍以为独占；若此时另一个执行器启动，两者会并发切同一台机器。
func (r *Runner) keepLease(ctx context.Context, stop context.CancelFunc) {
	t := time.NewTicker(leaseEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if ctx.Err() != nil {
				return
			}
			if h := r.currentLock(); h != nil && h.Alive(ctx) {
				continue
			}
			logger.L().Warn("执行器租约已丢失，尝试用新连接重新获取")
			// 执行中丢锁必须立即停：另一个执行器可能已经接管，继续切换会造成并发。
			if r.jobActive.Load() {
				logger.L().Error("执行中租约丢失，停止执行器以避免并发切换")
				stop()
				return
			}
			// 空闲时允许短暂抖动：重试 60s，期间心跳继续；抢不回才退出。
			next, ok := r.reacquireLease(ctx)
			if !ok {
				logger.L().Error("执行器租约持续丢失（60s 内未抢回），停止本进程")
				stop()
				return
			}
			r.setLock(next)
			logger.L().Warn("执行器租约已重建")
		}
	}
}

// reacquireLease 在空闲状态下重试抢锁，最多约 60 秒。
func (r *Runner) reacquireLease(ctx context.Context) (*db.LockHandle, bool) {
	for i := 0; i < 6; i++ {
		lctx, cancel := context.WithTimeout(ctx, dbOpTimeout)
		next, ok, err := db.TryAdvisoryLockCtx(lctx, r.gdb, db.UpdaterLockID)
		cancel()
		switch {
		case err != nil:
			logger.L().Warn("租约重建失败，稍后重试", zap.Error(err))
		case ok:
			return next, true
		default:
			logger.L().Warn("租约仍被另一个执行器持有，稍后重试")
		}
		if !sleepCtx(ctx, 10*time.Second) {
			return nil, false
		}
	}
	return nil, false
}

// reportState 上报节点心跳（"这台机器装没装、懂不懂两段式、跑的是哪一版"）。
func (r *Runner) reportState(ctx context.Context) {
	// 心跳是诊断写入：它不能因为库慢而把主循环/看门狗拖住。
	actx, cancel := context.WithTimeout(ctx, dbOpTimeout)
	defer cancel()
	err := r.svc.UpsertAgentState(actx, releaseupdate.AgentState{
		Executor: r.p.Kind,
		Host:     r.host,
		// 协议版本，不是二进制版本：后端用 Atoi(version) >= AgentModeVersion 判断
		// 执行器懂不懂两段式，写成 "v2.5.0" 会让它解析失败并永久判成 agent_outdated。
		Version: protocolVersion(),
		// 执行器二进制的真实构建号：界面的"更新程序过旧"要能说出到底旧在哪一版。
		// 由 main.go 在进程启动时注入，systemd 直接拉起 updater 也拿得到。
		BuildVersion: os.Getenv("LD_BUILD_VERSION"),
		RepoPath:     r.p.RepoRoot,
		CurrentTag:   r.p.currentTag(),
	})
	if err != nil {
		r.setLastErr(err.Error())
		logger.L().Warn("上报执行器心跳失败", zap.Error(err))
	} else {
		r.lastHeartbeatOK.Store(time.Now().UnixNano())
		r.setLastErr("")
	}
	r.writeState()
}

func (r *Runner) setLastErr(msg string) {
	r.lastErrMu.Lock()
	r.lastErr = msg
	r.lastErrMu.Unlock()
}

// writeState 原子写自检文件；失败只忽略（/run 不可写时不影响更新）。
func (r *Runner) writeState() {
	r.lastErrMu.Lock()
	lastErr := r.lastErr
	r.lastErrMu.Unlock()
	st := map[string]any{
		"pid":                  os.Getpid(),
		"version":              os.Getenv("LD_BUILD_VERSION"),
		"host":                 r.host,
		"last_loop_at":         r.lastLoop.Load(),
		"last_heartbeat_ok_at": r.lastHeartbeatOK.Load(),
		"job_active":           r.jobActive.Load(),
		"last_error":           lastErr,
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return
	}
	tmp := statePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, statePath)
}

// execute 执行一条任务；返回 true 表示"本次真的切换过，进程该退出让新版接管"。
//
// 错误不向外抛：所有失败都已经落成任务行的终态，向外抛只会让主循环以为
// "库出问题了"而重试 —— 重试一条已经失败的任务正是要避免的。
func (r *Runner) execute(ctx context.Context, job *model.ReleaseUpdateJob) (exit bool) {
	// 进度心跳：构建是分钟级的阻塞调用，只有独立的 goroutine 能继续刷。
	hbCtx, stopHB := context.WithCancel(ctx)
	defer stopHB()
	go r.heartbeat(hbCtx, job.ID)

	// 1) 回退点与数据指纹：**任何破坏性动作之前**，包括 Prepare。
	//
	// 顺序不变量：Capture 必须在 Prepare **之前**。Prepare 会把工作区 checkout
	// 到目标 tag（本地平台），checkout 之后再读 HEAD 拿到的是"新版本"的提交，
	// 于是回退点直接记错 —— 回滚后是"旧二进制 + 新源码"，状态却记成 rolled_back。
	// 切完再记也已经晚了：那时"回退到哪"只能靠猜。
	ref, err := r.plat.Capture(ctx, job)
	if err != nil {
		r.finishFailed(ctx, job, codeOf(err, releaseupdate.CodeRollbackUnavailable), err.Error(), err)
		return false
	}
	ectx, ecancel := dbctx(ctx)
	epochBefore, err := dataEpoch(ectx, r.gdb)
	ecancel()
	if err != nil {
		// 读不到迁移指纹就没法判断"回滚是否安全"，按"无路可退"处理，不动任何东西。
		r.finishFailed(ctx, job, releaseupdate.CodeRollbackUnavailable, "读不到数据库，无法确认回滚是否安全："+err.Error(), err)
		return false
	}
	rctx, rcancel := dbctx(ctx)
	err = r.svc.SetRollbackPoint(rctx, job.ID, ref.Value, ref.Kind, epochBefore)
	rcancel()
	if err != nil {
		r.finishFailed(ctx, job, releaseupdate.CodeRollbackUnavailable, "写回退点失败，已中止（不带着无退路的更新往下走）", err)
		return false
	}

	// 2) 准备产物（apply 例外：产物早就下好了，直接从库里重建）
	st, ok := r.prepareStage(ctx, job)
	if !ok {
		return false
	}
	if job.Mode == releaseupdate.ModePrepare {
		sctx, scancel := dbctx(ctx)
		err := r.svc.MarkStaged(sctx, job.ID, st.Artifact)
		scancel()
		if err != nil {
			// 只记日志会让任务停在 building，90s 后被 Sweep 判成 agent_lost
			// （且触发同版本 10 分钟防抖），而磁盘上其实有一个能用的包。
			// 照实落终态：包已就绪、状态没写进去，人需要知道该重试。
			r.finishFailed(ctx, job, releaseupdate.CodeStagedWriteFailed,
				"更新包已就绪，但状态写入失败（可重试；持续失败请联系运维）："+err.Error(), err)
		}
		return false
	}

	// 3) 备份（切换之前，保证可恢复的数据是"刚刚"的）
	backupPath, err := r.plat.Backup(ctx, job)
	if err != nil {
		r.finishFailed(ctx, job, codeOf(err, releaseupdate.CodeBackupFailed), err.Error(), err)
		return false
	}
	r.advance(ctx, job, releaseupdate.StatusBackingUp, "backup", releaseupdate.ProgBackupDone, "备份完成")

	// 4) 切换
	r.advance(ctx, job, releaseupdate.StatusSwitching, "switch", releaseupdate.ProgSwitchStart,
		"切换中：接口短暂不可用，通常几十秒，最长约 2 分钟")
	if err := r.plat.Switch(ctx, st); err != nil {
		// 失败码优先从命令输出尾部识别；识别不出才回落到 switch_failed。
		code := classifyFailure(detailOf(err))
		if code == "" {
			code = releaseupdate.CodeSwitchFailed
		}
		cause := withDetail(err, collectFailureSnapshot(r.p, ctx))
		return r.rollback(ctx, job, ref, epochBefore, backupPath, code, "切换失败", cause)
	}

	// 5) 校验："进程起来了"不等于"更新成功"，必须是**新版**且依赖可用。
	r.advance(ctx, job, releaseupdate.StatusVerifying, "verify", releaseupdate.ProgVerifyStart, "校验版本与依赖")
	if err := healthWait(ctx, r.p.HealthURL, st.Tag, healthTimeout); err != nil {
		cause := withDetail(err, collectFailureSnapshot(r.p, ctx))
		return r.rollback(ctx, job, ref, epochBefore, backupPath,
			releaseupdate.CodeVerifyFailed, "新版本未通过健康检查", cause)
	}

	// 6) 数据纪元：变了说明期间跑过数据迁移，此时"能回滚"是个谎，必须说清楚。
	actx, acancel := dbctx(ctx)
	epochAfter, epochErr := dataEpoch(actx, r.gdb)
	acancel()
	if epochErr != nil {
		logger.L().Warn("更新后读取迁移指纹失败（结果仍记为成功）", zap.Error(epochErr))
	}
	// 自动更新（--no-health）里 upgrade.sh 记账时新后端可能还没跑完迁移，
	// 会把旧 data_epoch 写进 .release；这里用健康校验后的真实指纹校正。
	if epochAfter != "" {
		if rec, ok := r.plat.(interface{ SyncReleaseEpoch(string) error }); ok {
			if err := rec.SyncReleaseEpoch(epochAfter); err != nil {
				logger.L().Warn("更新后校正 deploy/.release 的 data_epoch 失败（不影响运行）", zap.Error(err))
			}
		}
	}
	// 走到这里说明更新**已经成功**：Switch 无错、healthWait 通过。
	//
	// 即使期间跑过数据迁移，也不该记成 manual_required —— 那样每次带迁移的成功
	// 更新都会把界面切成"停在中间状态"，而服务完全正常（生产事故：v2.5.0 那次
	// 留下的记录只能靠改库清掉）。用 success + 一个提示码表达
	// "已完成，但回退要连带恢复备份"，语义才对。
	finStep, finCode, finMsg := "success", "", "已更新到 "+st.Tag
	if epochBefore != "" && epochAfter != "" && epochAfter != epochBefore {
		finStep, finCode = "epoch_changed", releaseupdate.CodeDataEpochChanged
		finMsg = "更新已完成，但期间执行了数据迁移；如需回退必须连带恢复备份（不能只回退镜像）"
	}
	if err := r.finish(ctx, job, releaseupdate.FinishInput{
		Status:          releaseupdate.StatusSuccess,
		Step:            finStep,
		Code:            finCode,
		Message:         finMsg,
		RollbackResult:  "skipped",
		DataEpochAfter:  epochAfter,
		DataEpochBefore: epochBefore,
		// 两条路径都要带备份路径：message 让人"连带恢复备份"，就得给得出恢复哪一份。
		BackupPath: backupPath,
	}); err != nil {
		// 任何原因没把结论写进库（被判死、超时、断连）都不做镜像回收与自升级：
		// 机器已经是新版，但这一轮不算"记账成功"，先让 systemd 重拉再对账。
		return true
	}
	// 回收旧镜像：只在成功之后（失败/回滚路径正需要它们）。
	if pr, ok := r.plat.(imagePruner); ok {
		pr.PruneImages(ctx)
	}
	// 账记完之后再把执行器自己换成新版。顺序不能反：先保证"这次更新成功"落库，
	// 再去动正在运行的这个二进制 —— 换失败也不该让一次成功的更新显示成失败。
	if u, ok := r.plat.(selfUpgrader); ok {
		if err := u.SelfUpgrade(ctx, st); err != nil {
			logger.L().Warn("执行器自升级失败（不影响本次更新结果，下次装更新包时会再试）", zap.Error(err))
		}
	}
	return true
}

// prepareStage 拿到"重启即生效"的产物；失败时已落终态并返回 ok=false。
func (r *Runner) prepareStage(ctx context.Context, job *model.ReleaseUpdateJob) (Stage, bool) {
	if job.Mode == releaseupdate.ModeApply {
		// 产物早已下好：从库里重建，不重新准备（那会把"下载完成"这个承诺作废）。
		st, err := StageFromJob(job)
		if err != nil {
			r.finishFailed(ctx, job, releaseupdate.CodeRollbackUnavailable,
				"暂存产物已失效（镜像被清理或记录缺失），请重新下载："+err.Error(), err)
			return Stage{}, false
		}
		r.advance(ctx, job, releaseupdate.StatusBackingUp, "backup", releaseupdate.ProgBackupStart, "备份数据库")
		// 切换前复核磁盘上的暂存记录：生产有 DB 与磁盘两个来源，不一致时
		// 后面会白备份一次再失败。本地按 tag 找文件，不会分叉，故为可选能力。
		if v, ok := r.plat.(stageVerifier); ok {
			if err := v.VerifyStage(ctx, job, st); err != nil {
				r.finishFailed(ctx, job, codeOf(err, releaseupdate.CodeStagedExpired), err.Error(), err)
				return Stage{}, false
			}
		}
		return st, true
	}

	r.advance(ctx, job, releaseupdate.StatusFetching, releaseupdate.StepFetchArchive,
		releaseupdate.ProgFetch, "准备更新包")
	// 进度回调只更新内存最新事件，由独立 goroutine 每秒最多写一次 DB；不阻塞下载/拉取。
	pw := newProgressWriter(func(wctx context.Context, ev progressEvent) {
		err := r.svc.Advance(wctx, job.ID, releaseupdate.StatusFetching, ev.step, ev.raw, ev.message)
		if errors.Is(err, releaseupdate.ErrFenced) {
			logger.L().Error("进度写入被拒绝：任务已被判死，本机仍在执行",
				zap.Uint64("id", job.ID), zap.String("step", ev.step))
			return
		}
		logProgressWriteError(err)
	})
	pctx := withProgressReporter(ctx, pw.Report)
	st, err := r.plat.Prepare(pctx, job)
	pw.Stop()
	if err != nil {
		r.finishFailed(ctx, job, codeOf(err, releaseupdate.CodeBuildFailed), err.Error(), err)
		return Stage{}, false
	}
	r.advance(ctx, job, releaseupdate.StatusBuilding, "build", releaseupdate.ProgStageDone, "更新包已就绪")
	return st, true
}

// rollback 尝试回滚一次；返回"进程是否该退出"。
//
// 两种"不能自动回滚"必须先说清楚，否则回滚会把事故升级成数据事故：
//   - 期间跑过数据迁移：回退镜像得到"旧代码 + 已改过的数据"；
//   - 没有备份：唯一能恢复数据的东西不存在。
func (r *Runner) rollback(ctx context.Context, job *model.ReleaseUpdateJob, ref RollbackRef,
	epochBefore, backupPath, code, msg string, cause error) bool {

	bctx, bcancel := dbctx(ctx)
	epochNow, epochErr := dataEpoch(bctx, r.gdb)
	bcancel()
	if epochErr != nil {
		logger.L().Warn("回滚前读取迁移指纹失败", zap.Error(epochErr))
	}
	if epochBefore != "" && epochNow != "" && epochNow != epochBefore {
		note := msg + "；新版本已执行数据迁移，未自动回滚。请按诊断恢复。"
		if backupPath == "" {
			note += "本次没有可用备份。"
		} else {
			note += "需连带恢复备份 " + backupPath + "。"
		}
		// 走到这里意味着**放弃了自动回滚**：容器可能停在新版本起不来的状态。
		// 不说这一句，界面读起来像"更新已完成"，而站点可能是 502。
		note += "服务当前可能不可用，请先确认。"
		r.finish(ctx, job, releaseupdate.FinishInput{
			Status:  releaseupdate.StatusManualNeeded,
			Step:    "epoch_changed",
			Code:    releaseupdate.CodeDataEpochChanged,
			Message: note,
			Detail:  r.failureDetail(ctx, cause),
			// 不是"无需回滚"，是"该回滚但放弃了"——后果完全相反，不能共用 skipped。
			RollbackResult:  "skipped_epoch_changed",
			DataEpochAfter:  epochNow,
			DataEpochBefore: epochBefore,
			BackupPath:      backupPath,
		})
		return true
	}

	r.advance(ctx, job, releaseupdate.StatusRollingBack, "rollback", releaseupdate.ProgRollback, "校验未通过，正在回滚到上一版")
	if err := r.plat.Rollback(ctx, job, ref); err != nil {
		rollbackCause := withDetail(err, collectFailureSnapshot(r.p, ctx))
		r.finish(ctx, job, releaseupdate.FinishInput{
			Status:          releaseupdate.StatusManualNeeded,
			Step:            "rollback_failed",
			Code:            codeOf(err, releaseupdate.CodeRollbackFailed),
			Message:         msg + "，且回滚未成功；服务可能不可用，请立即按诊断处理。",
			Detail:          joinDetail(r.failureDetail(ctx, cause), detailOf(rollbackCause)),
			RollbackResult:  "failed",
			DataEpochAfter:  epochNow,
			DataEpochBefore: epochBefore,
			BackupPath:      backupPath,
		})
		return true
	}
	r.finish(ctx, job, releaseupdate.FinishInput{
		Status:          releaseupdate.StatusRolledBack,
		Step:            "rolled_back",
		Code:            code,
		Message:         msg + "，已自动回滚到上一版。详细原因见诊断。",
		Detail:          r.failureDetail(ctx, cause),
		RollbackResult:  "ok",
		DataEpochAfter:  epochNow,
		DataEpochBefore: epochBefore,
		BackupPath:      backupPath,
	})
	return true
}

// heartbeat 每 10s 刷一次任务心跳，直到任务结束（ctx 被取消）。
func (r *Runner) heartbeat(ctx context.Context, id uint64) {
	t := time.NewTicker(heartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			hctx, cancel := context.WithTimeout(ctx, dbOpTimeout)
			err := r.svc.Heartbeat(hctx, id)
			cancel()
			if err != nil && ctx.Err() == nil {
				logger.L().Warn("刷新任务心跳失败", zap.Uint64("id", id), zap.Error(err))
			}
		}
	}
}

// advance 推进一步进度（失败只记日志：进度写不进去不该中断一次更新）。
func (r *Runner) advance(ctx context.Context, job *model.ReleaseUpdateJob, status, step string, p int16, msg string) {
	dctx, cancel := context.WithTimeout(ctx, dbOpTimeout)
	defer cancel()
	if err := r.svc.Advance(dctx, job.ID, status, step, p, msg); err != nil {
		if errors.Is(err, releaseupdate.ErrFenced) {
			// 进度被拒说明这行已被判死：本机还在跑，库里已经"结束"了。
			logger.L().Error("进度写入被拒绝：任务已被判死，本机仍在执行",
				zap.Uint64("id", job.ID), zap.String("status", status))
			return
		}
		logger.L().Warn("写入进度失败", zap.Uint64("id", job.ID), zap.String("status", status), zap.Error(err))
	}
}

// finishFailed 落到 failed 终态。
func (r *Runner) finishFailed(ctx context.Context, job *model.ReleaseUpdateJob, code, msg string, cause error) {
	r.finish(ctx, job, releaseupdate.FinishInput{
		Status:  releaseupdate.StatusFailed,
		Step:    "failed",
		Code:    code,
		Message: msg,
		Detail:  r.failureDetail(ctx, cause),
	})
}

// failureDetail 统一取失败现场：错误自带的 Detail 优先，否则采集一次快照。
// 采集即脱敏：终态写入被拒时详情会直接进 journal，那条路径不经过 Finish。
func (r *Runner) failureDetail(ctx context.Context, cause error) string {
	if d := strings.TrimSpace(detailOf(cause)); d != "" {
		return releaseupdate.RedactSecrets(d)
	}
	return releaseupdate.RedactSecrets(collectFailureSnapshot(r.p, ctx))
}

// joinDetail 拼接多段现场，跳过空段。
func joinDetail(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n\n")
}

// clipLog 把详情压到适合进 journal 的长度（终态写入失败时至少留下现场）。
func clipLog(s string) string {
	const max = 2000
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// finish 落终态（统一收口，保证 progress=100 与 finished_at 一起写）。
// finish 落终态，返回写入结果。
//
// 返回 ErrFenced 表示这行已被判死（Sweep 先落了终态），**本次结论没有写进去**。
// 调用方必须据此停止后续动作：继续做镜像回收与自升级，会把"库说中断、机器已是新版"
// 从"可能"坐实成"既成事实"，而事后没人能从库里看出来。
func (r *Runner) finish(ctx context.Context, job *model.ReleaseUpdateJob, in releaseupdate.FinishInput) error {
	dctx, cancel := context.WithTimeout(ctx, dbOpTimeout)
	defer cancel()
	err := r.svc.Finish(dctx, job.ID, in)
	switch {
	case errors.Is(err, releaseupdate.ErrFenced):
		logger.L().Error("任务已被判死，本次结论未写入（库里的状态可能与机器实际不符）",
			zap.Uint64("id", job.ID), zap.String("would_be", in.Status), zap.String("code", in.Code),
			zap.String("detail", clipLog(in.Detail)),
			zap.String("hint", "用 release_agent_state.current_tag 与 docker ps 对账后再决定是否重试"))
	case err != nil:
		logger.L().Error("写入任务终态失败", zap.Uint64("id", job.ID),
			zap.String("status", in.Status), zap.String("detail", clipLog(in.Detail)), zap.Error(err))
	default:
		logger.L().Info("任务结束", zap.Uint64("id", job.ID),
			zap.String("status", in.Status), zap.String("code", in.Code), zap.String("message", in.Message))
	}
	return err
}

// sleepCtx 睡 d，ctx 结束则提前返回 false。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// currentTag 是心跳里上报的"本机跑的是哪一版"，纯粹给人看。
//
// 只读 deploy/.release（生产由 tag-release.sh 唯一写入），本地没有这个文件就上报空 ——
// 本地的"当前版本"由后端自己的 /api/health 回答，不在这里造第二个来源。
func (p *Params) currentTag() string {
	if p.Kind != releaseupdate.ExecutorAgent {
		return ""
	}
	kv, err := readKV(filepath.Join(p.DeployDir, ".release"))
	if err != nil {
		return ""
	}
	return kv["version"]
}
