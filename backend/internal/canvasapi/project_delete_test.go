package canvasapi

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
	"lingdong-api/internal/service/upload"
)

// 本文件守的是「删除云端项目必须彻底」的可验证契约：
//  1. 项目行/协作域数据/任务/同步调用全部硬删（不做软删）；
//  2. 项目目录被删除；重复删除幂等；
//  3. 长期文件登记可在事务内幂等写入（删除失败也有重试线索）。

const projectDeleteSchema = "ld_test_canvas_project_delete"

func projectDeleteDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + projectDeleteSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if containsQuery(dsn) {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+projectDeleteSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(
		&model.CanvasProject{},
		&model.Blob{},
		&model.CanvasCall{},
		&model.CanvasMediaPendingDelete{},
		&model.LongTermFile{},
		// 团队协作新表：项目删除级联清理需要这些表存在。
		&model.CanvasWorkImport{},
		&model.ProjectMember{},
		&model.ProjectInvitation{},
		&model.ProjectActivity{},
		&model.ProjectChatMessage{},
		&model.ProjectChatRead{},
		&model.DocUpdate{},
		&model.DocSnapshot{},
		&model.CollabRoom{},
		&model.NodeGenerationGuard{},
		&model.CanvasTaskBatch{},
		&model.CanvasTask{},
		&model.WorkspacePath{},
		&model.ProjectBlob{},
		&model.ProjectUploadPending{},
		&model.ProjectOutput{},
		&model.TaskOutbox{},
		&model.CanvasRunEvent{},
		&model.CanvasTaskMessage{},
		&model.CanvasTaskCall{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + projectDeleteSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func containsQuery(dsn string) bool {
	for i := 0; i < len(dsn); i++ {
		if dsn[i] == '?' {
			return true
		}
	}
	return false
}

func TestRemoveProjectCascadeHardDeletesEverything(t *testing.T) {
	gdb := projectDeleteDB(t)
	const uid uint64 = 7001
	const pid = "01TESTPROJECTDELETE0001"

	now := time.Now()
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "待删除", Status: model.CanvasProjectStatusEnabled,
		Revision: 3, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	if err := gdb.Create(&model.WorkspacePath{
		ProjectID: pid, Path: "画布1.json", Kind: "file", Version: 1, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建路径索引失败: %v", err)
	}
	if err := gdb.Create(&model.ProjectBlob{
		ProjectID: pid, BlobID: strings.Repeat("a", 64), CreatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目 blob 归属失败: %v", err)
	}
	if err := gdb.Create(&model.ProjectMember{
		ProjectID: pid, UserID: uid, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目成员失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasWorkImport{
		AppID: 1, UserID: uid, WorkID: "01WORKDELETE0000000000001", ProjectID: pid, CreatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建作品导入映射失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasTask{
		ID: "01TASKDELETE000000000001", ProjectID: pid, CreatedBy: uid, PayerUserID: uid,
		Kind: model.CanvasTaskKindFFmpeg, Status: model.CanvasTaskStatusQueued, CreatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasTaskMessage{
		TaskID: "01TASKDELETE000000000001", Kind: "steer", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}).Error; err != nil {
		t.Fatalf("建任务消息失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasTaskCall{
		TaskID: "01TASKDELETE000000000001", Kind: "question", CallID: "del-call-1", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}).Error; err != nil {
		t.Fatalf("建任务回调失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasRunEvent{
		RunID: "run-delete-1", Seq: 1, ProjectID: pid, Kind: "agent", Payload: model.JSON([]byte("{}")),
		CreatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建运行事件失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasCall{
		UserID: uid, ProjectID: pid, Op: "session.list", Status: model.CanvasCallPending,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}).Error; err != nil {
		t.Fatalf("建同步调用失败: %v", err)
	}

	if _, err := removeProjectCascade(context.Background(), pid); err != nil {
		t.Fatalf("级联删除失败: %v", err)
	}

	assertRowCount(t, gdb, &model.CanvasProject{}, "id = ?", pid, 0)
	assertRowCount(t, gdb, &model.WorkspacePath{}, "project_id = ?", pid, 0)
	assertRowCount(t, gdb, &model.ProjectBlob{}, "project_id = ?", pid, 0)
	assertRowCount(t, gdb, &model.CanvasTask{}, "project_id = ?", pid, 0)
	assertRowCount(t, gdb, &model.CanvasCall{}, "project_id = ?", pid, 0)
	assertRowCount(t, gdb, &model.CanvasTaskMessage{}, "task_id = ?", "01TASKDELETE000000000001", 0)
	assertRowCount(t, gdb, &model.CanvasTaskCall{}, "task_id = ?", "01TASKDELETE000000000001", 0)
	assertRowCount(t, gdb, &model.CanvasRunEvent{}, "project_id = ?", pid, 0)
	assertRowCount(t, gdb, &model.ProjectMember{}, "project_id = ?", pid, 0)
	assertRowCount(t, gdb, &model.CanvasWorkImport{}, "project_id = ?", pid, 0)
	// owner 的存储用量失效事件必须入队，且 project_id 为空（不能被项目孤儿清理误删）。
	var outbox model.TaskOutbox
	if err := gdb.Where("event_type = ? AND payload->>'userId' = ?", "storage.usage.changed", "7001").
		First(&outbox).Error; err != nil {
		t.Fatalf("删除项目应入队 owner 用量事件: %v", err)
	}
	if outbox.ProjectID != "" {
		t.Fatalf("用量事件 project_id 应为空，实际 %q", outbox.ProjectID)
	}

	// 幂等：再次删除不报错、不复活任何数据。
	if _, err := removeProjectCascade(context.Background(), pid); err != nil {
		t.Fatalf("重复删除应幂等成功: %v", err)
	}
	assertRowCount(t, gdb, &model.CanvasProject{}, "id = ?", pid, 0)
}

// 删除项目只能登记全局无引用的 blob；另一项目仍在引用的共享 blob 必须保留。
func TestRemoveProjectCascadeClaimsOnlyUnreferencedBlobs(t *testing.T) {
	gdb := projectDeleteDB(t)
	const p1 = "01TESTPROJECTCLAIM00001"
	const p2 = "01TESTPROJECTCLAIM00002"
	now := time.Now()
	old := now.Add(-48 * time.Hour)
	for _, p := range []string{p1, p2} {
		if err := gdb.Create(&model.CanvasProject{
			ID: p, Name: p, Status: model.CanvasProjectStatusEnabled,
			Revision: 1, CreatedAt: old, UpdatedAt: old,
		}).Error; err != nil {
			t.Fatalf("建项目失败: %v", err)
		}
	}
	unique := strings.Repeat("a", 64)
	shared := strings.Repeat("b", 64)
	decoy := strings.Repeat("c", 64)
	// decoy 是早于本项目存在的全局无引用孤儿：项目删除只能登记本项目 blob，
	// 不能消耗全局 GC 配额把无关孤儿算进 pendingDeletes。
	if err := gdb.Create(&model.Blob{
		Sha256: decoy, Size: 10, Mime: "text/plain", Backend: "s3", Bucket: "b",
		StorageKey: "blobs/" + decoy, CreatedAt: old.Add(-time.Hour), LastUsedAt: old.Add(-time.Hour),
	}).Error; err != nil {
		t.Fatalf("建 decoy blob 失败: %v", err)
	}
	for _, sha := range []string{unique, shared} {
		if err := gdb.Create(&model.Blob{
			Sha256: sha, Size: 10, Mime: "text/plain", Backend: "s3", Bucket: "b",
			StorageKey: "blobs/" + sha, CreatedAt: old, LastUsedAt: old,
		}).Error; err != nil {
			t.Fatalf("建 blob 失败: %v", err)
		}
	}
	// p1 有 unique 路径 + shared 归属；p2 有 shared 路径（另一项目仍引用）。
	for _, row := range []model.WorkspacePath{
		{ProjectID: p1, Path: "assets/u.txt", BlobID: unique, Version: 1, UpdatedAt: old},
		{ProjectID: p2, Path: "assets/s.txt", BlobID: shared, Version: 1, UpdatedAt: old},
	} {
		if err := gdb.Create(&row).Error; err != nil {
			t.Fatalf("建路径失败: %v", err)
		}
	}
	for _, sha := range []string{unique, shared} {
		if err := gdb.Create(&model.ProjectBlob{ProjectID: p1, BlobID: sha, CreatedAt: old}).Error; err != nil {
			t.Fatalf("建项目 blob 归属失败: %v", err)
		}
	}

	res, err := removeProjectCascade(context.Background(), p1)
	if err != nil {
		t.Fatalf("删除项目失败: %v", err)
	}
	if res.DeletedFiles != 1 || res.PendingDeletes != 1 || res.FreedBytes != 10 {
		t.Fatalf("删除结果不符（freedBytes 应为登记回收的真实字节）: %+v", res)
	}
	var uniq model.Blob
	if err := gdb.Where("sha256 = ?", unique).First(&uniq).Error; err != nil {
		t.Fatalf("unique blob 应保留墓碑行等待 purge: %v", err)
	}
	if uniq.DeletingAt == nil {
		t.Fatal("unique blob 应被登记墓碑")
	}
	var sh model.Blob
	if err := gdb.Where("sha256 = ?", shared).First(&sh).Error; err != nil {
		t.Fatal(err)
	}
	if sh.DeletingAt != nil {
		t.Fatal("p2 仍引用的共享 blob 不得登记删除")
	}
	var dec model.Blob
	if err := gdb.Where("sha256 = ?", decoy).First(&dec).Error; err != nil {
		t.Fatal(err)
	}
	if dec.DeletingAt != nil {
		t.Fatal("全局历史孤儿不得被项目删除顺带登记")
	}
	var p2Paths int64
	if err := gdb.Model(&model.WorkspacePath{}).Where("project_id = ?", p2).Count(&p2Paths).Error; err != nil || p2Paths != 1 {
		t.Fatalf("p2 路径不得被删除: n=%d err=%v", p2Paths, err)
	}
}

func TestRegisterPendingDeletesIsIdempotent(t *testing.T) {
	gdb := projectDeleteDB(t)
	const uid uint64 = 7002
	const mediaID = "01TESTLONGTERMFILE000001"

	if err := gdb.Transaction(func(tx *gorm.DB) error {
		if err := upload.RegisterPendingDeletes(tx, uid, []string{mediaID, mediaID, ""}); err != nil {
			return err
		}
		return upload.RegisterPendingDeletes(tx, uid, []string{mediaID})
	}); err != nil {
		t.Fatalf("登记待清理失败: %v", err)
	}
	var count int64
	if err := gdb.Model(&model.CanvasMediaPendingDelete{}).
		Where("longterm_file_id = ?", mediaID).Count(&count).Error; err != nil {
		t.Fatalf("查询登记失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("登记条数 = %d，期望 1（必须幂等）", count)
	}
}

func assertRowCount(t *testing.T, gdb *gorm.DB, dst any, where string, arg any, want int64) {
	t.Helper()
	var got int64
	if err := gdb.Model(dst).Where(where, arg).Count(&got).Error; err != nil {
		t.Fatalf("统计失败(%s): %v", where, err)
	}
	if got != want {
		t.Fatalf("%s 行数 = %d，期望 %d", where, got, want)
	}
}
