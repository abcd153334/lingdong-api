package canvasapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/model"
)

func postWorkerClaim(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	if strings.HasSuffix(path, "/tasks/claim") {
		r.POST(path, workerTaskClaim)
	} else {
		r.POST(path, workerClaimCall)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("content-type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestWorkerTaskClaimLongPoll 守：waitMs>0 等待任务入队后尽快领取，超时返回空 task（不长期占住连接）。
func TestWorkerTaskClaimLongPoll(t *testing.T) {
	gdb := workerScopeDB(t)
	if err := gdb.AutoMigrate(&model.TaskOutbox{}); err != nil {
		t.Fatalf("迁移 outbox 失败: %v", err)
	}
	const path = "/internal/canvas/worker/tasks/claim"

	// 无任务：超时返回空 task。
	started := time.Now()
	w := postWorkerClaim(t, path, map[string]any{"workerId": "worker-1", "kinds": []string{"agent_run"}, "leaseSeconds": 60, "waitMs": 120})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"task":null`) {
		t.Fatalf("超时应返回空 task: status=%d body=%s", w.Code, w.Body.String())
	}
	if elapsed := time.Since(started); elapsed < 100*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("超时等待时长异常: %v", elapsed)
	}

	// 等待期间任务创建：长轮询尽快领取。
	task := model.CanvasTask{
		ID: "TASKCLAIMWAIT1", ProjectID: "PCLAIMWAIT1", Kind: model.CanvasTaskKindAgentRun,
		Status: model.CanvasTaskStatusQueued, Params: model.MustJSON(map[string]any{"runId": "run-1"}),
		CreatedBy: 1, PayerUserID: 1, CreatedAt: time.Now(), ResultArtifacts: model.MustJSON([]any{}),
	}
	go func() {
		time.Sleep(120 * time.Millisecond)
		_ = gdb.Create(&task).Error
	}()
	started = time.Now()
	w = postWorkerClaim(t, path, map[string]any{"workerId": "worker-1", "kinds": []string{"agent_run"}, "leaseSeconds": 60, "waitMs": 3000})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"TASKCLAIMWAIT1"`) {
		t.Fatalf("长轮询应领取到新任务: status=%d body=%s", w.Code, w.Body.String())
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("新任务入队后应尽快领取，实际等待 %v", elapsed)
	}
}

// TestWorkerCallClaimLongPoll 守：同步调用（会话列表/新建对话等）也支持长轮询领取，避免空闲退避拖慢助手面板。
func TestWorkerCallClaimLongPoll(t *testing.T) {
	gdb := workerScopeDB(t)
	_ = gdb
	const path = "/internal/canvas/worker/calls/claim"

	// 无调用：超时 204。
	started := time.Now()
	w := postWorkerClaim(t, path, map[string]any{"workerId": "worker-1", "ops": []string{"session.list"}, "waitMs": 120})
	if w.Code != http.StatusNoContent {
		t.Fatalf("超时应返回 204: status=%d body=%s", w.Code, w.Body.String())
	}
	if elapsed := time.Since(started); elapsed < 100*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("调用领单等待时长异常: %v", elapsed)
	}

	// 等待期间创建调用：长轮询尽快领取。
	go func() {
		time.Sleep(120 * time.Millisecond)
		_ = gdb.Create(&model.CanvasCall{
			UserID: 7, ProjectID: "PCLAIMWAIT2", Op: "session.list",
			Payload: model.JSON([]byte(`{}`)), Status: model.CanvasCallPending,
			ExpiresAt: time.Now().Add(time.Minute),
		}).Error
	}()
	w = postWorkerClaim(t, path, map[string]any{"workerId": "worker-1", "ops": []string{"session.list"}, "waitMs": 3000})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"Op":"session.list"`) {
		t.Fatalf("长轮询应领取到新调用: status=%d body=%s", w.Code, w.Body.String())
	}
}
