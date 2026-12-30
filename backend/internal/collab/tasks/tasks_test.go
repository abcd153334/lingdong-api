package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

// TestTaskKernelClientTaskLookup 守「按客户端任务号（params.taskId）定位任务」：
// 客户端刷新/换端后只有自己生成的 UUID，恢复与取消都必须能命中同一条内核任务。
func TestTaskKernelClientTaskLookup(t *testing.T) {
	gdb := taskTestDB(t)
	now := time.Now()
	const pid = "01TASKPROJECT00000000002"
	project := model.CanvasProject{
		ID: pid, Name: "客户端任务号", Status: model.CanvasProjectStatusEnabled,
		Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := gdb.Create(&project).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.ProjectMember{
		ProjectID: pid, UserID: 10, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	svc := &Service{DB: gdb, Billing: &fakeBilling{}, Pricing: fakePricing{amount: 0}, Lease: time.Minute}
	created, err := svc.CreateBatch(context.Background(), 10, &project, model.ProjectRoleOwner, CreateBatchInput{
		CanvasID: "c1", NodeID: "n1", Kind: model.CanvasTaskKindMediaGeneration,
		Items:          []TaskItem{{Kind: model.CanvasTaskKindMediaGeneration, Params: map[string]any{"taskId": "client-task-1"}}},
		IdempotencyKey: "client-task-1",
	})
	if err != nil {
		t.Fatalf("创建批次失败: %v", err)
	}
	got, err := svc.FindByClientTaskID(context.Background(), pid, "client-task-1")
	if err != nil || got == nil || got.ID != created.Tasks[0].ID {
		t.Fatalf("按客户端任务号查找失败: got=%+v err=%v", got, err)
	}
	if _, err := svc.FindByClientTaskID(context.Background(), pid, "missing-client-task"); !errors.Is(err, errs.CanvasTaskNotFound) {
		t.Fatalf("未知客户端任务号应返回任务不存在，实际 %v", err)
	}
}

func TestValidKindAndTruncate(t *testing.T) {
	for _, k := range []string{
		model.CanvasTaskKindMediaGeneration, model.CanvasTaskKindLocalModel,
		model.CanvasTaskKindFFmpeg, model.CanvasTaskKindAgentRun,
		model.CanvasTaskKindPrevizRun, model.CanvasTaskKindKiln,
	} {
		if !ValidKind(k) {
			t.Fatalf("kind %s 应合法", k)
		}
	}
	if ValidKind("") || ValidKind("unknown") {
		t.Fatal("未知 kind 必须非法")
	}
	if got := truncate("你好世界", 2); got != "你好" {
		t.Fatalf("截断结果错误: %q", got)
	}
}

func TestCreatableKindsAllSixInBatchTwo(t *testing.T) {
	for _, k := range []string{
		model.CanvasTaskKindMediaGeneration, model.CanvasTaskKindLocalModel,
		model.CanvasTaskKindFFmpeg, model.CanvasTaskKindAgentRun,
		model.CanvasTaskKindPrevizRun, model.CanvasTaskKindKiln,
	} {
		if !CreatableKind(k) {
			t.Fatalf("批次二应允许创建 kind=%s", k)
		}
	}
	if CreatableKind("unknown") {
		t.Fatal("未知 kind 不允许创建")
	}
}

func TestCreateBatchNonMediaZeroBillingNoGuard(t *testing.T) {
	gdb := taskTestDB(t)
	now := time.Now()
	const pid = "01TASKPROJECT00000000003"
	project := model.CanvasProject{
		ID: pid, Name: "创建面", Status: model.CanvasProjectStatusEnabled,
		Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	if err := gdb.Create(&project).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.ProjectMember{
		ProjectID: pid, UserID: 10, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	billing := &fakeBilling{}
	svc := &Service{DB: gdb, Billing: billing, Pricing: fakePricing{amount: 0}, Lease: time.Minute}
	created, err := svc.CreateBatch(context.Background(), 10, &project, model.ProjectRoleOwner, CreateBatchInput{
		Kind:  model.CanvasTaskKindFFmpeg,
		Items: []TaskItem{{Kind: model.CanvasTaskKindFFmpeg, Params: map[string]any{"taskId": "ff-1"}}},
	})
	if err != nil {
		t.Fatalf("非媒体任务创建失败: %v", err)
	}
	if created.Tasks[0].AmountMicro != 0 || billing.frozen > 0 {
		t.Fatalf("非媒体任务应零计费不冻结: amount=%d frozen=%d", created.Tasks[0].AmountMicro, billing.frozen)
	}
	var guards int64
	if err := gdb.Model(&model.NodeGenerationGuard{}).Where("project_id = ?", pid).Count(&guards).Error; err != nil {
		t.Fatal(err)
	}
	if guards != 0 {
		t.Fatalf("非媒体任务不应占用节点生成 guard: %d", guards)
	}
	claimed, err := svc.Claim(context.Background(), "worker-1", []string{model.CanvasTaskKindFFmpeg}, time.Minute)
	if err != nil || claimed == nil || claimed.ID != created.Tasks[0].ID {
		t.Fatalf("worker 应能领取非媒体任务: %+v err=%v", claimed, err)
	}
}

type fakePricing struct {
	amount int64
	err    error
}

func (f fakePricing) Resolve(context.Context, PriceRequest) (PricedItem, error) {
	if f.err != nil {
		return PricedItem{}, f.err
	}
	return PricedItem{AmountMicro: f.amount, Snapshot: map[string]any{"model_id": "m1"}, Modality: "image"}, nil
}

type fakeBilling struct {
	mu       sync.Mutex
	frozen   int
	settled  []string
	refunded []string
	// closed 模拟真实账务行的终态：同一 ref 结算/释放后再次 Refund 视为幂等成功，
	// 不产生第二次资金变动（与 SessionBilling.Refund → billing.Release 同口径）。
	closed map[string]bool
}

func (f *fakeBilling) Freeze(_ context.Context, in FreezeRequest) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.frozen++
	return "ref-" + in.TaskID, nil
}

func (f *fakeBilling) Settle(_ context.Context, ref string, _ int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed == nil {
		f.closed = map[string]bool{}
	}
	if f.closed[ref] {
		return nil
	}
	f.closed[ref] = true
	f.settled = append(f.settled, ref)
	return nil
}

func (f *fakeBilling) Refund(_ context.Context, ref, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed == nil {
		f.closed = map[string]bool{}
	}
	if f.closed[ref] {
		return nil
	}
	f.closed[ref] = true
	f.refunded = append(f.refunded, ref)
	return nil
}

const taskTestSchema = "ld_test_canvas_tasks"

func taskTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("LD_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + taskTestSchema).Error; err != nil {
		t.Fatalf("创建 schema 失败: %v", err)
	}
	sep := "?"
	if containsQuestion(dsn) {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+taskTestSchema), silent)
	if err != nil {
		t.Fatalf("打开测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(
		&model.CanvasProject{}, &model.ProjectMember{}, &model.CanvasTask{},
		&model.CanvasTaskBatch{}, &model.NodeGenerationGuard{}, &model.TaskOutbox{},
		&model.AudioCaptionTask{}, &model.Usage{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + taskTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return gdb
}

func containsQuestion(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '?' {
			return true
		}
	}
	return false
}

func TestTaskKernelLifecycleAndGuards(t *testing.T) {
	gdb := taskTestDB(t)
	now := time.Now()
	const pid = "01TASKPROJECT00000000001"
	project := model.CanvasProject{
		ID: pid, Name: "任务测试", Status: model.CanvasProjectStatusEnabled,
		Revision: 1, MemberGenerationEnabled: true,
		MemberGenerationPolicy: model.MustJSON(map[string]any{"dailyCount": 1, "allowedRoles": []string{"editor"}}),
		CreatedAt:              now, UpdatedAt: now,
	}
	if err := gdb.Create(&project).Error; err != nil {
		t.Fatal(err)
	}
	members := []model.ProjectMember{
		{ProjectID: pid, UserID: 10, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now},
		{ProjectID: pid, UserID: 20, Role: model.ProjectRoleEditor, JoinedAt: now, UpdatedAt: now},
	}
	if err := gdb.Create(&members).Error; err != nil {
		t.Fatal(err)
	}
	billing := &fakeBilling{}
	svc := &Service{DB: gdb, Billing: billing, Pricing: fakePricing{amount: 100}, Lease: time.Minute}

	// 成员角色校验：viewer 被拒绝。
	if _, err := svc.CreateBatch(context.Background(), 20, &project, model.ProjectRoleViewer, CreateBatchInput{
		CanvasID: "c1", NodeID: "n1", Kind: model.CanvasTaskKindMediaGeneration,
		Items: []TaskItem{{Kind: model.CanvasTaskKindMediaGeneration}}, IdempotencyKey: "k-viewer",
	}); err == nil {
		t.Fatal("viewer 应被拒绝")
	} else if def, ok := errs.AsDef(err); !ok || def.Code != errs.Forbidden.Code {
		t.Fatalf("viewer 应被拒绝，实际 %v", err)
	}

	// 成员日次数上限 1：第一次成功，同节点活跃期间第二次冲突。
	created, err := svc.CreateBatch(context.Background(), 20, &project, model.ProjectRoleEditor, CreateBatchInput{
		CanvasID: "c1", NodeID: "n1", Kind: model.CanvasTaskKindMediaGeneration,
		Items: []TaskItem{{Kind: model.CanvasTaskKindMediaGeneration}}, IdempotencyKey: "k1",
	})
	if err != nil {
		t.Fatalf("创建批次失败: %v", err)
	}
	if created.Batch.Status != "active" || len(created.Tasks) != 1 || created.Tasks[0].Status != model.CanvasTaskStatusQueued {
		t.Fatalf("批次状态不符: %+v", created)
	}
	// 幂等重放：同 key 返回同一批次，不重复冻结。
	replay, err := svc.CreateBatch(context.Background(), 20, &project, model.ProjectRoleEditor, CreateBatchInput{
		CanvasID: "c1", NodeID: "n1", Kind: model.CanvasTaskKindMediaGeneration,
		Items: []TaskItem{{Kind: model.CanvasTaskKindMediaGeneration}}, IdempotencyKey: "k1",
	})
	if err != nil || !replay.Replayed || replay.Batch.ID != created.Batch.ID {
		t.Fatalf("幂等重放不符: %+v err=%v", replay, err)
	}
	if billing.frozen != 1 {
		t.Fatalf("幂等重放不应再次冻结，冻结次数=%d", billing.frozen)
	}
	// 同节点活跃批次互斥。
	if _, err := svc.CreateBatch(context.Background(), 10, &project, model.ProjectRoleOwner, CreateBatchInput{
		CanvasID: "c1", NodeID: "n1", Kind: model.CanvasTaskKindMediaGeneration,
		Items: []TaskItem{{Kind: model.CanvasTaskKindMediaGeneration}}, IdempotencyKey: "k-conflict",
	}); !errors.Is(err, errs.CanvasTaskConflict) {
		t.Fatalf("同节点并发应冲突，实际 %v", err)
	}
	// 成员超过每日次数上限（换节点也拒绝）。
	if _, err := svc.CreateBatch(context.Background(), 20, &project, model.ProjectRoleEditor, CreateBatchInput{
		CanvasID: "c1", NodeID: "n2", Kind: model.CanvasTaskKindMediaGeneration,
		Items: []TaskItem{{Kind: model.CanvasTaskKindMediaGeneration}}, IdempotencyKey: "k2",
	}); err == nil {
		t.Fatal("成员额度应拒绝")
	} else if def, ok := errs.AsDef(err); !ok || def.Code != errs.CanvasMemberQuotaExceeded.Code {
		t.Fatalf("成员额度应拒绝，实际 %v", err)
	}

	// Worker 领取。
	taskID := created.Tasks[0].ID
	claimed, err := svc.Claim(context.Background(), "worker-1", []string{model.CanvasTaskKindMediaGeneration}, time.Minute)
	if err != nil || claimed == nil || claimed.ID != taskID || claimed.Attempt != 1 {
		t.Fatalf("领取任务失败: %+v err=%v", claimed, err)
	}
	// 再次领取无任务。
	if none, err := svc.Claim(context.Background(), "worker-2", nil, time.Minute); err != nil || none != nil {
		t.Fatalf("无任务时应返回 nil，实际 %+v err=%v", none, err)
	}
	// fence 校验：错误 fence 续租/完成都被拒。
	if _, err := svc.Heartbeat(context.Background(), taskID, "worker-1", 999, time.Minute); !errors.Is(err, errs.CanvasTaskFenced) {
		t.Fatalf("错误 fence 续租应拒绝，实际 %v", err)
	}
	if _, err := svc.Complete(context.Background(), taskID, "worker-1", 999, json.RawMessage(`[]`)); !errors.Is(err, errs.CanvasTaskFenced) {
		t.Fatalf("错误 fence 完成应拒绝，实际 %v", err)
	}
	// 正确 fence 完成。
	done, err := svc.Complete(context.Background(), taskID, "worker-1", claimed.FenceToken, json.RawMessage(`[{"blobId":"b1"}]`))
	if err != nil || done.Status != model.CanvasTaskStatusSucceeded {
		t.Fatalf("完成任务失败: %+v err=%v", done, err)
	}
	// 幂等重复完成不重复结算。
	if _, err := svc.Complete(context.Background(), taskID, "worker-1", claimed.FenceToken, json.RawMessage(`[]`)); err != nil {
		t.Fatalf("重复完成应幂等: %v", err)
	}
	if len(billing.settled) != 1 {
		t.Fatalf("结算次数应只发生一次，实际 %d", len(billing.settled))
	}
	var batch model.CanvasTaskBatch
	if err := gdb.Where("id = ?", created.Batch.ID).First(&batch).Error; err != nil || batch.Status != model.CanvasTaskStatusSucceeded {
		t.Fatalf("批次终态未收敛: %+v err=%v", batch, err)
	}
	// guard 已释放：同节点可再次创建（用 owner 绕过成员日限）。
	next, err := svc.CreateBatch(context.Background(), 10, &project, model.ProjectRoleOwner, CreateBatchInput{
		CanvasID: "c1", NodeID: "n1", Kind: model.CanvasTaskKindMediaGeneration,
		Items: []TaskItem{{Kind: model.CanvasTaskKindMediaGeneration}}, IdempotencyKey: "k3",
	})
	if err != nil {
		t.Fatalf("guard 释放后应可创建: %v", err)
	}
	// 取消未执行任务 → 退款且终态 canceled。
	refundedBefore := len(billing.refunded)
	canceled, err := svc.Cancel(context.Background(), pid, next.Tasks[0].ID, 10)
	if err != nil || canceled.Status != model.CanvasTaskStatusCanceled {
		t.Fatalf("取消失败: %+v err=%v", canceled, err)
	}
	if len(billing.refunded) != refundedBefore+1 {
		t.Fatalf("取消应退款一次，实际 %d", len(billing.refunded)-refundedBefore)
	}
	// 重复取消幂等：不得二次退款。
	if _, err := svc.Cancel(context.Background(), pid, next.Tasks[0].ID, 10); err != nil {
		t.Fatalf("重复取消应幂等: %v", err)
	}
	if len(billing.refunded) != refundedBefore+1 {
		t.Fatalf("重复取消不得二次退款，实际 %d", len(billing.refunded)-refundedBefore)
	}
}
