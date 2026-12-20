package canvasapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/tasks"
	"lingdong-api/internal/model"
)

func postWorkerMessages(t *testing.T, taskID string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/internal/canvas/worker/tasks/:id/messages/poll", workerTaskMessages)
	raw, err := model.NewJSON(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/internal/canvas/worker/tasks/"+taskID+"/messages/poll", bytes.NewReader(raw))
	req.Header.Set("content-type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestWorkerTaskMessagesLongPoll 守：
// - waitMs=0 立即返回空列表（兼容旧 worker）；
// - waitMs>0 无消息时按超时返回空列表，不长时间占住请求；
// - 等待期间新消息入队后长轮询尽快返回该消息。
func TestWorkerTaskMessagesLongPoll(t *testing.T) {
	gdb := workerScopeDB(t)
	now := time.Now()
	const pid = "PMSGWAIT1"
	const taskID = "TASKMSGWAIT1"
	const runID = "run-msg-1"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: pid, Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	task := model.CanvasTask{
		ID: taskID, ProjectID: pid, Kind: model.CanvasTaskKindAgentRun,
		WorkerID: "worker-1", Status: model.CanvasTaskStatusRunning,
		Params: model.MustJSON(map[string]any{"runId": runID}),
		CreatedBy: 1, PayerUserID: 1, CreatedAt: now,
	}
	if err := gdb.Create(&task).Error; err != nil {
		t.Fatalf("建任务失败: %v", err)
	}

	// waitMs=0：立即返回空数组。
	started := time.Now()
	w := postWorkerMessages(t, taskID, map[string]any{"workerId": "worker-1", "runId": runID, "limit": 16, "waitMs": 0})
	if w.Code != http.StatusOK {
		t.Fatalf("waitMs=0 应返回 200，实际 %d body=%s", w.Code, w.Body.String())
	}
	if time.Since(started) > 200*time.Millisecond {
		t.Fatalf("waitMs=0 不应等待: %v", time.Since(started))
	}
	if !bytes.Contains(w.Body.Bytes(), []byte(`"data":[]`)) {
		t.Fatalf("waitMs=0 无消息应返回空数组: %s", w.Body.String())
	}

	// waitMs>0 无消息：超时后返回空数组。
	started = time.Now()
	w = postWorkerMessages(t, taskID, map[string]any{"workerId": "worker-1", "runId": runID, "limit": 16, "waitMs": 120})
	if w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte(`"data":[]`)) {
		t.Fatalf("长轮询超时应返回空数组: status=%d body=%s", w.Code, w.Body.String())
	}
	if elapsed := time.Since(started); elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("长轮询等待时长异常: %v", elapsed)
	}

	// 等待期间入队消息：长轮询尽快返回消息。
	go func() {
		time.Sleep(120 * time.Millisecond)
		_ = tasks.EnqueueTaskMessage(context.Background(), gdb, taskID, runID, "steer", []byte(`{"text":"继续"}`), time.Minute)
	}()
	started = time.Now()
	w = postWorkerMessages(t, taskID, map[string]any{"workerId": "worker-1", "runId": runID, "limit": 16, "waitMs": 3000})
	if w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte(`"Kind":"steer"`)) {
		t.Fatalf("长轮询应返回入队消息: status=%d body=%s", w.Code, w.Body.String())
	}
	if elapsed := time.Since(started); elapsed > 2000*time.Millisecond {
		t.Fatalf("长轮询收到消息后应尽快返回，实际等待 %v", elapsed)
	}
}
