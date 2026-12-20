package tasks

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/collab/notify"
	"lingdong-api/internal/model"
)

// 任务消息/回调（canvas_task_messages / canvas_task_calls）语义：
// 至少一次投递、按 callId 幂等、过期句柄不可回填；主键关联 canvas_tasks.id + run_id。

const (
	TaskMessageAckTimeout     = 2 * time.Minute
	TaskMessageRedeliverLimit = 3
)

// EnqueueTaskMessage 写一条任务邮箱消息（stop/steer/answer/tool-result 等）。
func EnqueueTaskMessage(ctx context.Context, db *gorm.DB, taskID, runID, kind string, body []byte, ttl time.Duration) error {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	if err := db.WithContext(ctx).Create(&model.CanvasTaskMessage{
		TaskID: taskID, RunID: runID, Kind: kind,
		Body: body, ExpiresAt: time.Now().Add(ttl),
	}).Error; err != nil {
		return err
	}
	// 通知等待中的 worker 长轮询立即返回（Redis 不可用时由 worker 长轮询 fallback 查询兜底）。
	notify.Publish(ctx, notify.TaskMsgChannel(taskID), kind)
	return nil
}

// HasTaskReplyMessage 判断某 callId 的回填消息是否已入队（去重口径：`(callId, kind)`）。
func HasTaskReplyMessage(ctx context.Context, db *gorm.DB, taskID, kind, callID string) (bool, error) {
	var n int64
	err := db.WithContext(ctx).Model(&model.CanvasTaskMessage{}).
		Where("task_id = ? AND kind = ? AND body->>'callId' = ?", taskID, kind, callID).
		Count(&n).Error
	return n > 0, err
}

// AckTaskMessages 确认消息已处理（幂等）。
func AckTaskMessages(ctx context.Context, db *gorm.DB, taskID string, ids []uint64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	res := db.WithContext(ctx).Model(&model.CanvasTaskMessage{}).
		Where("task_id = ? AND id IN ? AND acked_at IS NULL", taskID, ids).
		Update("acked_at", time.Now())
	return res.RowsAffected, res.Error
}

// TakeTaskMessages 取走某 run 的未投递消息（CAS 预占 delivered_at）。
func TakeTaskMessages(ctx context.Context, db *gorm.DB, runID string, limit int) ([]model.CanvasTaskMessage, error) {
	out := make([]model.CanvasTaskMessage, 0)
	if strings.TrimSpace(runID) == "" {
		return out, nil
	}
	if limit <= 0 || limit > 32 {
		limit = 16
	}
	err := db.WithContext(ctx).Raw(`
		UPDATE canvas_task_messages SET delivered_at = now()
		WHERE id IN (
			SELECT id FROM canvas_task_messages
			WHERE run_id = ? AND delivered_at IS NULL AND expires_at > now()
			ORDER BY id
			LIMIT ?
			FOR UPDATE SKIP LOCKED
		)
		RETURNING *`, runID, limit).Scan(&out).Error
	if out == nil {
		out = []model.CanvasTaskMessage{}
	}
	return out, err
}

// ResetStaleTaskMessages 复位「预占超时仍未确认」的消息，并让超限消息立即过期。
func ResetStaleTaskMessages(ctx context.Context, db *gorm.DB) (reset int64, dead int64, err error) {
	secs := int(TaskMessageAckTimeout.Seconds())
	deadRes := db.WithContext(ctx).Exec(`
		UPDATE canvas_task_messages SET expires_at = now()
		WHERE delivered_at IS NOT NULL AND acked_at IS NULL AND expires_at > now()
			AND delivered_at < now() - make_interval(secs => ?)
			AND attempts + 1 >= ?`, secs, TaskMessageRedeliverLimit)
	if deadRes.Error != nil {
		return 0, 0, deadRes.Error
	}
	resetRes := db.WithContext(ctx).Exec(`
		UPDATE canvas_task_messages SET delivered_at = NULL, attempts = attempts + 1
		WHERE delivered_at IS NOT NULL AND acked_at IS NULL AND expires_at > now()
			AND delivered_at < now() - make_interval(secs => ?)
			AND attempts + 1 < ?`, secs, TaskMessageRedeliverLimit)
	if resetRes.Error != nil {
		return 0, deadRes.RowsAffected, resetRes.Error
	}
	return resetRes.RowsAffected, deadRes.RowsAffected, nil
}

// RegisterTaskCall 登记回调句柄（question/canvas/previz），同一 callId 幂等并续期。
func RegisterTaskCall(ctx context.Context, db *gorm.DB, taskID, runID, callID, kind string, ttl time.Duration, payload []byte) error {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	err := db.WithContext(ctx).Create(&model.CanvasTaskCall{
		TaskID: taskID, RunID: runID, CallID: callID, Kind: kind,
		Payload: model.JSON(payload), ExpiresAt: time.Now().Add(ttl),
	}).Error
	if err == nil {
		return nil
	}
	var exist model.CanvasTaskCall
	if findErr := db.WithContext(ctx).Select("id", "replied_at").
		Where("call_id = ?", callID).First(&exist).Error; findErr != nil {
		return err
	}
	if exist.RepliedAt != nil {
		return nil
	}
	if renewErr := db.WithContext(ctx).Model(&model.CanvasTaskCall{}).
		Where("id = ? AND replied_at IS NULL", exist.ID).
		Update("expires_at", time.Now().Add(ttl)).Error; renewErr != nil {
		return err
	}
	return nil
}

// MarkTaskCallReplied 标记回调已回填（幂等）。
func MarkTaskCallReplied(ctx context.Context, db *gorm.DB, callID string) error {
	return db.WithContext(ctx).Model(&model.CanvasTaskCall{}).
		Where("call_id = ? AND replied_at IS NULL", callID).
		Update("replied_at", time.Now()).Error
}

// ErrTaskCallExpired 表示回调句柄登记过但已过有效期。
var ErrTaskCallExpired = errors.New("tasks: 回调句柄已过期")

// LookupTaskCall 按 callId 取回调句柄：未登记返回 (nil, nil)，过期返回 ErrTaskCallExpired。
func LookupTaskCall(ctx context.Context, db *gorm.DB, callID string) (*model.CanvasTaskCall, error) {
	var row model.CanvasTaskCall
	err := db.WithContext(ctx).Where("call_id = ?", callID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !row.ExpiresAt.After(time.Now()) {
		return nil, ErrTaskCallExpired
	}
	return &row, nil
}

// TaskPendingCall 是一条尚未回填的回调（供断线重连补齐）。
type TaskPendingCall struct {
	TaskID      string
	TaskKind    string
	CallID      string
	RunID       string
	NodeID      string
	SessionFile string
	Kind        string
	Payload     model.JSON
}

// PendingTaskCalls 列出项目内仍未回填的回调（任务必须仍在排队/运行）。
func PendingTaskCalls(ctx context.Context, db *gorm.DB, projectID string) ([]TaskPendingCall, error) {
	out := make([]TaskPendingCall, 0, 4)
	err := db.WithContext(ctx).Raw(`
		SELECT c.task_id, t.kind AS task_kind, c.call_id, c.run_id, t.node_id,
		       COALESCE(t.params->>'sessionFile', '') AS session_file,
		       c.kind, c.payload
		FROM canvas_task_calls c
		JOIN canvas_tasks t ON t.id = c.task_id
		WHERE t.project_id = ? AND t.status IN ?
			AND c.replied_at IS NULL AND c.expires_at > now() AND c.payload IS NOT NULL
		ORDER BY c.id`, projectID, []string{model.CanvasTaskStatusQueued, model.CanvasTaskStatusRunning}).Scan(&out).Error
	return out, err
}
