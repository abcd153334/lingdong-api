package worker

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

// 守「项目残留兜底」：项目行已不存在时，协作域数据、任务消息与磁盘目录都必须被回收。
const projectOrphanSchema = "ld_test_worker_project_orphan"

func projectOrphanDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + projectOrphanSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+projectOrphanSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(
		&model.CanvasProject{},
		&model.CanvasWorkImport{},
		&model.CanvasTask{},
		&model.CanvasTaskBatch{},
		&model.CanvasTaskMessage{},
		&model.CanvasTaskCall{},
		&model.WorkspacePath{},
		&model.ProjectBlob{},
		&model.ProjectUploadPending{},
		&model.ProjectOutput{},
		&model.TaskOutbox{},
		&model.ProjectMember{},
		&model.ProjectInvitation{},
		&model.ProjectActivity{},
		&model.ProjectChatMessage{},
		&model.ProjectChatRead{},
		&model.DocUpdate{},
		&model.DocSnapshot{},
		&model.CollabRoom{},
		&model.NodeGenerationGuard{},
		&model.CanvasCall{},
		&model.CanvasRunEvent{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + projectOrphanSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func TestCanvasProjectOrphanJob(t *testing.T) {
	gdb := projectOrphanDB(t)
	ctx := context.Background()
	now := time.Now()
	const uid uint64 = 8801
	const goneProject = "01ORPHANPROJECT000000001"

	task := model.CanvasTask{
		ID: "01ORPHANTASK00000000000001", ProjectID: goneProject, CreatedBy: uid, PayerUserID: uid,
		Kind: model.CanvasTaskKindFFmpeg, Status: model.CanvasTaskStatusQueued, CreatedAt: now,
	}
	if err := gdb.Create(&task).Error; err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasTaskMessage{TaskID: task.ID, Kind: "steer", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}).Error; err != nil {
		t.Fatalf("建任务消息失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasTaskCall{TaskID: task.ID, Kind: "question", CallID: "c1", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}).Error; err != nil {
		t.Fatalf("建任务回调失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasCall{
		UserID: uid, ProjectID: goneProject, Op: "session.list", Status: model.CanvasCallPending,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}).Error; err != nil {
		t.Fatalf("建同步调用失败: %v", err)
	}
	if err := gdb.Create(&model.WorkspacePath{
		ProjectID: goneProject, Path: "画布1.json", Kind: "file", Version: 1, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建路径索引失败: %v", err)
	}
	if err := gdb.Create(&model.ProjectBlob{
		ProjectID: goneProject, BlobID: strings.Repeat("b", 64), CreatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目 blob 归属失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasWorkImport{
		AppID: 1, UserID: uid, WorkID: "01ORPHANWORK0000000000001", ProjectID: goneProject, CreatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建作品导入映射失败: %v", err)
	}
	// 用户级 outbox（project_id 为空）必须保留；已删项目的 outbox 必须回收。
	userOutbox := &model.TaskOutbox{ProjectID: "", EventType: "storage.usage.changed",
		Payload: model.JSON([]byte(`{"userId":"8801"}`)), CreatedAt: now}
	projOutbox := &model.TaskOutbox{ProjectID: goneProject, EventType: "task.changed", CreatedAt: now}
	for _, row := range []*model.TaskOutbox{userOutbox, projOutbox} {
		if err := gdb.Create(row).Error; err != nil {
			t.Fatalf("建 outbox 失败: %v", err)
		}
	}

	if err := NewCanvasProjectOrphanJob().Run(ctx); err != nil {
		t.Fatalf("残留回收失败: %v", err)
	}

	assertCount(t, gdb, &model.CanvasTask{}, "project_id = ?", goneProject, 0)
	assertCount(t, gdb, &model.CanvasTaskMessage{}, "task_id = ?", task.ID, 0)
	assertCount(t, gdb, &model.CanvasTaskCall{}, "task_id = ?", task.ID, 0)
	assertCount(t, gdb, &model.CanvasCall{}, "project_id = ?", goneProject, 0)
	assertCount(t, gdb, &model.WorkspacePath{}, "project_id = ?", goneProject, 0)
	assertCount(t, gdb, &model.ProjectBlob{}, "project_id = ?", goneProject, 0)
	assertCount(t, gdb, &model.CanvasWorkImport{}, "project_id = ?", goneProject, 0)
	assertCount(t, gdb, &model.TaskOutbox{}, "project_id = ?", goneProject, 0)
	// 用户级事件（project_id=''）不得被项目孤儿清理误删。
	assertCount(t, gdb, &model.TaskOutbox{}, "id = ?", userOutbox.ID, 1)
}

func assertCount(t *testing.T, gdb *gorm.DB, dst any, where string, arg any, want int64) {
	t.Helper()
	var got int64
	if err := gdb.Model(dst).Where(where, arg).Count(&got).Error; err != nil {
		t.Fatalf("统计失败(%s): %v", where, err)
	}
	if got != want {
		t.Fatalf("%s 行数 = %d，期望 %d", where, got, want)
	}
}
