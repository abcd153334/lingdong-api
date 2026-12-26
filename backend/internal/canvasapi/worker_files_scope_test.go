package canvasapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

const workerScopeSchema = "ld_test_canvas_worker_scope"

func workerScopeDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + workerScopeSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if containsQuery(dsn) {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+workerScopeSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.CanvasProject{}, &model.ProjectMember{}, &model.CanvasTask{}, &model.CanvasTaskMessage{}, &model.CanvasCall{}, &model.Blob{}, &model.ProjectUploadPending{}, &model.WorkspacePath{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + workerScopeSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func callWorkerTree(gdb *gorm.DB, uid, pid, workerID, taskID string) *httptest.ResponseRecorder {
	return callWorkerTreeWithOwner(uid, pid, workerID, taskID, "")
}

func callWorkerTreeDir(uid, pid, workerID, taskID, dir string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/internal/canvas/worker/projects/:pid/tree", workerTree)
	q := "uid=" + uid + "&workerId=" + workerID + "&taskId=" + taskID
	if dir != "" {
		q += "&dir=" + dir
	}
	req := httptest.NewRequest(http.MethodGet, "/internal/canvas/worker/projects/"+pid+"/tree?"+q, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func callWorkerTreeWithOwner(uid, pid, workerID, taskID, callID string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/internal/canvas/worker/projects/:pid/tree", workerTree)
	q := "uid=" + uid
	if workerID != "" {
		q += "&workerId=" + workerID
	}
	if taskID != "" {
		q += "&taskId=" + taskID
	}
	if callID != "" {
		q += "&callId=" + callID
	}
	req := httptest.NewRequest(http.MethodGet, "/internal/canvas/worker/projects/"+pid+"/tree?"+q, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestWorkerJobScopeRequiresTaskOwnership 守「worker 文件/产物通道必须带 workerId+taskId 且任务归属一致」：
// 之前两者都为空时直接放行，持共享密钥的 worker 可读任意项目工作区。
func TestWorkerJobScopeRequiresTaskOwnership(t *testing.T) {
	gdb := workerScopeDB(t)
	now := time.Now()
	const pid = "PWSC0PE1"
	const otherPid = "PWSC0PE2"
	for _, id := range []string{pid, otherPid} {
		if err := gdb.Create(&model.CanvasProject{
			ID: id, Name: id, Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatalf("建项目失败: %v", err)
		}
		if err := gdb.Create(&model.ProjectMember{
			ProjectID: id, UserID: 1, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatalf("建成员失败: %v", err)
		}
	}
	task := model.CanvasTask{
		ID: "TASK-RUN", ProjectID: pid, Kind: model.CanvasTaskKindFFmpeg,
		WorkerID: "worker-1", Status: model.CanvasTaskStatusRunning,
		CreatedBy: 1, PayerUserID: 1, CreatedAt: now,
	}
	if err := gdb.Create(&task).Error; err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	queued := model.CanvasTask{
		ID: "TASK-QUEUED", ProjectID: pid, Kind: model.CanvasTaskKindFFmpeg,
		WorkerID: "worker-1", Status: model.CanvasTaskStatusQueued,
		CreatedBy: 1, PayerUserID: 1, CreatedAt: now,
	}
	if err := gdb.Create(&queued).Error; err != nil {
		t.Fatalf("建排队任务失败: %v", err)
	}
	otherProjectTask := model.CanvasTask{
		ID: "TASK-OTHER", ProjectID: otherPid, Kind: model.CanvasTaskKindFFmpeg,
		WorkerID: "worker-1", Status: model.CanvasTaskStatusRunning,
		CreatedBy: 1, PayerUserID: 1, CreatedAt: now,
	}
	if err := gdb.Create(&otherProjectTask).Error; err != nil {
		t.Fatalf("建跨项目任务失败: %v", err)
	}

	cases := []struct {
		name     string
		workerID string
		taskID   string
		want     int
	}{
		{"缺归属参数必须拒绝", "", "", http.StatusBadRequest},
		{"只带 workerId 必须拒绝", "worker-1", "", http.StatusBadRequest},
		{"只带 taskId 必须拒绝", "", "TASK-RUN", http.StatusBadRequest},
		{"非持有者 worker 拒绝", "worker-2", "TASK-RUN", http.StatusForbidden},
		{"非 running 任务拒绝", "worker-1", "TASK-QUEUED", http.StatusForbidden},
		{"任务属于其它项目拒绝", "worker-1", "TASK-OTHER", http.StatusForbidden},
		{"归属一致且 running 放行", "worker-1", "TASK-RUN", http.StatusOK},
	}
	for _, tc := range cases {
		w := callWorkerTree(gdb, "1", pid, tc.workerID, tc.taskID)
		if w.Code != tc.want {
			t.Fatalf("%s: status=%d want=%d body=%s", tc.name, w.Code, tc.want, w.Body.String())
		}
	}
}

// TestWorkerTerminalSessionScopeOnlySessionSubtree 守「任务终态后仅允许同一 worker 收尾会话子树」：
// stop 取消会先把任务置 canceled，执行节点仍需把已产生的 `.agent/sessions/**` 增量落盘；
// 但同一终态任务读写其它路径仍必须 403，避免终态任务长期持有项目写权限。
func TestWorkerTerminalSessionScopeOnlySessionSubtree(t *testing.T) {
	gdb := workerScopeDB(t)
	now := time.Now()
	const pid = "PWSC0PE5"
	const otherPid = "PWSC0PE6"
	for _, id := range []string{pid, otherPid} {
		if err := gdb.Create(&model.CanvasProject{
			ID: id, Name: id, Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatalf("建项目失败: %v", err)
		}
		if err := gdb.Create(&model.ProjectMember{
			ProjectID: id, UserID: 1, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatalf("建成员失败: %v", err)
		}
	}
	canceled := model.CanvasTask{
		ID: "TASK-CANCELED", ProjectID: pid, Kind: model.CanvasTaskKindAgentRun,
		WorkerID: "worker-1", Status: model.CanvasTaskStatusCanceled,
		CreatedBy: 1, PayerUserID: 1, CreatedAt: now,
	}
	queued := model.CanvasTask{
		ID: "TASK-QUEUED2", ProjectID: pid, Kind: model.CanvasTaskKindAgentRun,
		WorkerID: "worker-1", Status: model.CanvasTaskStatusQueued,
		CreatedBy: 1, PayerUserID: 1, CreatedAt: now,
	}
	otherProject := model.CanvasTask{
		ID: "TASK-OTHER2", ProjectID: otherPid, Kind: model.CanvasTaskKindAgentRun,
		WorkerID: "worker-1", Status: model.CanvasTaskStatusCanceled,
		CreatedBy: 1, PayerUserID: 1, CreatedAt: now,
	}
	for _, task := range []*model.CanvasTask{&canceled, &queued, &otherProject} {
		if err := gdb.Create(task).Error; err != nil {
			t.Fatalf("建任务失败: %v", err)
		}
	}

	cases := []struct {
		name     string
		pid      string
		workerID string
		taskID   string
		dir      string
		want     int
	}{
		{"取消任务允许读取会话子树根", pid, "worker-1", "TASK-CANCELED", ".agent/sessions", http.StatusOK},
		{"取消任务允许读取会话子目录", pid, "worker-1", "TASK-CANCELED", ".agent/sessions/sub", http.StatusOK},
		{"取消任务读取会话外目录拒绝", pid, "worker-1", "TASK-CANCELED", ".agent", http.StatusForbidden},
		{"取消任务读取工作区根拒绝", pid, "worker-1", "TASK-CANCELED", "", http.StatusForbidden},
		{"排队任务不允许会话子树", pid, "worker-1", "TASK-QUEUED2", ".agent/sessions", http.StatusForbidden},
		{"跨项目终态任务不允许会话子树", pid, "worker-1", "TASK-OTHER2", ".agent/sessions", http.StatusForbidden},
		{"非任务持有者不允许会话子树", pid, "worker-2", "TASK-CANCELED", ".agent/sessions", http.StatusForbidden},
	}
	for _, tc := range cases {
		w := callWorkerTreeDir("1", tc.pid, tc.workerID, tc.taskID, tc.dir)
		if w.Code != tc.want {
			t.Fatalf("%s: status=%d want=%d body=%s", tc.name, w.Code, tc.want, w.Body.String())
		}
	}
}

// TestWorkerTreeEmptyBlobHashIsEmpty 守空会话文件首次同步协议：路径索引存在但 BlobID 为空时，
// tree 必须返回空 hash（省略），与 blobHashOf 的 CAS 令牌同源；伪造 sha256(空) 会令首次 ifMatch 恒冲突。
func TestWorkerTreeEmptyBlobHashIsEmpty(t *testing.T) {
	gdb := workerScopeDB(t)
	now := time.Now()
	const pid = "PWSC0PE7"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: pid, Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	if err := gdb.Create(&model.ProjectMember{
		ProjectID: pid, UserID: 1, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建成员失败: %v", err)
	}
	task := model.CanvasTask{
		ID: "TASK-TREE2", ProjectID: pid, Kind: model.CanvasTaskKindAgentRun,
		WorkerID: "worker-1", Status: model.CanvasTaskStatusRunning,
		CreatedBy: 1, PayerUserID: 1, CreatedAt: now,
	}
	if err := gdb.Create(&task).Error; err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	if err := gdb.Create(&model.WorkspacePath{
		ProjectID: pid, Path: ".agent/sessions/empty.jsonl", Kind: "file", BlobID: "",
		Version: 1, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建空路径失败: %v", err)
	}
	w := callWorkerTreeDir("1", pid, "worker-1", task.ID, ".agent/sessions")
	if w.Code != http.StatusOK {
		t.Fatalf("tree status=%d body=%s", w.Code, w.Body.String())
	}
	var payload struct {
		Data struct {
			Files []struct {
				Path string `json:"path"`
				Hash string `json:"hash"`
			} `json:"files"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析 tree 响应失败: %v body=%s", err, w.Body.String())
	}
	if len(payload.Data.Files) != 1 || payload.Data.Files[0].Path != ".agent/sessions/empty.jsonl" {
		t.Fatalf("tree files=%+v want 空会话文件", payload.Data.Files)
	}
	if payload.Data.Files[0].Hash != "" {
		t.Fatalf("空 BlobID 的 tree hash 必须为空，实际=%q", payload.Data.Files[0].Hash)
	}
}

// TestTeamDefaultMemberGenerationEnable 守 D1：团队项目首次成团且从未配置策略时默认开启成员生成，
// owner 显式配置过的策略（非空）不会被覆盖。
func TestTeamDefaultMemberGenerationEnable(t *testing.T) {
	gdb := workerScopeDB(t)
	now := time.Now()
	const pid = "PTEAMDEF1"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "团队默认", Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		return maybeEnableTeamMemberGenerationTx(tx, pid)
	}); err != nil {
		t.Fatalf("开启团队默认策略失败: %v", err)
	}
	var p model.CanvasProject
	if err := gdb.Where("id = ?", pid).First(&p).Error; err != nil {
		t.Fatal(err)
	}
	if !p.MemberGenerationEnabled {
		t.Fatal("首次成团应默认开启成员生成")
	}
	pol := normalizedMemberPolicy(p.MemberGenerationPolicy)
	if pol.PayerMode != "member" || len(pol.AllowedRoles) != 2 {
		t.Fatalf("默认策略应归一为 admin/editor + member，实际 %+v", pol)
	}
	// owner 显式关闭并写入策略后，不应被再次开启。
	explicit := model.MustJSON(map[string]any{"allowedRoles": []string{"editor"}, "payerMode": "owner"})
	if err := gdb.Model(&model.CanvasProject{}).Where("id = ?", pid).Updates(map[string]any{
		"member_generation_enabled": false, "member_generation_policy": explicit,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		return maybeEnableTeamMemberGenerationTx(tx, pid)
	}); err != nil {
		t.Fatal(err)
	}
	if err := gdb.Where("id = ?", pid).First(&p).Error; err != nil {
		t.Fatal(err)
	}
	if p.MemberGenerationEnabled {
		t.Fatal("owner 显式配置的策略不应被默认开启覆盖")
	}
}

// TestWorkerJobScopeSessionCallOwnership 守「会话同步 RPC（session.*）走 callId 归属校验」：
// 会话调用不是 canvas_tasks，但同样必须由持有租约的 worker 发起，且项目/用户一致。
func TestWorkerJobScopeSessionCallOwnership(t *testing.T) {
	gdb := workerScopeDB(t)
	now := time.Now()
	const pid = "PWSC0PE3"
	const otherPid = "PWSC0PE4"
	for _, id := range []string{pid, otherPid} {
		if err := gdb.Create(&model.CanvasProject{
			ID: id, Name: id, Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatalf("建项目失败: %v", err)
		}
		if err := gdb.Create(&model.ProjectMember{
			ProjectID: id, UserID: 1, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatalf("建成员失败: %v", err)
		}
	}
	lease := now.Add(time.Minute)
	mkCall := func(userID uint64, projectID, owner string, status string, leaseUntil *time.Time) model.CanvasCall {
		row := model.CanvasCall{
			UserID: userID, ProjectID: projectID, Op: "session.list",
			Payload: model.JSON([]byte(`{}`)), Status: status,
			LeaseOwner: owner, LeaseUntil: leaseUntil,
			CreatedAt: now, ExpiresAt: now.Add(time.Minute),
		}
		if err := gdb.Create(&row).Error; err != nil {
			t.Fatalf("建会话调用失败: %v", err)
		}
		return row
	}
	valid := mkCall(1, pid, "worker-1", model.CanvasCallPending, &lease)
	otherWorker := mkCall(1, pid, "worker-2", model.CanvasCallPending, &lease)
	expiredLease := now.Add(-time.Minute)
	expired := mkCall(1, pid, "worker-1", model.CanvasCallPending, &expiredLease)
	done := mkCall(1, pid, "worker-1", model.CanvasCallDone, &lease)
	otherProject := mkCall(1, otherPid, "worker-1", model.CanvasCallPending, &lease)
	otherUser := mkCall(2, pid, "worker-1", model.CanvasCallPending, &lease)

	cases := []struct {
		name     string
		workerID string
		callID   string
		want     int
	}{
		{"有效会话调用放行", "worker-1", fmt.Sprint(valid.ID), http.StatusOK},
		{"他人租约拒绝", "worker-1", fmt.Sprint(otherWorker.ID), http.StatusForbidden},
		{"租约过期拒绝", "worker-1", fmt.Sprint(expired.ID), http.StatusForbidden},
		{"已结束调用拒绝", "worker-1", fmt.Sprint(done.ID), http.StatusForbidden},
		{"跨项目调用拒绝", "worker-1", fmt.Sprint(otherProject.ID), http.StatusForbidden},
		{"非调用用户拒绝", "worker-1", fmt.Sprint(otherUser.ID), http.StatusForbidden},
	}
	for _, tc := range cases {
		w := callWorkerTreeWithOwner("1", pid, tc.workerID, "", tc.callID)
		if w.Code != tc.want {
			t.Fatalf("%s: status=%d want=%d body=%s", tc.name, w.Code, tc.want, w.Body.String())
		}
	}
}
