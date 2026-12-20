package canvasmedia

import (
	"context"
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

// 守「防复活」：项目删除或任务取消后，产物入库必须被拒绝，且不得创建 blob。
const materializeGuardSchema = "ld_test_canvas_materialize_guard"

func materializeGuardDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + materializeGuardSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if stringsContainsQuery(dsn) {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+materializeGuardSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(
		&model.CanvasProject{},
		&model.CanvasTask{},
		&model.Blob{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + materializeGuardSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func stringsContainsQuery(dsn string) bool {
	for i := 0; i < len(dsn); i++ {
		if dsn[i] == '?' {
			return true
		}
	}
	return false
}

func TestMaterializeRejectsDeletedProject(t *testing.T) {
	gdb := materializeGuardDB(t)
	_, err := MaterializeTaskBytes(context.Background(), gdb, 1, "01MISSINGPROJECT00000001", "t1",
		"assets/generated", 0, "image/png", []byte("png"))
	if err == nil {
		t.Fatal("项目不存在时入库必须失败")
	}
	var count int64
	if err := gdb.Model(&model.Blob{}).Count(&count).Error; err != nil {
		t.Fatalf("统计 blob 失败: %v", err)
	}
	if count != 0 {
		t.Fatalf("blob = %d，期望 0（不得写入孤儿对象）", count)
	}
}

func TestMaterializeRejectsCanceledTask(t *testing.T) {
	gdb := materializeGuardDB(t)
	now := time.Now()
	const pid = "01CANCELEDPROJECT0000001"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "已取消", Status: model.CanvasProjectStatusEnabled,
		Revision: 1, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	task := model.CanvasTask{
		ID: "t2", ProjectID: pid, CreatedBy: 2, PayerUserID: 2,
		Kind: model.CanvasTaskKindMediaGeneration, Status: model.CanvasTaskStatusCanceled,
	}
	if err := gdb.Create(&task).Error; err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	if _, err := MaterializeTaskBytes(context.Background(), gdb, 2, pid, task.ID,
		"assets/generated", 0, "image/png", []byte("png")); err == nil {
		t.Fatal("任务已取消时入库必须失败")
	}
}
