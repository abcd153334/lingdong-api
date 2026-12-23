package canvasjob

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/notify"
	"lingdong-api/internal/model"
)

// 同步调用的超时与租约节奏。
//
// 结果等待走 notify.Wait（Redis Pub/Sub 通知唤醒，不可用时 500ms 退避查询兜底）。
const (
	CallWaitTimeout = 8 * time.Second
	callLeaseTTL    = 30 * time.Second
	callExpiry      = 30 * time.Second
)

// ErrCallTimeout 服务端等不到执行节点响应。
var ErrCallTimeout = errors.New("canvasjob: 执行节点未响应")

// ErrSessionBusy 同项目已有会话写操作在执行（部分唯一索引兜底）。
var ErrSessionBusy = errors.New("canvasjob: 会话正在被其他操作修改")

// CreateCall 写入一次待执行的同步调用。
//
// 会话类调用带 `file` 时必须定向到持有该会话运行中作业的实例：
// 队列/引导/计划状态都在那个进程的内存里，换一个 worker 会报“回复已结束”。
func CreateCall(ctx context.Context, db *gorm.DB, userID uint64, projectID, op string, payload []byte) (*model.CanvasCall, error) {
	row := model.CanvasCall{
		UserID: userID, ProjectID: projectID, Op: op,
		Payload: model.JSON(payload), Status: model.CanvasCallPending,
		ExpiresAt: time.Now().Add(callExpiry),
	}
	var probe struct {
		File string `json:"file"`
	}
	if len(payload) > 0 && json.Unmarshal(payload, &probe) == nil && strings.TrimSpace(probe.File) != "" {
		var active model.CanvasTask
		err := db.WithContext(ctx).
			Where("kind = ? AND project_id = ? AND params->>'sessionFile' = ? AND status = ?",
				model.CanvasTaskKindAgentRun, projectID, strings.TrimSpace(probe.File), model.CanvasTaskStatusRunning).
			Order("created_at DESC, id DESC").First(&active).Error
		if err == nil {
			row.TargetWorker = active.WorkerID
		}
	}
	if err := db.WithContext(ctx).Create(&row).Error; err != nil {
		if !isUniqueViolation(err) {
			return nil, err
		}
		// 同项目已有未完成的会话写：先清理过期行再试一次；仍冲突说明真的在执行。
		db.WithContext(ctx).Model(&model.CanvasCall{}).
			Where("status = ? AND expires_at < now()", model.CanvasCallPending).
			Updates(map[string]any{"status": model.CanvasCallFailed, "error_code": "call_expired"})
		row.ID = 0
		if retryErr := db.WithContext(ctx).Create(&row).Error; retryErr != nil {
			if isUniqueViolation(retryErr) {
				return nil, ErrSessionBusy
			}
			return nil, retryErr
		}
	}
	notify.Publish(ctx, notify.CallAnyChannel(), op)
	return &row, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// ClaimCall 领走一条待执行调用（`FOR UPDATE SKIP LOCKED`，多实例安全）。
func ClaimCall(ctx context.Context, db *gorm.DB, workerID string, ops []string) (*model.CanvasCall, error) {
	if len(ops) == 0 {
		return nil, nil
	}
	now := time.Now()
	var rows []model.CanvasCall
	err := db.WithContext(ctx).Raw(`
		UPDATE canvas_calls SET lease_owner = ?, lease_until = ?
		WHERE id IN (
			SELECT id FROM canvas_calls
			WHERE status = 'pending' AND expires_at > ? AND op IN ?
			AND (target_worker = '' OR target_worker = ?)
			AND (lease_until IS NULL OR lease_until < ?)
			ORDER BY id
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING *`, workerID, now.Add(callLeaseTTL), now, ops, workerID, now).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &rows[0], nil
}

// FinishCall 写回调用结果（只允许当前租约持有者，防重复写）。
func FinishCall(ctx context.Context, db *gorm.DB, id uint64, workerID, status string, result []byte, errorCode string) error {
	res := db.WithContext(ctx).Model(&model.CanvasCall{}).
		Where("id = ? AND status = ? AND lease_owner = ?", id, model.CanvasCallPending, workerID).
		Updates(map[string]any{
			"status":     status,
			"result":     model.JSON(result),
			"error_code": errorCode,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errors.New("canvasjob: 调用已被处理或已过期")
	}
	notify.Publish(ctx, notify.CallChannel(strconv.FormatUint(id, 10)), status)
	return nil
}

// WaitCall 等待执行节点写回结果：Redis Pub/Sub 通知唤醒，Redis 不可用时由 notify.Wait 退避查询兜底。
func WaitCall(ctx context.Context, db *gorm.DB, id uint64) ([]byte, string, error) {
	var result []byte
	var errorCode string
	done := false
	err := notify.Wait(ctx, notify.CallChannel(strconv.FormatUint(id, 10)), CallWaitTimeout, func() (bool, error) {
		var row model.CanvasCall
		if err := db.WithContext(ctx).First(&row, id).Error; err != nil {
			return false, err
		}
		switch row.Status {
		case model.CanvasCallDone:
			result = []byte(row.Result)
			done = true
			return true, nil
		case model.CanvasCallFailed:
			result = []byte(row.Result)
			errorCode = row.ErrorCode
			done = true
			return true, nil
		}
		return false, nil
	})
	if done {
		return result, errorCode, nil
	}
	if notify.IsTimeout(err) {
		return nil, "", ErrCallTimeout
	}
	if err != nil {
		return nil, "", err
	}
	return nil, "", ErrCallTimeout
}
