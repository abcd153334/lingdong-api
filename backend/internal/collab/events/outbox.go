// Package events 负责协作域的事务性 outbox 与通知/活动记录写入。
//
// 所有写入都要求传入事务（*gorm.DB tx）：业务实体、活动审计、通知与 outbox
// 必须在同一事务提交，避免「成员已加入但通知丢失」这类半状态。
package events

import (
	"encoding/json"
	"strconv"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/ulid"
)

// outbox 事件类型（WS Dispatcher 按类型路由到对应通道）。
const (
	EventNotificationCreated = "notify.created"
	EventActivityCreated     = "activity.created"
	EventMemberChanged       = "project.member.changed"
	EventInvitationChanged   = "project.invitation.changed"
	EventChatMessage         = "chat.message"
	EventChatMessageUpdated  = "chat.message.updated"
	EventChatRead            = "chat.read"
	EventTaskChanged         = "task.changed"
	EventProjectionChanged   = "projection.changed"
	// EventStorageUsageChanged 是用户级存储用量失效通知：客户端收到后重取权威用量，
	// 不消费事件载荷里的数值（避免乱序与第二真相）。
	EventStorageUsageChanged = "storage.usage.changed"
)

// EnqueueStorageUsageChanged 入队一条用户存储用量失效事件（project_id 为空：
// 它属于用户而非项目，不能被项目级孤儿清理删除）。
//
// 同一用户已有未处理事件时不重复插入（配合部分索引 idx_task_outbox_storage_pending），
// 高频写入只保留一条待分发通知，由分发器合并为一次推送。
func EnqueueStorageUsageChanged(tx *gorm.DB, userID uint64) error {
	if tx == nil || userID == 0 {
		return nil
	}
	uid := strconv.FormatUint(userID, 10)
	var pending int64
	if err := tx.Model(&model.TaskOutbox{}).
		Where("event_type = ? AND processed_at IS NULL AND payload->>'userId' = ?",
			EventStorageUsageChanged, uid).
		Count(&pending).Error; err != nil {
		return err
	}
	if pending > 0 {
		return nil
	}
	_, err := Enqueue(tx, "", "", EventStorageUsageChanged, map[string]any{"userId": uid})
	return err
}

// ClaimBatch 认领一批待分发 outbox（FOR UPDATE SKIP LOCKED）。
//
// 认领在事务内写 claimed_at/claimed_by 并提交；调用方随后处理并 MarkProcessed。
// 进程崩溃时未标记完成的行在 ttl 后可被其他实例重新认领（at-least-once）。
func ClaimBatch(tx *gorm.DB, limit int, worker string, ttl time.Duration) ([]model.TaskOutbox, error) {
	if limit <= 0 {
		limit = 100
	}
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	now := time.Now()
	staleBefore := now.Add(-ttl)
	var rows []model.TaskOutbox
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
		Where("processed_at IS NULL AND (claimed_at IS NULL OR claimed_at < ?)", staleBefore).
		Order("id ASC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return rows, nil
	}
	ids := make([]int64, 0, len(rows))
	for i := range rows {
		ids = append(ids, rows[i].ID)
	}
	if err := tx.Model(&model.TaskOutbox{}).Where("id IN ?", ids).Updates(map[string]any{
		"claimed_at": now,
		"claimed_by": worker,
	}).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].ClaimedAt = &now
		rows[i].ClaimedBy = worker
	}
	return rows, nil
}

// MarkProcessed 标记认领者已完成分发（仅本人认领的行生效）。
func MarkProcessed(tx *gorm.DB, ids []int64, worker string) error {
	if len(ids) == 0 {
		return nil
	}
	return tx.Model(&model.TaskOutbox{}).
		Where("id IN ? AND claimed_by = ?", ids, worker).
		Update("processed_at", time.Now()).Error
}

// PurgeProcessed 清理已完成且超过保留期的 outbox 行。
func PurgeProcessed(tx *gorm.DB, before time.Time) (int64, error) {
	res := tx.Where("processed_at IS NOT NULL AND processed_at < ?", before).Delete(&model.TaskOutbox{})
	return res.RowsAffected, res.Error
}

// Enqueue 追加一条待分发 outbox 记录。
func Enqueue(tx *gorm.DB, projectID, taskID, eventType string, payload any) (int64, error) {
	raw := model.JSON([]byte("{}"))
	if payload != nil {
		j, err := model.NewJSON(payload)
		if err != nil {
			return 0, err
		}
		raw = j
	}
	row := model.TaskOutbox{
		ProjectID: projectID,
		TaskID:    taskID,
		EventType: eventType,
		Payload:   raw,
		CreatedAt: time.Now(),
	}
	if err := tx.Create(&row).Error; err != nil {
		return 0, err
	}
	return row.ID, nil
}

// NotificationView 是通知的对外视图。
func NotificationView(n *model.UserNotification) map[string]any {
	view := map[string]any{
		"id":        n.ID,
		"type":      n.Type,
		"payload":   jsonAny(n.Payload),
		"createdAt": n.CreatedAt.UTC().Format(time.RFC3339),
	}
	if n.ReadAt != nil {
		view["readAt"] = n.ReadAt.UTC().Format(time.RFC3339)
	}
	return view
}

// ActivityView 是活动审计的对外视图。
func ActivityView(a *model.ProjectActivity) map[string]any {
	view := map[string]any{
		"id":        a.ID,
		"projectId": a.ProjectID,
		"actorId":   a.ActorID,
		"action":    a.Action,
		"target":    a.Target,
		"metadata":  jsonAny(a.Metadata),
		"createdAt": a.CreatedAt.UTC().Format(time.RFC3339),
	}
	return view
}

func jsonAny(raw model.JSON) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

// CreateNotification 写入持久化通知 + outbox（供 WS 多设备推送）。
func CreateNotification(tx *gorm.DB, projectID string, userID uint64, typ string, payload any) (*model.UserNotification, error) {
	raw := model.JSON([]byte("{}"))
	if payload != nil {
		j, err := model.NewJSON(payload)
		if err != nil {
			return nil, err
		}
		raw = j
	}
	now := time.Now()
	n := &model.UserNotification{
		ID:        ulid.New(),
		UserID:    userID,
		Type:      typ,
		Payload:   raw,
		CreatedAt: now,
	}
	if err := tx.Create(n).Error; err != nil {
		return nil, err
	}
	if _, err := Enqueue(tx, projectID, "", EventNotificationCreated, map[string]any{
		"userId":       userID,
		"notification": NotificationView(n),
	}); err != nil {
		return nil, err
	}
	return n, nil
}

// CreateActivity 写入项目活动审计 + outbox（供 activity 通道实时推送）。
func CreateActivity(tx *gorm.DB, projectID string, actorID uint64, action, target string, metadata any) (*model.ProjectActivity, error) {
	raw := model.JSON([]byte("{}"))
	if metadata != nil {
		j, err := model.NewJSON(metadata)
		if err != nil {
			return nil, err
		}
		raw = j
	}
	a := &model.ProjectActivity{
		ID:        ulid.New(),
		ProjectID: projectID,
		ActorID:   actorID,
		Action:    action,
		Target:    target,
		Metadata:  raw,
		CreatedAt: time.Now(),
	}
	if err := tx.Create(a).Error; err != nil {
		return nil, err
	}
	if _, err := Enqueue(tx, projectID, "", EventActivityCreated, map[string]any{
		"activity": ActivityView(a),
	}); err != nil {
		return nil, err
	}
	return a, nil
}
