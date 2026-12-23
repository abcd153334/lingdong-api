package canvasapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// 助手运行流（RS2）事件日志：worker 事件先落库去重，再广播；终态必须存在于日志最后一条。
// 运行期客户端只认 (runId, seq) 事件流，不再依赖 live 快照/state 轮询/runStates 轮询。

var errRunStreamGap = errors.New("run stream seq gap")

const (
	runStreamKindAgent  = "agent"
	runStreamKindPreviz = "previz"
	runStreamRetention  = 60 * time.Minute
)

func runStreamKindOf(task *model.CanvasTask) string {
	if task == nil {
		return ""
	}
	switch task.Kind {
	case model.CanvasTaskKindAgentRun:
		return runStreamKindAgent
	case model.CanvasTaskKindPrevizRun:
		return runStreamKindPreviz
	default:
		return ""
	}
}

func runStreamChannelOf(kind string) string {
	if kind == runStreamKindPreviz {
		return "previz"
	}
	return EventAgent
}

func runStreamKindLabel(kind string) string {
	if kind == runStreamKindPreviz {
		return "previz-agent"
	}
	return "canvas-agent"
}

func runStreamStatusOf(task *model.CanvasTask) string {
	if task == nil {
		return "missing"
	}
	switch task.Status {
	case model.CanvasTaskStatusQueued:
		return "queued"
	case model.CanvasTaskStatusRunning:
		return "running"
	case model.CanvasTaskStatusSucceeded:
		return "succeeded"
	case model.CanvasTaskStatusFailed:
		return "failed"
	case model.CanvasTaskStatusCanceled:
		return "canceled"
	default:
		return task.Status
	}
}

// findRunStreamTask 按 project + runId 定位助手任务（agent_run / previz_run）。
func findRunStreamTask(ctx context.Context, projectID, runID string) (*model.CanvasTask, error) {
	var task model.CanvasTask
	err := db.DB.WithContext(ctx).
		Where("project_id = ? AND kind IN ? AND params->>'runId' = ?",
			projectID,
			[]string{model.CanvasTaskKindAgentRun, model.CanvasTaskKindPrevizRun},
			strings.TrimSpace(runID)).
		Order("created_at DESC, id DESC").First(&task).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &task, nil
}

func envelopeField(envelope map[string]any, key string) string {
	value, _ := envelope[key].(string)
	return strings.TrimSpace(value)
}

func eventTypeOf(envelope map[string]any) string {
	event, _ := envelope["event"].(map[string]any)
	if event == nil {
		return ""
	}
	value, _ := event["type"].(string)
	return strings.TrimSpace(value)
}

func isRunStreamTerminalType(eventType string) bool {
	return eventType == "done" || eventType == "error"
}

// validateRunWorkerEnvelope 校验 agent/previz 运行流信封归属、事件形状与可选 seq。
func validateRunWorkerEnvelope(task *model.CanvasTask, channel string, data any) (envelope map[string]any, eventType string, seq int64, hasSeq bool, err error) {
	kind := runStreamKindOf(task)
	if kind == "" || channel != runStreamChannelOf(kind) {
		return nil, "", 0, false, fmt.Errorf("频道与任务类型不一致")
	}
	envelope, ok := data.(map[string]any)
	if !ok {
		return nil, "", 0, false, fmt.Errorf("信封不是对象")
	}
	if envelopeField(envelope, "runId") == "" || envelopeField(envelope, "runId") != taskRunID(task) {
		return nil, "", 0, false, fmt.Errorf("runId 与任务不一致")
	}
	if kind == runStreamKindAgent {
		if envelopeField(envelope, "sessionFile") == "" || envelopeField(envelope, "sessionFile") != taskSessionFile(task) {
			return nil, "", 0, false, fmt.Errorf("sessionFile 与任务不一致")
		}
	} else {
		if envelopeField(envelope, "nodeId") == "" || envelopeField(envelope, "nodeId") != task.NodeID {
			return nil, "", 0, false, fmt.Errorf("nodeId 与任务不一致")
		}
	}
	event, ok := envelope["event"].(map[string]any)
	if !ok {
		return nil, "", 0, false, fmt.Errorf("event 不是对象")
	}
	eventType, _ = event["type"].(string)
	if strings.TrimSpace(eventType) == "" {
		return nil, "", 0, false, fmt.Errorf("event.type 为空")
	}
	rawSeq, present := envelope["seq"]
	if present && rawSeq != nil {
		value, ok := rawSeq.(float64)
		if !ok || value <= 0 || value != float64(int64(value)) || value > 9007199254740991 {
			return nil, "", 0, false, fmt.Errorf("seq 必须为正整数")
		}
		seq = int64(value)
		hasSeq = true
	}
	return envelope, strings.TrimSpace(eventType), seq, hasSeq, nil
}

// appendRunEventWithLock 在事务锁内按连续 seq 落库（重复 seq 跳过，缺口报错）。
func appendRunEventWithLock(tx *gorm.DB, task *model.CanvasTask, envelope map[string]any, eventType string, seq int64, hasSeq bool) (inserted bool, assignedSeq int64, err error) {
	if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", taskRunID(task)).Error; err != nil {
		return false, 0, err
	}
	var last int64
	if err := tx.Raw("SELECT COALESCE(MAX(seq), 0) FROM canvas_run_events WHERE run_id = ?", taskRunID(task)).Scan(&last).Error; err != nil {
		return false, 0, err
	}
	next := last + 1
	if hasSeq {
		if seq <= last {
			var exists int64
			if err := tx.Raw("SELECT 1 FROM canvas_run_events WHERE run_id = ? AND seq = ? LIMIT 1", taskRunID(task), seq).Scan(&exists).Error; err != nil {
				return false, 0, err
			}
			if exists == 1 {
				return false, seq, nil
			}
			return false, 0, errRunStreamGap
		}
		if seq > next {
			return false, 0, errRunStreamGap
		}
		next = seq
	}
	envelope["seq"] = next
	if _, ok := envelope["at"]; !ok {
		envelope["at"] = time.Now().UnixMilli()
	}
	normalized, marshalErr := json.Marshal(envelope)
	if marshalErr != nil {
		return false, 0, marshalErr
	}
	result := tx.Exec(
		`INSERT INTO canvas_run_events (run_id, seq, project_id, kind, type, payload, created_at)
		 VALUES (?, ?, ?, ?, ?, ?::jsonb, now())
		 ON CONFLICT (run_id, seq) DO NOTHING`,
		taskRunID(task), next, task.ProjectID, runStreamKindOf(task), eventType, string(normalized),
	)
	if result.Error != nil {
		return false, 0, result.Error
	}
	return result.RowsAffected > 0, next, nil
}

// ingestWorkerRunEvents 落库一批 agent/previz 信封，返回实际新增（需广播）的事件。
func ingestWorkerRunEvents(ctx context.Context, task *model.CanvasTask, items []workerEvent) (accepted int, inserted []struct {
	Channel string
	Data    map[string]any
}, err error) {
	if len(items) == 0 {
		return 0, nil, nil
	}
	// 预校验并整理，避免事务内半批成功。
	type prepared struct {
		envelope  map[string]any
		eventType string
		seq       int64
		hasSeq    bool
		channel   string
	}
	batch := make([]prepared, 0, len(items))
	var lastSeqInBatch int64
	for index, item := range items {
		channel := strings.TrimSpace(item.Channel)
		if _, allowed := canvasEventChannels[channel]; !allowed {
			return 0, nil, fmt.Errorf("不支持的事件频道：%s", channel)
		}
		if channel != EventAgent && channel != "previz" {
			continue
		}
		envelope, eventType, seq, hasSeq, err := validateRunWorkerEnvelope(task, channel, item.Data)
		if err != nil {
			return 0, nil, fmt.Errorf("第 %d 条助手事件非法：%w", index+1, err)
		}
		if hasSeq {
			if lastSeqInBatch > 0 && seq <= lastSeqInBatch {
				return 0, nil, fmt.Errorf("助手事件 seq 必须随批次严格递增")
			}
			lastSeqInBatch = seq
		}
		batch = append(batch, prepared{envelope, eventType, seq, hasSeq, channel})
	}
	txErr := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, item := range batch {
			ok, _, appendErr := appendRunEventWithLock(tx, task, item.envelope, item.eventType, item.seq, item.hasSeq)
			if appendErr != nil {
				return appendErr
			}
			if ok {
				inserted = append(inserted, struct {
					Channel string
					Data    map[string]any
				}{item.channel, item.envelope})
			}
		}
		return nil
	})
	if txErr != nil {
		return 0, nil, txErr
	}
	return len(inserted), inserted, nil
}

// ensureRunStreamTerminal 在任务终态后保证日志存在唯一终态事件（取消/失败/崩溃兜底）。
// 返回合成的终态信封（若本次新增），供调用方广播；已有终态返回 nil。
func ensureRunStreamTerminal(ctx context.Context, taskID string) map[string]any {
	var task model.CanvasTask
	if err := db.DB.WithContext(ctx).Where("id = ?", taskID).First(&task).Error; err != nil {
		return nil
	}
	synthetic := ensureRunStreamTerminalForTask(ctx, &task)
	if synthetic != nil {
		publishCanvasEvent(task.CreatedBy, task.ProjectID, runStreamChannelOf(runStreamKindOf(&task)), synthetic)
	}
	return synthetic
}

func ensureRunStreamTerminalForTask(ctx context.Context, task *model.CanvasTask) map[string]any {
	if task == nil || runStreamKindOf(task) == "" {
		return nil
	}
	if task.Status != model.CanvasTaskStatusSucceeded && task.Status != model.CanvasTaskStatusFailed && task.Status != model.CanvasTaskStatusCanceled {
		return nil
	}
	runID := taskRunID(task)
	if runID == "" {
		return nil
	}
	var synthetic map[string]any
	err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", runID).Error; err != nil {
			return err
		}
		var terminalCount int64
		if err := tx.Raw("SELECT COUNT(1) FROM canvas_run_events WHERE run_id = ? AND type IN ('done','error')", runID).Scan(&terminalCount).Error; err != nil {
			return err
		}
		if terminalCount > 0 {
			return nil
		}
		var last int64
		if err := tx.Raw("SELECT COALESCE(MAX(seq), 0) FROM canvas_run_events WHERE run_id = ?", runID).Scan(&last).Error; err != nil {
			return err
		}
		nowMs := time.Now().UnixMilli()
		var event map[string]any
		switch task.Status {
		case model.CanvasTaskStatusCanceled:
			event = map[string]any{"type": "done", "status": "canceled", "reason": "stopped", "at": nowMs}
		case model.CanvasTaskStatusFailed:
			message := strings.TrimSpace(task.ErrorMessage)
			if message == "" {
				message = "运行失败"
			}
			event = map[string]any{
				"type": "error", "message": message, "at": nowMs,
				"issue": map[string]any{
					"id": "task:" + runID, "source": "runtime", "severity": "error",
					"message": message, "fatal": true, "at": nowMs,
				},
			}
		default:
			event = map[string]any{"type": "done", "status": "succeeded", "at": nowMs}
		}
		envelope := map[string]any{
			"runId": runID, "seq": last + 1, "at": nowMs, "event": event,
		}
		if runStreamKindOf(task) == runStreamKindPreviz {
			envelope["nodeId"] = task.NodeID
		} else {
			envelope["sessionFile"] = taskSessionFile(task)
		}
		raw, err := json.Marshal(envelope)
		if err != nil {
			return err
		}
		eventType := event["type"].(string)
		result := tx.Exec(
			`INSERT INTO canvas_run_events (run_id, seq, project_id, kind, type, payload, created_at)
			 VALUES (?, ?, ?, ?, ?, ?::jsonb, now()) ON CONFLICT (run_id, seq) DO NOTHING`,
			runID, last+1, task.ProjectID, runStreamKindOf(task), eventType, string(raw),
		)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected > 0 {
			synthetic = envelope
		}
		return nil
	})
	if err != nil {
		return nil
	}
	return synthetic
}

// runStreamGet GET /projects/:pid/runs/:runId/stream?sinceSeq=&limit=
func runStreamGet(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	runID := strings.TrimSpace(c.Param("runId"))
	if runID == "" || strings.ContainsAny(runID, "/\\") || len(runID) > 128 {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	kindHint := strings.TrimSpace(c.Query("kind"))
	kind := runStreamKindAgent
	if kindHint == "previz" || kindHint == "previz-agent" {
		kind = runStreamKindPreviz
	}
	sinceSeq := int64(0)
	if raw := strings.TrimSpace(c.Query("sinceSeq")); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 0 {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		sinceSeq = value
	}
	limit := 200
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		if value > 500 {
			value = 500
		}
		limit = value
	}
	task, err := findRunStreamTask(c.Request.Context(), acc.Project.ID, runID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if task == nil {
		response.OK(c, gin.H{
			"runId": runID, "kind": runStreamKindLabel(kind), "status": "missing",
			"lastSeq": 0, "events": []json.RawMessage{}, "expired": true,
		})
		return
	}
	kind = runStreamKindOf(task)
	// 终态兜底：先补齐终态再读，保证客户端可收尾。
	if synthetic := ensureRunStreamTerminalForTask(c.Request.Context(), task); synthetic != nil {
		publishCanvasEvent(task.CreatedBy, task.ProjectID, runStreamChannelOf(kind), synthetic)
	}
	var rows []model.CanvasRunEvent
	if err := db.DB.WithContext(c.Request.Context()).
		Where("run_id = ? AND project_id = ? AND seq > ?", runID, acc.Project.ID, sinceSeq).
		Order("seq ASC").Limit(limit).Find(&rows).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	var lastSeq int64
	if err := db.DB.WithContext(c.Request.Context()).
		Model(&model.CanvasRunEvent{}).
		Where("run_id = ?", runID).
		Select("COALESCE(MAX(seq), 0)").Scan(&lastSeq).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	events := make([]json.RawMessage, 0, len(rows))
	firstSeq := int64(0)
	for _, row := range rows {
		if firstSeq == 0 {
			firstSeq = row.Seq
		}
		events = append(events, json.RawMessage(row.Payload))
	}
	expired := false
	if sinceSeq == 0 && firstSeq > 1 {
		expired = true
	}
	if sinceSeq > 0 && firstSeq > sinceSeq+1 {
		expired = true
	}
	payload := gin.H{
		"runId": runID, "kind": runStreamKindLabel(kind), "status": runStreamStatusOf(task),
		"lastSeq": lastSeq, "events": events,
	}
	if expired {
		payload["expired"] = true
	}
	response.OK(c, payload)
}

// cleanupExpiredRunEvents 清理终态后超过保留窗口的运行事件；活跃 run 不清理。
func cleanupExpiredRunEvents(ctx context.Context) error {
	cutoff := time.Now().Add(-runStreamRetention)
	var terminalRuns []string
	if err := db.DB.WithContext(ctx).Raw(`
		SELECT e.run_id FROM canvas_run_events e
		GROUP BY e.run_id
		HAVING MAX(e.created_at) < ? AND BOOL_OR(e.type IN ('done','error'))
	`, cutoff).Scan(&terminalRuns).Error; err != nil {
		return err
	}
	if len(terminalRuns) == 0 {
		return nil
	}
	sort.Strings(terminalRuns)
	return db.DB.WithContext(ctx).Where("run_id IN ?", terminalRuns).Delete(&model.CanvasRunEvent{}).Error
}
