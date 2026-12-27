package canvasapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/model"
)

// TestFFmpegStatusReadOnlyProjection 守住 Web 导出终态补偿接口：
// 按 requestId 回查 ffmpeg 任务，仅返回精简状态投影、不泄露 Params，且复用项目 ACL。
func TestFFmpegStatusReadOnlyProjection(t *testing.T) {
	gdb := workerScopeDB(t)
	gin.SetMode(gin.TestMode)
	now := time.Now().UTC()
	const pid = "PFFSTATUS1"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "ffmpeg状态项目", Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	if err := gdb.Create(&model.ProjectMember{
		ProjectID: pid, UserID: 1, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建成员失败: %v", err)
	}
	const taskID = "TFFSTATUS1"
	const requestID = "req-ff-status-1"
	task := model.CanvasTask{
		ID: taskID, ProjectID: pid, Kind: model.CanvasTaskKindFFmpeg,
		Status: model.CanvasTaskStatusSucceeded,
		Params: model.MustJSON(map[string]any{
			"runId": requestID,
			"request": map[string]any{"requestId": requestID, "directory": "secret-dir"},
		}),
		ResultArtifacts: model.JSON([]byte(`[{"path":"assets/out.mp4"}]`)),
		CreatedBy:       1,
		PayerUserID:     1,
		CreatedAt:       now,
		FinishedAt:      &now,
	}
	if err := gdb.Create(&task).Error; err != nil {
		t.Fatalf("建任务失败: %v", err)
	}

	call := func(uid uint64, rid string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) { c.Set("user_id", uid) })
		r.GET("/projects/:pid/ffmpeg/:requestId", ffmpegStatus)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/projects/"+pid+"/ffmpeg/"+rid, nil))
		return w
	}

	w := call(1, requestID)
	if w.Code != http.StatusOK {
		t.Fatalf("owner 查询状态应成功: status=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{`"requestId":"req-ff-status-1"`, `"status":"succeeded"`, `"resultArtifacts"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("状态投影缺字段 %s: %s", want, body)
		}
	}
	if strings.Contains(body, `"params"`) || strings.Contains(body, "secret-dir") {
		t.Fatalf("状态投影不得返回完整 Params: %s", body)
	}
	if w := call(2, requestID); w.Code == http.StatusOK {
		t.Fatalf("非成员查询状态应被拒绝: %s", w.Body.String())
	}
	if w := call(1, "missing-request"); w.Code == http.StatusOK {
		t.Fatalf("不存在的 requestId 应返回错误: %s", w.Body.String())
	}
}
