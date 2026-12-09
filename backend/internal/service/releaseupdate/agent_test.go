package releaseupdate

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
)

// jobRow 直接造一条任务行（绕过 Submit 的防抖与唯一索引预检）。
//
// 需要它是因为有些组合 Submit 造不出来：`queued + apply` 只能由 BeginApply 产生，
// 而这里要测的正是"apply 被领取时落在哪个状态"。
func jobRow(t *testing.T, gdb *gorm.DB, status, mode string) *model.ReleaseUpdateJob {
	t.Helper()
	job := &model.ReleaseUpdateJob{
		RequestID:   "req-" + status + "-" + mode,
		TargetTag:   "v2.5.0",
		FromVersion: "v2.5.0",
		Executor:    ExecutorAgent,
		Status:      status,
		Mode:        mode,
		RequestedBy: 7,
		RequestedAt: time.Now(),
	}
	if err := gdb.Create(job).Error; err != nil {
		t.Fatalf("造任务行失败: %v", err)
	}
	return job
}

// TestClaimNextIsolatesExecutor 守住"开发机的执行器绝不领生产任务"。
//
// 这条隔离是 claim SQL 里的 `executor = ?`，一旦漏掉，事故形态是
// "在错误的机器上换了代码" —— 比"更新错了版本"更难收拾。
func TestClaimNextIsolatesExecutor(t *testing.T) {
	gdb := withDB(t)
	svc := New(gdb)
	ctx := context.Background()

	// 注意顺序：唯一索引只允许**一个** active 行（跨 executor 也只允许一个，
	// 多机共库时更新是串行的）。所以这里不能同时造两条 queued，否则第二条
	// 连插入都插不进去 —— 那测的是索引，不是隔离。
	devJob := jobRow(t, gdb, StatusQueued, ModeOneshot)
	if err := gdb.Model(&model.ReleaseUpdateJob{}).Where("id = ?", devJob.ID).
		Update("executor", ExecutorDev).Error; err != nil {
		t.Fatalf("改成 dev 执行器失败: %v", err)
	}

	// agent 执行器看不到 dev 的任务：这条隔离是 claim SQL 里的 `executor = ?`。
	// 漏掉它的事故形态是"在错误的机器上换了代码"。
	if got, err := svc.ClaimNext(ctx, ExecutorAgent, "prod-1"); err != nil || got != nil {
		t.Fatalf("agent 执行器不该领到 dev 任务: job=%+v err=%v", got, err)
	}

	// 释放这一位后再提交一条 agent 任务，验证领取后的状态推进。
	if err := svc.Finish(ctx, devJob.ID, FinishInput{Status: StatusCancelled, Step: "cancelled"}); err != nil {
		t.Fatalf("释放 dev 任务失败: %v", err)
	}
	agentJob, err := svc.Submit(ctx, in("v2.5.1"))
	if err != nil {
		t.Fatalf("提交 agent 任务失败: %v", err)
	}
	got, err := svc.ClaimNext(ctx, ExecutorAgent, "prod-1")
	if err != nil || got == nil || got.ID != agentJob.ID {
		t.Fatalf("agent 执行器没领到自己的任务: job=%+v err=%v", got, err)
	}
	// 领到之后必须已经被推进：还是 queued 的话，别的执行器会再领一次。
	if got.Status != StatusFetching {
		t.Errorf("oneshot 领取后的状态 = %q，期望 %q", got.Status, StatusFetching)
	}
	if got.Attempt != 1 || got.StartedAt == nil || got.LastHeartbeatAt == nil {
		t.Errorf("领取后应记录 attempt=1 / started_at / last_heartbeat_at，实际 %+v", got)
	}
	if again, err := svc.ClaimNext(ctx, ExecutorAgent, "prod-1"); err != nil || again != nil {
		t.Errorf("不该再领到任务: job=%+v err=%v", again, err)
	}
}

// TestClaimNextApplyStartsAtBackup 守住"apply 从备份段开始"。
//
// 落成 fetching 的症状很具体：进度按 prepare 区间（0–60）换算，一上来就显示 100%，
// 然后整个备份+切换过程界面都不动。
func TestClaimNextApplyStartsAtBackup(t *testing.T) {
	gdb := withDB(t)
	svc := New(gdb)
	ctx := context.Background()

	// 直接造一条 queued+apply 的行：这条路径由 BeginApply 产生（staged → apply）。
	job := jobRow(t, gdb, StatusQueued, ModeApply)
	got, err := svc.ClaimNext(ctx, ExecutorAgent, "")
	if err != nil || got == nil {
		t.Fatalf("领取失败: job=%+v err=%v", got, err)
	}
	if got.ID != job.ID {
		t.Fatalf("领到了别的行: %d != %d", got.ID, job.ID)
	}
	if got.Status != StatusBackingUp {
		t.Errorf("apply 领取后的状态 = %q，期望 %q", got.Status, StatusBackingUp)
	}
}

// TestFinishIgnoredAfterCancel 守住终态 CAS。
//
// 没有 CAS 的后果：管理员取消了任务，执行器下一次上报又把它改回 success ——
// 界面上"已取消"的行会自己变成"成功"，而且回滚点信息全被覆盖。
func TestFinishIgnoredAfterCancel(t *testing.T) {
	gdb := withDB(t)
	svc := New(gdb)
	ctx := context.Background()

	raw := jobRow(t, gdb, StatusQueued, ModeOneshot)
	if err := svc.Cancel(ctx, raw.ID); err != nil {
		t.Fatalf("取消失败: %v", err)
	}
	// 必须**显式**告知写入被拒（ErrFenced），而不是静默返回 nil：
	// 执行器拿到 nil 会以为记账成功，接着做镜像回收与自升级，库里却留下"已取消"。
	// 曾经的表现是"库说中断、机器已是新版"，事后无从对账。
	if err := svc.Finish(ctx, raw.ID, FinishInput{Status: StatusSuccess, Step: "success"}); !errors.Is(err, ErrFenced) {
		t.Fatalf("期望 ErrFenced（写入被拒），实际: %v", err)
	}
	cur, err := svc.Get(ctx, raw.ID)
	if err != nil {
		t.Fatalf("读回失败: %v", err)
	}
	if cur.Status == StatusSuccess {
		t.Fatalf("已取消的任务被执行器改成了 success：CAS 失效")
	}
}

// TestUpsertAgentStateIsPerHost 守住"心跳按 executor+host 唯一，不是全局一行"。
//
// 全局一行的后果：两台机器互相覆盖 seen_at，管理台永远只看到一台在线，
// 另一台的更新按钮被永久判成 agent_offline。
func TestUpsertAgentStateIsPerHost(t *testing.T) {
	gdb := withDB(t)
	svc := New(gdb)
	ctx := context.Background()

	for _, host := range []string{"host-a", "host-b"} {
		if err := svc.UpsertAgentState(ctx, AgentState{
			Executor: ExecutorAgent, Host: host, Version: protocolOf(), RepoPath: "/app", CurrentTag: "v2.5.0",
		}); err != nil {
			t.Fatalf("上报 %s 心跳失败: %v", host, err)
		}
	}
	// 再报一次 host-a：必须更新而不是新增（否则表会随重启次数增长）。
	if err := svc.UpsertAgentState(ctx, AgentState{
		Executor: ExecutorAgent, Host: "host-a", Version: protocolOf(), BuildVersion: "v2.9.6",
		RepoPath: "/app", CurrentTag: "v2.6.0",
	}); err != nil {
		t.Fatalf("重复上报失败: %v", err)
	}

	rows, err := svc.AgentStates(ctx)
	if err != nil {
		t.Fatalf("读取心跳失败: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("心跳行数 = %d，期望 2（每台机器一行）", len(rows))
	}
	if got, _ := svc.AgentStateOf(ctx, ExecutorAgent, "host-a"); got == nil || got.CurrentTag != "v2.6.0" {
		t.Errorf("host-a 的心跳没有被更新: %+v", got)
	}
	// 构建号必须落库：界面的"更新程序过旧"要说出旧在哪一版。
	if got, _ := svc.AgentStateOf(ctx, ExecutorAgent, "host-a"); got == nil || got.BuildVersion != "v2.9.6" {
		t.Errorf("host-a 的构建号没有落库: %+v", got)
	}
	// 不传 host 时取该种类最新一条（生产后端在容器里，hostname 对不上宿主机名）。
	if got, _ := svc.AgentStateOf(ctx, ExecutorAgent, ""); got == nil {
		t.Error("不指定 host 时应返回该种类最新一条")
	}
}

// TestAgentStateReadsLatestRow 守住 P0：心跳按 (executor, host) 多行存储，
// 读取必须按 executor 取最新一行，绝不能假设本机固定是 id=1。
//
// 症状复现：id=1 是旧主机/旧执行器的心跳，id=2 是本机刚上报的；旧实现永远读 id=1，
// 管理台显示"更新程序没在运行"，而进程完全正常。
func TestAgentStateReadsLatestRow(t *testing.T) {
	gdb := withDB(t)
	svc := New(gdb)
	ctx := context.Background()

	if err := gdb.Create(&model.ReleaseAgentState{
		ID: 1, Executor: ExecutorAgent, Host: "stale-host",
		Version: protocolOf(), SeenAt: time.Now().Add(-time.Hour),
	}).Error; err != nil {
		t.Fatalf("造旧心跳失败: %v", err)
	}
	if err := gdb.Create(&model.ReleaseAgentState{
		ID: 2, Executor: ExecutorAgent, Host: "live-host",
		Version: protocolOf(), BuildVersion: "v3.1.1", SeenAt: time.Now(),
	}).Error; err != nil {
		t.Fatalf("造新心跳失败: %v", err)
	}
	// 更晚的 dev 行不能抢走 agent 的读取结果。
	if err := gdb.Create(&model.ReleaseAgentState{
		ID: 3, Executor: ExecutorDev, Host: "dev-host",
		Version: protocolOf(), SeenAt: time.Now().Add(time.Minute),
	}).Error; err != nil {
		t.Fatalf("造 dev 心跳失败: %v", err)
	}

	got, err := svc.AgentState(ctx, ExecutorAgent)
	if err != nil {
		t.Fatalf("读取 agent 心跳失败: %v", err)
	}
	if got == nil || got.Host != "live-host" || got.ID != 2 {
		t.Fatalf("应按 executor 取最新一行，实际 %+v", got)
	}
	dev, err := svc.AgentState(ctx, ExecutorDev)
	if err != nil || dev == nil || dev.Host != "dev-host" {
		t.Fatalf("dev 读取不符: %+v, %v", dev, err)
	}
}

// protocolOf 复用生产口径：心跳上报的是协议版本，不是二进制版本。
func protocolOf() string { return strconv.Itoa(AgentModeVersion) }
