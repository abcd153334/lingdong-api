// Package tasks 是画布统一任务内核（唯一任务表 canvas_tasks / 唯一 worker 协议）。
//
// 生命周期：创建批次（互斥 guard + 计费冻结 + outbox）→ worker claim（租约+fence）
// → heartbeat 续租 → complete/fail（fence 条件写 + 终态幂等 + 结算/退款 + 释放 guard）。
package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"go.uber.org/zap"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/events"
	"lingdong-api/internal/collab/notify"
	"lingdong-api/internal/collab/policy"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/ulid"
)

// ── DTO ─────────────────────────────────────────────────────────────────────

type TaskItem struct {
	Kind         string         `json:"kind,omitempty"`
	MediaType    string         `json:"mediaType,omitempty"`
	ModelEntryID string         `json:"modelEntryId,omitempty"`
	Params       map[string]any `json:"params,omitempty"`
}

type CreateBatchInput struct {
	CanvasID       string     `json:"canvasId"`
	NodeID         string     `json:"nodeId"`
	Kind           string     `json:"kind"`
	Items          []TaskItem `json:"items"`
	IdempotencyKey string     `json:"-"`
}

type TaskView struct {
	ID              string          `json:"id"`
	ProjectID       string          `json:"projectId"`
	CanvasID        string          `json:"canvasId"`
	NodeID          string          `json:"nodeId"`
	Kind            string          `json:"kind"`
	MediaType       string          `json:"mediaType,omitempty"`
	ModelEntryID    string          `json:"modelEntryId,omitempty"`
	Params          json.RawMessage `json:"params,omitempty"`
	BatchID         *string         `json:"batchId,omitempty"`
	CreatedBy       uint64          `json:"createdBy"`
	PayerUserID     uint64          `json:"payerUserId"`
	Status          string          `json:"status"`
	WorkerID        string          `json:"workerId,omitempty"`
	FenceToken      int64           `json:"fenceToken,omitempty"`
	Progress        *int            `json:"progress,omitempty"`
	Attempt         int             `json:"attempt"`
	MaxAttempts     int             `json:"maxAttempts"`
	ResultArtifacts json.RawMessage `json:"resultArtifacts,omitempty"`
	ExecState       json.RawMessage `json:"-"`
	AmountMicro     int64           `json:"amountMicro,omitempty"`
	ErrorCode       string          `json:"errorCode,omitempty"`
	ErrorMessage    string          `json:"errorMessage,omitempty"`
	CreatedAt       string          `json:"createdAt"`
	StartedAt       *string         `json:"startedAt,omitempty"`
	FinishedAt      *string         `json:"finishedAt,omitempty"`
}

type BatchView struct {
	ID        string  `json:"id"`
	ProjectID string  `json:"projectId"`
	CanvasID  string  `json:"canvasId"`
	NodeID    string  `json:"nodeId"`
	Kind      string  `json:"kind"`
	Status    string  `json:"status"`
	CreatedBy uint64  `json:"createdBy"`
	CreatedAt string  `json:"createdAt"`
	Finished  *string `json:"finishedAt,omitempty"`
}

func timeStr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func TaskViewOf(t *model.CanvasTask) TaskView {
	return TaskView{
		ID:              t.ID,
		ProjectID:       t.ProjectID,
		CanvasID:        t.CanvasID,
		NodeID:          t.NodeID,
		Kind:            t.Kind,
		MediaType:       t.MediaType,
		ModelEntryID:    t.ModelEntryID,
		Params:          json.RawMessage(t.Params),
		BatchID:         t.BatchID,
		CreatedBy:       t.CreatedBy,
		PayerUserID:     t.PayerUserID,
		Status:          t.Status,
		WorkerID:        t.WorkerID,
		Progress:        t.Progress,
		Attempt:         t.Attempt,
		MaxAttempts:     t.MaxAttempts,
		ResultArtifacts: json.RawMessage(t.ResultArtifacts),
		ExecState:       json.RawMessage(t.ExecState),
		AmountMicro:     t.AmountMicro,
		ErrorCode:       t.ErrorCode,
		ErrorMessage:    t.ErrorMessage,
		CreatedAt:       t.CreatedAt.UTC().Format(time.RFC3339),
		StartedAt:       timeStr(t.StartedAt),
		FinishedAt:      timeStr(t.FinishedAt),
	}
}

func BatchViewOf(b *model.CanvasTaskBatch) BatchView {
	return BatchView{
		ID: b.ID, ProjectID: b.ProjectID, CanvasID: b.CanvasID, NodeID: b.NodeID,
		Kind: b.Kind, Status: b.Status, CreatedBy: b.CreatedBy,
		CreatedAt: b.CreatedAt.UTC().Format(time.RFC3339), Finished: timeStr(b.FinishedAt),
	}
}

type CreateBatchResult struct {
	Batch    BatchView  `json:"batch"`
	Tasks    []TaskView `json:"tasks"`
	Replayed bool       `json:"replayed"`
}

// ── 端口抽象 ────────────────────────────────────────────────────────────────

type PriceRequest struct {
	ProjectID string
	OwnerID   uint64
	ActorID   uint64
	// PayerID 是实际扣费/模型权益主体；0 时回退 ActorID/OwnerID。
	PayerID      uint64
	Kind         string
	MediaType    string
	ModelEntryID string
	Params       map[string]any
}

type PricedItem struct {
	AmountMicro int64
	Snapshot    any
	Modality    string
}

// PricingResolver 由接入层实现（解析模型契约/价目并生成冻结快照）。
type PricingResolver interface {
	Resolve(ctx context.Context, in PriceRequest) (PricedItem, error)
}

type FreezeRequest struct {
	OwnerID uint64
	// PayerID 是实际扣费人；0 时回退 OwnerID（兼容旧调用）。
	PayerID     uint64
	ActorUserID uint64
	ProjectID   string
	TaskID      string
	IdemKey     string
	Modality    string
	AmountMicro int64
	Snapshot    any
}

// BillingPort 是两阶段计费的注入点（生产接 service/billing）。
type BillingPort interface {
	Freeze(ctx context.Context, in FreezeRequest) (billingRef string, err error)
	Settle(ctx context.Context, billingRef string, actualMicro int64) error
	Refund(ctx context.Context, billingRef, reason string) error
}

// Service 是任务内核唯一入口。
type Service struct {
	DB      *gorm.DB
	Billing BillingPort
	Pricing PricingResolver
	Lease   time.Duration
}

func NewService(gdb *gorm.DB) *Service {
	return &Service{DB: gdb, Lease: 2 * time.Minute}
}

func ValidKind(kind string) bool {
	switch kind {
	case model.CanvasTaskKindMediaGeneration, model.CanvasTaskKindLocalModel,
		model.CanvasTaskKindFFmpeg, model.CanvasTaskKindAgentRun,
		model.CanvasTaskKindPrevizRun, model.CanvasTaskKindKiln:
		return true
	default:
		return false
	}
}

// creatableKinds 是当前允许通过创建入口新建的 kind 集合（批次二：6 类全部开放）。
var creatableKinds = map[string]bool{
	model.CanvasTaskKindMediaGeneration: true,
	model.CanvasTaskKindLocalModel:      true,
	model.CanvasTaskKindFFmpeg:          true,
	model.CanvasTaskKindAgentRun:        true,
	model.CanvasTaskKindPrevizRun:       true,
	model.CanvasTaskKindKiln:            true,
}

// CreatableKind 判断 kind 是否允许创建批次/任务。
func CreatableKind(kind string) bool { return creatableKinds[kind] }

func maxAttemptsForKind(kind string) int {
	p := PolicyOf(kind)
	if p.MaxAttempts <= 0 {
		return 1
	}
	return p.MaxAttempts
}

// leaseRetryable 判断租约过期后是否允许重排。
func leaseRetryable(kind string) bool { return PolicyOf(kind).Retryable }

// ── 创建批次 ────────────────────────────────────────────────────────────────

func (s *Service) CreateBatch(ctx context.Context, actorID uint64, project *model.CanvasProject, role string, in CreateBatchInput) (*CreateBatchResult, error) {
	if s == nil || s.DB == nil || project == nil || actorID == 0 {
		return nil, errs.Internal
	}
	if !ValidKind(in.Kind) {
		return nil, errs.CanvasTaskInvalid.WithMessage("不支持的任务类型")
	}
	if !CreatableKind(in.Kind) {
		return nil, errs.CanvasTaskInvalid.WithMessage("该任务类型暂未开放")
	}
	if len(in.Items) == 0 || len(in.Items) > 20 {
		return nil, errs.CanvasTaskInvalid.WithMessage("批次任务数量需在 1 到 20 之间")
	}
	for i := range in.Items {
		if in.Items[i].Kind == "" {
			in.Items[i].Kind = in.Kind
		}
		if !ValidKind(in.Items[i].Kind) {
			return nil, errs.CanvasTaskInvalid.WithMessage("不支持的任务类型")
		}
		if !CreatableKind(in.Items[i].Kind) {
			return nil, errs.CanvasTaskInvalid.WithMessage("该任务类型暂未开放")
		}
	}
	if in.Kind == model.CanvasTaskKindMediaGeneration &&
		(strings.TrimSpace(in.NodeID) == "" || strings.TrimSpace(in.CanvasID) == "") {
		return nil, errs.CanvasTaskInvalid.WithMessage("缺少画布或节点标识")
	}
	ownerID, err := acl.OwnerUserID(s.DB, project.ID)
	if err != nil {
		return nil, err
	}
	pol, err := policy.Parse(project.MemberGenerationPolicy)
	if err != nil {
		return nil, err
	}
	decision, err := policy.Authorize(role, project.MemberGenerationEnabled, pol, actorID, ownerID)
	if err != nil {
		return nil, err
	}
	pol = decision.Policy
	payerID := decision.PayerUserID
	key := strings.TrimSpace(in.IdempotencyKey)
	if key != "" {
		if existing, err := s.findBatchByKey(actorID, project.ID, key); err == nil && existing != nil {
			return existing, nil
		} else if err != nil {
			return nil, err
		}
	}
	if s.Pricing == nil {
		return nil, errs.Internal.WithMessage("任务定价未配置")
	}
	priced := make([]PricedItem, len(in.Items))
	var totalNewAmount int64
	for i := range in.Items {
		item := in.Items[i]
		p, err := s.Pricing.Resolve(ctx, PriceRequest{
			ProjectID: project.ID, OwnerID: ownerID, ActorID: actorID, PayerID: payerID,
			Kind: item.Kind, MediaType: item.MediaType, ModelEntryID: item.ModelEntryID, Params: item.Params,
		})
		if err != nil {
			return nil, err
		}
		if p.AmountMicro < 0 {
			return nil, errs.CanvasTaskInvalid.WithMessage("任务金额非法")
		}
		priced[i] = p
		totalNewAmount += p.AmountMicro
	}
	batchID := ulid.New()
	now := time.Now()
	tasks := make([]model.CanvasTask, len(in.Items))
	for i := range in.Items {
		item := in.Items[i]
		paramsRaw, jerr := model.NewJSON(defaultMap(item.Params))
		if jerr != nil {
			return nil, errs.CanvasTaskInvalid.WithMessage("任务参数非法")
		}
		taskKey := ""
		if key != "" {
			taskKey = fmt.Sprintf("%s:%d", key, i)
		}
		artifactDefault := model.JSON([]byte("[]"))
		tasks[i] = model.CanvasTask{
			ID: ulid.New(), ProjectID: project.ID, CanvasID: in.CanvasID, NodeID: in.NodeID,
			Kind: item.Kind, MediaType: item.MediaType, ModelEntryID: item.ModelEntryID,
			Params: paramsRaw, BatchID: &batchID, IdempotencyKey: taskKey,
			CreatedBy: actorID, PayerUserID: payerID, Status: model.CanvasTaskStatusQueued,
			MaxAttempts: maxAttemptsForKind(item.Kind), ResultArtifacts: artifactDefault, AmountMicro: priced[i].AmountMicro,
			CreatedAt: now,
		}
	}
	// 配额校验、计费冻结与落库必须处于同一临界区（项目级事务 advisory lock）：
	// 否则并发请求会在同一额度快照下同时通过校验，形成配额 TOCTOU。
	refs := make([]string, len(tasks))
	var frozenRefs []string
	refundAll := func(reason string) {
		if s.Billing == nil {
			return
		}
		for _, r := range frozenRefs {
			if r != "" {
				_ = s.Billing.Refund(ctx, r, reason)
			}
		}
	}
	batch := model.CanvasTaskBatch{
		ID: batchID, ProjectID: project.ID, CanvasID: in.CanvasID, NodeID: in.NodeID,
		Kind: in.Kind, CreatedBy: actorID, IdempotencyKey: key,
		Status: "active", CreatedAt: now,
	}
	var replayed *CreateBatchResult
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockQuotaTx(tx, project.ID); err != nil {
			return err
		}
		// 幂等并发：同 key 的另一请求已先落库 → 返回已有结果（本次尚未冻结）。
		if key != "" {
			var existing model.CanvasTaskBatch
			if err := tx.Where("created_by = ? AND project_id = ? AND idempotency_key = ?", actorID, project.ID, key).
				First(&existing).Error; err == nil {
				existingTasks, terr := loadBatchTasks(tx, existing.ID)
				if terr != nil {
					return terr
				}
				replayed = &CreateBatchResult{Batch: BatchViewOf(&existing), Tasks: existingTasks, Replayed: true}
				return nil
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		// 配额校验：成员日/月额度 + 项目总额（锁内查询可见前序已提交的 pending usage / 任务）。
		if err := s.checkMemberQuotaWith(tx, project.ID, actorID, role, pol, len(in.Items), totalNewAmount); err != nil {
			return err
		}
		for i := range tasks {
			if tasks[i].AmountMicro <= 0 {
				continue
			}
			if s.Billing == nil {
				return errs.Internal.WithMessage("计费服务未配置")
			}
			ref, ferr := s.Billing.Freeze(ctx, FreezeRequest{
				OwnerID: ownerID, PayerID: payerID, ActorUserID: actorID, ProjectID: project.ID, TaskID: tasks[i].ID,
				IdemKey: "canvas_task:" + tasks[i].ID, Modality: priced[i].Modality,
				AmountMicro: tasks[i].AmountMicro, Snapshot: priced[i].Snapshot,
			})
			if ferr != nil {
				return ferr
			}
			refs[i] = ref
			frozenRefs = append(frozenRefs, ref)
		}
		// 只有媒体生成按节点互斥占用 guard；非媒体任务不占节点生成 guard。
		if in.Kind == model.CanvasTaskKindMediaGeneration {
			if err := acquireGuardTx(tx, project.ID, in.CanvasID, in.NodeID, batchID); err != nil {
				return err
			}
		}
		if err := tx.Create(&batch).Error; err != nil {
			return err
		}
		for i := range tasks {
			tasks[i].BillingRef = refs[i]
			if err := tx.Create(&tasks[i]).Error; err != nil {
				return err
			}
		}
		views := make([]TaskView, len(tasks))
		for i := range tasks {
			views[i] = TaskViewOf(&tasks[i])
		}
		_, err := events.Enqueue(tx, project.ID, "", events.EventTaskChanged, map[string]any{
			"event": "batch_created", "batch": BatchViewOf(&batch), "tasks": views,
		})
		return err
	})
	if err != nil {
		refundAll("batch create failed")
		return nil, err
	}
	if replayed != nil {
		refundAll("batch idempotent replay")
		return replayed, nil
	}
	views := make([]TaskView, len(tasks))
	for i := range tasks {
		views[i] = TaskViewOf(&tasks[i])
	}
	return &CreateBatchResult{Batch: BatchViewOf(&batch), Tasks: views, Replayed: false}, nil
}

func defaultMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func (s *Service) findBatchByKey(actorID uint64, projectID, key string) (*CreateBatchResult, error) {
	var batch model.CanvasTaskBatch
	err := s.DB.WithContext(context.Background()).
		Where("created_by = ? AND project_id = ? AND idempotency_key = ?", actorID, projectID, key).
		First(&batch).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	tasks, err := loadBatchTasks(s.DB, batch.ID)
	if err != nil {
		return nil, err
	}
	return &CreateBatchResult{Batch: BatchViewOf(&batch), Tasks: tasks, Replayed: true}, nil
}

func loadBatchTasks(gdb *gorm.DB, batchID string) ([]TaskView, error) {
	var rows []model.CanvasTask
	if err := gdb.Where("batch_id = ?", batchID).Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]TaskView, len(rows))
	for i := range rows {
		out[i] = TaskViewOf(&rows[i])
	}
	return out, nil
}

func acquireGuardTx(tx *gorm.DB, projectID, canvasID, nodeID, batchID string) error {
	now := time.Now()
	active := batchID
	guard := model.NodeGenerationGuard{
		ProjectID: projectID, CanvasID: canvasID, NodeID: nodeID,
		ActiveBatchID: &active, UpdatedAt: now,
	}
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&guard)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 1 {
		return nil
	}
	var existing model.NodeGenerationGuard
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("project_id = ? AND canvas_id = ? AND node_id = ?", projectID, canvasID, nodeID).
		First(&existing).Error; err != nil {
		return err
	}
	if existing.ActiveBatchID != nil && *existing.ActiveBatchID != "" {
		var b model.CanvasTaskBatch
		err := tx.Select("id", "status").Where("id = ?", *existing.ActiveBatchID).First(&b).Error
		if err == nil && b.Status == "active" {
			return errs.CanvasTaskConflict
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	return tx.Model(&model.NodeGenerationGuard{}).
		Where("project_id = ? AND canvas_id = ? AND node_id = ?", projectID, canvasID, nodeID).
		Updates(map[string]any{"active_batch_id": batchID, "updated_at": now}).Error
}

// lockQuotaTx 获取项目级配额串行锁（事务级 advisory lock）。
//
// 配额校验（成员日/月次数与金额 + 项目总额）与冻结/落库必须串行：否则并发请求都在
// “额度未占用”快照下通过校验，形成配额 TOCTOU。锁与创建任务的事务同生共死。
func lockQuotaTx(tx *gorm.DB, projectID string) error {
	if tx == nil || strings.TrimSpace(projectID) == "" {
		return errs.Internal
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "canvas_quota:"+projectID).Error
}

// CheckQuota 暴露统一的成员/项目配额校验（/chat 等非任务入口复用同一口径）。
func (s *Service) CheckQuota(ctx context.Context, projectID string, actorID uint64, role string, pol policy.MemberGenerationPolicy, newCount int, newAmount int64) error {
	if s == nil || s.DB == nil {
		return errs.Internal
	}
	return s.checkMemberQuotaWith(s.DB.WithContext(ctx), projectID, actorID, role, pol, newCount, newAmount)
}

func (s *Service) checkMemberQuotaWith(gdb *gorm.DB, projectID string, userID uint64, role string, pol policy.MemberGenerationPolicy, newCount int, newAmount int64) error {
	now := time.Now()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	// 成员日/月额度只约束非 owner；项目总额度对所有角色（含 owner）生效。
	if role != model.ProjectRoleOwner {
		if pol.DailyCount > 0 || pol.DailyAmountMicro > 0 {
			cnt, amt, err := s.userUsageSince(gdb, projectID, userID, dayStart)
			if err != nil {
				return err
			}
			if pol.DailyCount > 0 && int(cnt)+newCount > pol.DailyCount {
				return errs.CanvasMemberQuotaExceeded.WithMessage("成员每日生成次数已达上限")
			}
			if pol.DailyAmountMicro > 0 && amt+newAmount > pol.DailyAmountMicro {
				return errs.CanvasMemberQuotaExceeded.WithMessage("成员每日生成金额已达上限")
			}
		}
		if pol.MonthlyCount > 0 || pol.MonthlyAmountMicro > 0 {
			cnt, amt, err := s.userUsageSince(gdb, projectID, userID, monthStart)
			if err != nil {
				return err
			}
			if pol.MonthlyCount > 0 && int(cnt)+newCount > pol.MonthlyCount {
				return errs.CanvasMemberQuotaExceeded.WithMessage("成员每月生成次数已达上限")
			}
			if pol.MonthlyAmountMicro > 0 && amt+newAmount > pol.MonthlyAmountMicro {
				return errs.CanvasMemberQuotaExceeded.WithMessage("成员每月生成金额已达上限")
			}
		}
	}
	if pol.ProjectTotalAmountMicro > 0 {
		var total int64
		if err := gdb.Table("usages").
			Where("project_id = ? AND status IN ?", projectID, []string{"pending", "settled"}).
			Select("COALESCE(SUM(CASE WHEN status = 'settled' THEN charge ELSE frozen END), 0)").Scan(&total).Error; err != nil {
			return err
		}
		if total+newAmount > pol.ProjectTotalAmountMicro {
			return errs.CanvasMemberQuotaExceeded.WithMessage("项目生成总额度已达上限")
		}
	}
	return nil
}

// userUsageSince 返回成员在窗口内的生成操作数与实际费用：
//   - 次数：任务型生成（媒体/助手/预演）按 canvas_tasks 计；文本 /chat 按 usages 中 chat: 操作号去重计；音频标注按 audio_caption_tasks 计；
//   - 金额：统一取 usages 账本（pending 冻结 / settled 实收），覆盖媒体与 LLM/助手/预演实际消耗。
func (s *Service) userUsageSince(gdb *gorm.DB, projectID string, userID uint64, since time.Time) (count int64, amount int64, err error) {
	var taskCount int64
	if err = gdb.WithContext(context.Background()).Table("canvas_tasks").
		Where("project_id = ? AND created_by = ? AND created_at >= ? AND kind IN ?",
			projectID, userID, since, []string{model.CanvasTaskKindMediaGeneration, model.CanvasTaskKindAgentRun, model.CanvasTaskKindPrevizRun}).
		Count(&taskCount).Error; err != nil {
		return 0, 0, err
	}
	var chatCount int64
	if err = gdb.WithContext(context.Background()).Table("usages").
		Where("project_id = ? AND actor_user_id = ? AND created_at >= ? AND canvas_operation_id LIKE 'chat:%'", projectID, userID, since).
		Distinct("canvas_operation_id").Count(&chatCount).Error; err != nil {
		return 0, 0, err
	}
	var captionCount int64
	if err = gdb.WithContext(context.Background()).Table("audio_caption_tasks").
		Where("project_id = ? AND actor_user_id = ? AND created_at >= ?", projectID, userID, since).
		Count(&captionCount).Error; err != nil {
		return 0, 0, err
	}
	if err = gdb.WithContext(context.Background()).Table("usages").
		Where("project_id = ? AND actor_user_id = ? AND created_at >= ? AND status IN ?", projectID, userID, since, []string{"pending", "settled"}).
		Select("COALESCE(SUM(CASE WHEN status = 'settled' THEN charge ELSE frozen END), 0)").Scan(&amount).Error; err != nil {
		return 0, 0, err
	}
	return taskCount + chatCount + captionCount, amount, nil
}

// ── Worker 协议 ─────────────────────────────────────────────────────────────

func (s *Service) leaseDuration(lease time.Duration) time.Duration {
	if lease > 0 {
		return lease
	}
	if s.Lease > 0 {
		return s.Lease
	}
	return 2 * time.Minute
}

// Claim 领取一条排队任务（FOR UPDATE SKIP LOCKED + fence 递增 + 租约）。
func (s *Service) Claim(ctx context.Context, workerID string, kinds []string, lease time.Duration) (*TaskView, error) {
	if strings.TrimSpace(workerID) == "" {
		return nil, errs.CanvasTaskInvalid.WithMessage("缺少执行节点标识")
	}
	now := time.Now()
	until := now.Add(s.leaseDuration(lease))
	var out *TaskView
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var skipped []string
		for attempt := 0; attempt < 20; attempt++ {
			q := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
				Where("status = ?", model.CanvasTaskStatusQueued)
			if len(kinds) > 0 {
				q = q.Where("kind IN ?", kinds)
			}
			if len(skipped) > 0 {
				q = q.Where("id NOT IN ?", skipped)
			}
			var task model.CanvasTask
			// 空队列是常态（执行节点按轮询领取），用 Limit(1).Find 而不是 First：
			// First 会把「没有排队任务」记成 error 级 record not found，日志被刷屏。
			res := q.Order("CASE WHEN kind = 'ffmpeg' THEN COALESCE((params->>'priority')::int, 0) ELSE 0 END DESC, created_at ASC, id ASC").
				Limit(1).Find(&task)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return nil
			}
			// kind 维度并发上限：超过上限的候选跳过（本事务内已锁，循环取下一个）。
			if capped, err := s.kindCapReachedTx(tx, &task); err != nil {
				return err
			} else if capped {
				skipped = append(skipped, task.ID)
				continue
			}
			task.Status = model.CanvasTaskStatusRunning
			task.WorkerID = workerID
			task.FenceToken++
			task.Attempt++
			task.StartedAt = &now
			task.LeaseExpiresAt = &until
			if err := tx.Model(&model.CanvasTask{}).Where("id = ?", task.ID).Updates(map[string]any{
				"status": task.Status, "worker_id": task.WorkerID, "fence_token": task.FenceToken,
				"attempt": task.Attempt, "started_at": task.StartedAt, "lease_expires_at": until,
			}).Error; err != nil {
				return err
			}
			v := TaskViewOf(&task)
			v.WorkerID = task.WorkerID
			v.FenceToken = task.FenceToken
			out = &v
			_, err := events.Enqueue(tx, task.ProjectID, task.ID, events.EventTaskChanged, map[string]any{
				"event": "task_updated", "task": v,
			})
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// kindCapReachedTx 判断候选任务所属 kind 是否已达并发上限（按 created_by / project 聚合）。
func (s *Service) kindCapReachedTx(tx *gorm.DB, task *model.CanvasTask) (bool, error) {
	p := PolicyOf(task.Kind)
	if p.MaxConcurrentPerUser <= 0 && p.MaxConcurrentPerProject <= 0 {
		return false, nil
	}
	if p.MaxConcurrentPerUser > 0 {
		var count int64
		if err := tx.Model(&model.CanvasTask{}).
			Where("kind = ? AND status = ? AND created_by = ?", task.Kind, model.CanvasTaskStatusRunning, task.CreatedBy).
			Count(&count).Error; err != nil {
			return false, err
		}
		if count >= int64(p.MaxConcurrentPerUser) {
			return true, nil
		}
	}
	if p.MaxConcurrentPerProject > 0 {
		var count int64
		if err := tx.Model(&model.CanvasTask{}).
			Where("kind = ? AND status = ? AND project_id = ?", task.Kind, model.CanvasTaskStatusRunning, task.ProjectID).
			Count(&count).Error; err != nil {
			return false, err
		}
		if count >= int64(p.MaxConcurrentPerProject) {
			return true, nil
		}
	}
	return false, nil
}

// UpdateExecState 按 worker + fence 持久化执行器内部状态（供续跑/重试使用）。
func (s *Service) UpdateExecState(ctx context.Context, taskID, workerID string, fence int64, state any) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	res := s.DB.WithContext(ctx).Model(&model.CanvasTask{}).
		Where("id = ? AND status = ? AND worker_id = ? AND fence_token = ?", taskID, model.CanvasTaskStatusRunning, workerID, fence).
		Update("exec_state", model.JSON(raw))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.CanvasTaskFenced
	}
	return nil
}

// LookupBatch 按幂等键查询已有批次（用于在预发布参考素材前提前回放，避免重复上传）。
func (s *Service) LookupBatch(ctx context.Context, actorID uint64, projectID, key string) (*CreateBatchResult, error) {
	if strings.TrimSpace(key) == "" {
		return nil, nil
	}
	return s.findBatchByKey(actorID, projectID, key)
}

// Heartbeat 续租：校验 worker + fence。
func (s *Service) Heartbeat(ctx context.Context, taskID, workerID string, fence int64, lease time.Duration) (time.Time, error) {
	until := time.Now().Add(s.leaseDuration(lease))
	res := s.DB.WithContext(ctx).Model(&model.CanvasTask{}).
		Where("id = ? AND status = ? AND worker_id = ? AND fence_token = ?", taskID, model.CanvasTaskStatusRunning, workerID, fence).
		Update("lease_expires_at", until)
	if res.Error != nil {
		return time.Time{}, res.Error
	}
	if res.RowsAffected == 0 {
		var task model.CanvasTask
		if err := s.DB.WithContext(ctx).Select("status").Where("id = ?", taskID).First(&task).Error; err == nil {
			if task.Status == model.CanvasTaskStatusCanceled {
				return time.Time{}, errs.CanvasTaskCanceled
			}
		}
		return time.Time{}, errs.CanvasTaskFenced
	}
	return until, nil
}

// Complete 提交终态（幂等 + fence 校验 + 释放 guard + outbox + 结算）。
func (s *Service) Complete(ctx context.Context, taskID, workerID string, fence int64, artifacts json.RawMessage) (*TaskView, error) {
	if len(artifacts) == 0 {
		artifacts = json.RawMessage(`[]`)
	}
	if !json.Valid(artifacts) {
		return nil, errs.CanvasTaskInvalid.WithMessage("产物列表不是合法 JSON")
	}
	var task model.CanvasTask
	// 仅在本次真正完成状态迁移时结算：重复 complete（幂等重放）不得二次结算。
	settledNow := false
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", taskID).First(&task).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.CanvasTaskNotFound
			}
			return err
		}
		if task.Status == model.CanvasTaskStatusSucceeded {
			return nil
		}
		if task.Status == model.CanvasTaskStatusCanceled {
			return errs.CanvasTaskCanceled
		}
		if task.Status != model.CanvasTaskStatusRunning || task.WorkerID != workerID || task.FenceToken != fence {
			return errs.CanvasTaskFenced
		}
		now := time.Now()
		progress := 100
		task.Status = model.CanvasTaskStatusSucceeded
		task.Progress = &progress
		task.ResultArtifacts = model.JSON(artifacts)
		task.FinishedAt = &now
		task.LeaseExpiresAt = nil
		if err := tx.Model(&model.CanvasTask{}).Where("id = ?", task.ID).Updates(map[string]any{
			"status": task.Status, "progress": progress, "result_artifacts": task.ResultArtifacts,
			"finished_at": now, "lease_expires_at": nil,
		}).Error; err != nil {
			return err
		}
		v := TaskViewOf(&task)
		if _, err := events.Enqueue(tx, task.ProjectID, task.ID, events.EventTaskChanged, map[string]any{
			"event": "task_updated", "task": v,
		}); err != nil {
			return err
		}
		if err := finalizeBatchTx(tx, &task); err != nil {
			return err
		}
		settledNow = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	// 结算在终态事务提交之后：失败重试，仍失败标记 billing_settle_pending 由周期补偿重试，
	// 不能把已成功落库的终态再当失败返回或静默忽略。
	if settledNow && task.Status == model.CanvasTaskStatusSucceeded && task.BillingRef != "" && s.Billing != nil {
		if settleErr := s.settleWithRetry(ctx, task.BillingRef, task.AmountMicro); settleErr != nil {
			logger.L().Error("画布任务结算失败，已标记待补偿",
				zap.String("task_id", task.ID), zap.String("billing_ref", task.BillingRef), zap.Error(settleErr))
			_ = s.DB.WithContext(ctx).Model(&model.CanvasTask{}).Where("id = ?", task.ID).
				Update("billing_settle_pending", true).Error
		}
	}
	v := TaskViewOf(&task)
	return &v, nil
}

// settleWithRetry 对结算做指数退避重试；全部失败返回最后一次错误（交由补偿任务处理）。
func (s *Service) settleWithRetry(ctx context.Context, billingRef string, amountMicro int64) error {
	var lastErr error
	backoff := 200 * time.Millisecond
	for attempt := 0; attempt < 3; attempt++ {
		if err := s.Billing.Settle(ctx, billingRef, amountMicro); err == nil {
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
	}
	return lastErr
}

// RetryPendingSettlements 补偿扫描：重试此前结算失败的终态任务（由 worker 周期任务调用）。
func (s *Service) RetryPendingSettlements(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		limit = 20
	}
	var rows []model.CanvasTask
	if err := s.DB.WithContext(ctx).
		Where("billing_settle_pending = ? AND status = ? AND billing_ref <> ''", true, model.CanvasTaskStatusSucceeded).
		Order("finished_at ASC").Limit(limit).Find(&rows).Error; err != nil {
		return 0, err
	}
	if s.Billing == nil {
		return 0, nil
	}
	done := 0
	for i := range rows {
		if err := s.Billing.Settle(ctx, rows[i].BillingRef, rows[i].AmountMicro); err != nil {
			continue
		}
		if err := s.DB.WithContext(ctx).Model(&model.CanvasTask{}).
			Where("id = ?", rows[i].ID).Update("billing_settle_pending", false).Error; err == nil {
			done++
		}
	}
	return done, nil
}

// Fail 上报失败：可重试且未超次数则重新入队，否则失败 + 释放 guard + 退款。
func (s *Service) Fail(ctx context.Context, taskID, workerID string, fence int64, code, message string, retryable bool) (*TaskView, error) {
	var task model.CanvasTask
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", taskID).First(&task).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.CanvasTaskNotFound
			}
			return err
		}
		if task.Status == model.CanvasTaskStatusSucceeded || task.Status == model.CanvasTaskStatusFailed || task.Status == model.CanvasTaskStatusCanceled {
			return nil
		}
		if task.Status != model.CanvasTaskStatusRunning || task.WorkerID != workerID || task.FenceToken != fence {
			return errs.CanvasTaskFenced
		}
		now := time.Now()
		maxAttempts := task.MaxAttempts
		if maxAttempts <= 0 {
			maxAttempts = maxAttemptsForKind(task.Kind)
		}
		if retryable && leaseRetryable(task.Kind) && task.Attempt < maxAttempts {
			task.Status = model.CanvasTaskStatusQueued
			task.WorkerID = ""
			task.LeaseExpiresAt = nil
			task.ErrorCode = code
			task.ErrorMessage = truncate(message, 1000)
			if err := tx.Model(&model.CanvasTask{}).Where("id = ?", task.ID).Updates(map[string]any{
				"status": task.Status, "worker_id": "", "lease_expires_at": nil,
				"error_code": task.ErrorCode, "error_message": task.ErrorMessage,
			}).Error; err != nil {
				return err
			}
			v := TaskViewOf(&task)
			_, err := events.Enqueue(tx, task.ProjectID, task.ID, events.EventTaskChanged, map[string]any{
				"event": "task_requeued", "task": v,
			})
			return err
		}
		task.Status = model.CanvasTaskStatusFailed
		task.ErrorCode = code
		task.ErrorMessage = truncate(message, 1000)
		task.FinishedAt = &now
		task.LeaseExpiresAt = nil
		if err := tx.Model(&model.CanvasTask{}).Where("id = ?", task.ID).Updates(map[string]any{
			"status": task.Status, "error_code": task.ErrorCode, "error_message": task.ErrorMessage,
			"finished_at": now, "lease_expires_at": nil,
		}).Error; err != nil {
			return err
		}
		v := TaskViewOf(&task)
		if _, err := events.Enqueue(tx, task.ProjectID, task.ID, events.EventTaskChanged, map[string]any{
			"event": "task_updated", "task": v,
		}); err != nil {
			return err
		}
		return finalizeBatchTx(tx, &task)
	})
	if err != nil {
		return nil, err
	}
	if task.Status == model.CanvasTaskStatusFailed && task.BillingRef != "" && s.Billing != nil {
		if err := s.Billing.Refund(ctx, task.BillingRef, message); err != nil {
			return nil, err
		}
	}
	v := TaskViewOf(&task)
	return &v, nil
}

// Cancel 取消任务（用户/管理命令）：终态后幂等返回，未终态则取消并退款。
func (s *Service) Cancel(ctx context.Context, projectID, taskID string, actorID uint64) (*TaskView, error) {
	var task model.CanvasTask
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND project_id = ?", taskID, projectID).First(&task).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.CanvasTaskNotFound
			}
			return err
		}
		if task.Status == model.CanvasTaskStatusSucceeded || task.Status == model.CanvasTaskStatusFailed || task.Status == model.CanvasTaskStatusCanceled {
			return nil
		}
		now := time.Now()
		task.Status = model.CanvasTaskStatusCanceled
		task.FinishedAt = &now
		task.LeaseExpiresAt = nil
		task.ErrorCode = "canceled"
		task.ErrorMessage = "任务已取消"
		if err := tx.Model(&model.CanvasTask{}).Where("id = ?", task.ID).Updates(map[string]any{
			"status": task.Status, "finished_at": now, "lease_expires_at": nil,
			"error_code": task.ErrorCode, "error_message": task.ErrorMessage,
		}).Error; err != nil {
			return err
		}
		v := TaskViewOf(&task)
		if _, err := events.Enqueue(tx, task.ProjectID, task.ID, events.EventTaskChanged, map[string]any{
			"event": "task_updated", "task": v, "actorId": actorID,
		}); err != nil {
			return err
		}
		if err := finalizeBatchTx(tx, &task); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// 幂等重放也安全：Refund 对已释放/已结算视为成功（此时会尝试补退上一次失败遗留的冻结），
	// 因此重试 Cancel 不会二次退款，但能补回首次退款失败丢失的金额。
	if task.Status == model.CanvasTaskStatusCanceled && task.BillingRef != "" && s.Billing != nil {
		var refundErr error
		for attempt := 0; attempt < 3; attempt++ {
			if err := s.Billing.Refund(ctx, task.BillingRef, "canceled"); err == nil {
				refundErr = nil
				break
			} else {
				refundErr = err
				if attempt < 2 {
					time.Sleep(time.Duration(100*(1<<attempt)) * time.Millisecond)
				}
			}
		}
		if refundErr != nil {
			return nil, refundErr
		}
	}
	v := TaskViewOf(&task)
	return &v, nil
}

// ReapExpired 回收租约过期的 running 任务（重排或失败退款）。
func (s *Service) ReapExpired(ctx context.Context, now time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = 50
	}
	var expired []model.CanvasTask
	if err := s.DB.WithContext(ctx).
		Where("status = ? AND lease_expires_at IS NOT NULL AND lease_expires_at < ?", model.CanvasTaskStatusRunning, now).
		Order("lease_expires_at ASC").Limit(limit).Find(&expired).Error; err != nil {
		return 0, err
	}
	reaped := 0
	for i := range expired {
		t := &expired[i]
		// previz 禁止自动重跑：租约过期直接失败（retryable=false）；其余 kind 按重试上限重排。
		if _, err := s.Fail(ctx, t.ID, t.WorkerID, t.FenceToken, "lease_expired", "执行节点租约过期", leaseRetryable(t.Kind)); err != nil {
			continue
		}
		reaped++
	}
	return reaped, nil
}

// GetTask 返回任务详情（项目范围）。
func (s *Service) GetTask(ctx context.Context, projectID, taskID string) (*TaskView, error) {
	var task model.CanvasTask
	if err := s.DB.WithContext(ctx).Where("id = ? AND project_id = ?", taskID, projectID).First(&task).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.CanvasTaskNotFound
		}
		return nil, err
	}
	v := TaskViewOf(&task)
	return &v, nil
}

// FindByClientTaskID 按客户端任务号（params.taskId）查任务。
//
// 客户端持久化的任务标识是自己生成的 UUID（用于重连恢复、取消与写回），
// 而内核主键是服务端 ULID；跨端/刷新后只能凭 params 里的客户端任务号定位。
func (s *Service) FindByClientTaskID(ctx context.Context, projectID, clientTaskID string) (*TaskView, error) {
	if strings.TrimSpace(projectID) == "" || strings.TrimSpace(clientTaskID) == "" {
		return nil, errs.CanvasTaskNotFound
	}
	var task model.CanvasTask
	if err := s.DB.WithContext(ctx).
		Where("project_id = ? AND params->>'taskId' = ?", projectID, clientTaskID).
		Order("created_at DESC, id DESC").First(&task).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.CanvasTaskNotFound
		}
		return nil, err
	}
	v := TaskViewOf(&task)
	return &v, nil
}

// FindByRunID 按客户端运行标识查任务（params.runId / params.requestId / params.request.requestId）。
//
// 非媒体任务以 runId/requestId 定位（停止、回填、状态查询都只带它），
// 内核主键是服务端 ULID，因此必须同时支持按运行标识反查。
func (s *Service) FindByRunID(ctx context.Context, projectID, kind, runID string) (*TaskView, error) {
	if strings.TrimSpace(projectID) == "" || strings.TrimSpace(runID) == "" {
		return nil, errs.CanvasTaskNotFound
	}
	q := s.DB.WithContext(ctx).
		Where("project_id = ? AND (params->>'runId' = ? OR params->>'requestId' = ? OR params->'request'->>'requestId' = ?)",
			projectID, runID, runID, runID)
	if kind != "" {
		q = q.Where("kind = ?", kind)
	}
	var task model.CanvasTask
	if err := q.Order("created_at DESC, id DESC").First(&task).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.CanvasTaskNotFound
		}
		return nil, err
	}
	v := TaskViewOf(&task)
	return &v, nil
}

// CreateTaskInput 是单个非媒体任务的创建入参（媒体生成仍走 CreateBatch）。
type CreateTaskInput struct {
	CanvasID       string         `json:"canvasId"`
	NodeID         string         `json:"nodeId"`
	Kind           string         `json:"kind"`
	MediaType      string         `json:"mediaType,omitempty"`
	ModelEntryID   string         `json:"modelEntryId,omitempty"`
	Params         map[string]any `json:"params,omitempty"`
	IdempotencyKey string         `json:"-"`
}

// CreateTask 创建单个非媒体任务（agent/previz/ffmpeg/local_model/kiln，零计费不冻结）。
//
// 与 CreateBatch 共用同一套角色/成员生成策略校验与幂等语义；不占节点生成 guard。
func (s *Service) CreateTask(ctx context.Context, actorID uint64, project *model.CanvasProject, role string, in CreateTaskInput) (*TaskView, bool, error) {
	if s == nil || s.DB == nil || project == nil || actorID == 0 {
		return nil, false, errs.Internal
	}
	if !ValidKind(in.Kind) || !CreatableKind(in.Kind) {
		return nil, false, errs.CanvasTaskInvalid.WithMessage("不支持的任务类型")
	}
	if in.Kind == model.CanvasTaskKindMediaGeneration {
		return nil, false, errs.CanvasTaskInvalid.WithMessage("媒体生成请使用批次入口")
	}
	ownerID, err := acl.OwnerUserID(s.DB, project.ID)
	if err != nil {
		return nil, false, err
	}
	pol, err := policy.Parse(project.MemberGenerationPolicy)
	if err != nil {
		return nil, false, err
	}
	decision, err := policy.Authorize(role, project.MemberGenerationEnabled, pol, actorID, ownerID)
	if err != nil {
		return nil, false, err
	}
	pol = decision.Policy
	payerID := decision.PayerUserID
	key := strings.TrimSpace(in.IdempotencyKey)
	if key != "" {
		var existing model.CanvasTask
		err := s.DB.WithContext(ctx).
			Where("created_by = ? AND project_id = ? AND idempotency_key = ?", actorID, project.ID, key).
			First(&existing).Error
		if err == nil {
			v := TaskViewOf(&existing)
			return &v, true, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, false, err
		}
	}
	amount := int64(0)
	modality := in.Kind
	var snapshot any
	if s.Pricing != nil {
		priced, priceErr := s.Pricing.Resolve(ctx, PriceRequest{
			ProjectID: project.ID, OwnerID: ownerID, ActorID: actorID, PayerID: payerID,
			Kind: in.Kind, MediaType: in.MediaType, ModelEntryID: in.ModelEntryID, Params: in.Params,
		})
		if priceErr != nil {
			return nil, false, priceErr
		}
		if priced.AmountMicro < 0 {
			return nil, false, errs.CanvasTaskInvalid.WithMessage("任务金额非法")
		}
		amount, modality, snapshot = priced.AmountMicro, priced.Modality, priced.Snapshot
	}
	// 免费工具（ffmpeg/local_model/kiln）不计成员付费配额次数；助手/预演按 1 次。
	quotaCount := 0
	switch in.Kind {
	case model.CanvasTaskKindAgentRun, model.CanvasTaskKindPrevizRun:
		quotaCount = 1
	}
	paramsRaw, jerr := model.NewJSON(defaultMap(in.Params))
	if jerr != nil {
		return nil, false, errs.CanvasTaskInvalid.WithMessage("任务参数非法")
	}
	now := time.Now()
	task := model.CanvasTask{
		ID: ulid.New(), ProjectID: project.ID, CanvasID: in.CanvasID, NodeID: in.NodeID,
		Kind: in.Kind, MediaType: in.MediaType, ModelEntryID: in.ModelEntryID,
		Params: paramsRaw, IdempotencyKey: key,
		CreatedBy: actorID, PayerUserID: payerID, Status: model.CanvasTaskStatusQueued,
		MaxAttempts: maxAttemptsForKind(in.Kind), ResultArtifacts: model.JSON([]byte("[]")),
		AmountMicro: amount, CreatedAt: now,
	}
	var replayed *model.CanvasTask
	// 与 CreateBatch 同口径：项目级 advisory lock 内完成幂等复查、配额校验、冻结、落库，
	// 防止并发请求同时通过配额校验（包含 owner 的项目总额与成员的日/月额度）。
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockQuotaTx(tx, project.ID); err != nil {
			return err
		}
		if key != "" {
			var existing model.CanvasTask
			if err := tx.Where("created_by = ? AND project_id = ? AND idempotency_key = ?", actorID, project.ID, key).
				First(&existing).Error; err == nil {
				replayed = &existing
				return nil
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
		if err := s.checkMemberQuotaWith(tx, project.ID, actorID, role, pol, quotaCount, amount); err != nil {
			return err
		}
		if amount > 0 {
			if s.Billing == nil {
				return errs.Internal.WithMessage("计费服务未配置")
			}
			ref, ferr := s.Billing.Freeze(ctx, FreezeRequest{
				OwnerID: ownerID, PayerID: payerID, ActorUserID: actorID, ProjectID: project.ID, TaskID: task.ID,
				IdemKey: "canvas_task:" + task.ID, Modality: modality, AmountMicro: amount, Snapshot: snapshot,
			})
			if ferr != nil {
				return ferr
			}
			task.BillingRef = ref
		}
		if err := tx.Create(&task).Error; err != nil {
			return err
		}
		v := TaskViewOf(&task)
		_, err := events.Enqueue(tx, project.ID, task.ID, events.EventTaskChanged, map[string]any{
			"event": "task_created", "task": v,
		})
		return err
	})
	if err != nil {
		if task.BillingRef != "" && s.Billing != nil {
			_ = s.Billing.Refund(ctx, task.BillingRef, "task create failed")
		}
		return nil, false, err
	}
	if replayed != nil {
		v := TaskViewOf(replayed)
		return &v, true, nil
	}
	notify.Publish(ctx, notify.TaskAnyChannel(), in.Kind)
	v := TaskViewOf(&task)
	return &v, false, nil
}

// CreateSystemTask 由内部通道派生任务（如 previz 派发 Kiln）：调用方已完成授权，不再校验角色/定价。
func (s *Service) CreateSystemTask(ctx context.Context, projectID string, actorID, ownerID uint64, in CreateTaskInput) (*TaskView, error) {
	if s == nil || s.DB == nil || strings.TrimSpace(projectID) == "" || actorID == 0 {
		return nil, errs.Internal
	}
	if !ValidKind(in.Kind) || !CreatableKind(in.Kind) {
		return nil, errs.CanvasTaskInvalid.WithMessage("不支持的任务类型")
	}
	if ownerID == 0 {
		ownerID = actorID
	}
	paramsRaw, jerr := model.NewJSON(defaultMap(in.Params))
	if jerr != nil {
		return nil, errs.CanvasTaskInvalid.WithMessage("任务参数非法")
	}
	now := time.Now()
	task := model.CanvasTask{
		ID: ulid.New(), ProjectID: projectID, CanvasID: in.CanvasID, NodeID: in.NodeID,
		Kind: in.Kind, MediaType: in.MediaType, ModelEntryID: in.ModelEntryID,
		Params: paramsRaw, IdempotencyKey: strings.TrimSpace(in.IdempotencyKey),
		CreatedBy: actorID, PayerUserID: ownerID, Status: model.CanvasTaskStatusQueued,
		MaxAttempts: maxAttemptsForKind(in.Kind), ResultArtifacts: model.JSON([]byte("[]")),
		CreatedAt: now,
	}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&task).Error; err != nil {
			return err
		}
		v := TaskViewOf(&task)
		_, err := events.Enqueue(tx, projectID, task.ID, events.EventTaskChanged, map[string]any{
			"event": "task_created", "task": v,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	notify.Publish(ctx, notify.TaskAnyChannel(), in.Kind)
	v := TaskViewOf(&task)
	return &v, nil
}

// ListProjectTasks 按创建时间倒序列出项目任务。
func (s *Service) ListProjectTasks(ctx context.Context, projectID string, limit int) ([]TaskView, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var rows []model.CanvasTask
	if err := s.DB.WithContext(ctx).Where("project_id = ?", projectID).
		Order("created_at DESC, id DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]TaskView, len(rows))
	for i := range rows {
		out[i] = TaskViewOf(&rows[i])
	}
	return out, nil
}

// finalizeBatchTx 在批次内所有任务终态后更新批次状态、释放 guard 并写 outbox。
func finalizeBatchTx(tx *gorm.DB, task *model.CanvasTask) error {
	if task.BatchID == nil || *task.BatchID == "" {
		return nil
	}
	var batch model.CanvasTaskBatch
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", *task.BatchID).First(&batch).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if batch.Status != "active" {
		return nil
	}
	var rows []model.CanvasTask
	if err := tx.Select("status").Where("batch_id = ?", batch.ID).Find(&rows).Error; err != nil {
		return err
	}
	pending := 0
	failed := 0
	succeeded := 0
	for _, r := range rows {
		switch r.Status {
		case model.CanvasTaskStatusQueued, model.CanvasTaskStatusRunning:
			pending++
		case model.CanvasTaskStatusFailed:
			failed++
		case model.CanvasTaskStatusSucceeded:
			succeeded++
		}
	}
	if pending > 0 {
		return nil
	}
	newStatus := model.CanvasTaskStatusCanceled
	if succeeded == len(rows) && len(rows) > 0 {
		newStatus = model.CanvasTaskStatusSucceeded
	} else if failed > 0 {
		newStatus = model.CanvasTaskStatusFailed
	}
	now := time.Now()
	batch.Status = newStatus
	batch.FinishedAt = &now
	if err := tx.Model(&model.CanvasTaskBatch{}).Where("id = ?", batch.ID).Updates(map[string]any{
		"status": newStatus, "finished_at": now,
	}).Error; err != nil {
		return err
	}
	if err := tx.Model(&model.NodeGenerationGuard{}).
		Where("project_id = ? AND canvas_id = ? AND node_id = ? AND active_batch_id = ?",
			batch.ProjectID, batch.CanvasID, batch.NodeID, batch.ID).
		Updates(map[string]any{"active_batch_id": nil, "updated_at": now}).Error; err != nil {
		return err
	}
	_, err := events.Enqueue(tx, batch.ProjectID, "", events.EventTaskChanged, map[string]any{
		"event": "batch_finished", "batch": BatchViewOf(&batch),
	})
	return err
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
