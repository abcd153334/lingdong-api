package events

import (
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/model"
)

const outboxTestSchema = "ld_test_collab_events"

func outboxTestDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + outboxTestSchema).Error; err != nil {
		t.Fatalf("创建 schema 失败: %v", err)
	}
	sep := "?"
	if containsQ(dsn) {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+outboxTestSchema), silent)
	if err != nil {
		t.Fatalf("打开测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.TaskOutbox{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + outboxTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return gdb
}

func containsQ(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '?' {
			return true
		}
	}
	return false
}

// TestClaimBatchExclusiveAndMarkProcessed 守 outbox 认领互斥、超时重认领与标记归属。
func TestClaimBatchExclusiveAndMarkProcessed(t *testing.T) {
	gdb := outboxTestDB(t)
	if err := EnqueueTxForTest(gdb, "p1", "notify.created", map[string]any{"n": 1}); err != nil {
		t.Fatal(err)
	}
	if err := EnqueueTxForTest(gdb, "p1", "notify.created", map[string]any{"n": 2}); err != nil {
		t.Fatal(err)
	}

	var claimedA []model.TaskOutbox
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		var err error
		claimedA, err = ClaimBatch(tx, 1, "worker-a", time.Minute)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(claimedA) != 1 {
		t.Fatalf("应认领 1 条，实际 %d", len(claimedA))
	}
	// 另一实例并发认领不得拿到同一行。
	var claimedB []model.TaskOutbox
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		var err error
		claimedB, err = ClaimBatch(tx, 5, "worker-b", time.Minute)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(claimedB) != 1 || claimedB[0].ID == claimedA[0].ID {
		t.Fatalf("认领不互斥: A=%+v B=%+v", claimedA, claimedB)
	}
	// 非认领者不能标记完成。
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		return MarkProcessed(tx, []int64{claimedA[0].ID}, "worker-b")
	}); err != nil {
		t.Fatal(err)
	}
	var row model.TaskOutbox
	if err := gdb.First(&row, claimedA[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.ProcessedAt != nil {
		t.Fatal("非认领者不得标记 processed_at")
	}
	// 认领者标记完成。
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		return MarkProcessed(tx, []int64{claimedA[0].ID}, "worker-a")
	}); err != nil {
		t.Fatal(err)
	}
	if err := gdb.First(&row, claimedA[0].ID).Error; err != nil {
		t.Fatal(err)
	}
	if row.ProcessedAt == nil {
		t.Fatal("认领者应成功标记 processed_at")
	}
	// 超时未完成的认领可被重新认领。
	if err := gdb.Model(&model.TaskOutbox{}).Where("id = ?", claimedB[0].ID).
		Update("claimed_at", time.Now().Add(-10*time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	var reclaimed []model.TaskOutbox
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		var err error
		reclaimed, err = ClaimBatch(tx, 5, "worker-c", time.Minute)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(reclaimed) != 1 || reclaimed[0].ID != claimedB[0].ID {
		t.Fatalf("超时认领应可被重新认领: %+v", reclaimed)
	}
}

// EnqueueTxForTest 在事务内写一条测试事件。
func EnqueueTxForTest(gdb *gorm.DB, projectID, eventType string, payload any) error {
	return gdb.Transaction(func(tx *gorm.DB) error {
		_, err := Enqueue(tx, projectID, "", eventType, payload)
		return err
	})
}
