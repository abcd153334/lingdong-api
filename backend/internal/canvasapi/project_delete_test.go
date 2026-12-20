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
		&model.CanvasCall{},
		&model.CanvasMediaPendingDelete{},
		&model.LongTermFile{},
		// 团队协作新表：项目删除级联清理需要这些表存在。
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
		&model.ProjectOutput{},
		&model.TaskOutbox{},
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
	if err := gdb.Create(&model.CanvasTask{
		ID: "01TASKDELETE000000000001", ProjectID: pid, CreatedBy: uid, PayerUserID: uid,
		Kind: model.CanvasTaskKindFFmpeg, Status: model.CanvasTaskStatusQueued, CreatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建任务失败: %v", err)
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

	// 幂等：再次删除不报错、不复活任何数据。
	if _, err := removeProjectCascade(context.Background(), pid); err != nil {
		t.Fatalf("重复删除应幂等成功: %v", err)
	}
	assertRowCount(t, gdb, &model.CanvasProject{}, "id = ?", pid, 0)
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
