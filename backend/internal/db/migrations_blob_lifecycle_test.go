package db

import (
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// TestMigrateBlobLifecycleAddsColumnsAndBackfillsNow 用旧形状 blobs 表验证：
// - 迁移补齐 deleting_at / last_used_at，存量行 last_used_at 回填为迁移时刻而非 created_at；
// - 重复执行幂等，不会重置后续已经变旧的 last_used_at（否则 GC 会被永久拖住）。
func TestMigrateBlobLifecycleAddsColumnsAndBackfillsNow(t *testing.T) {
	dsn := os.Getenv("LD_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	const schema = "ld_test_blob_lifecycle_mig"
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE").Error; err != nil {
		t.Fatalf("清理 schema 失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("创建 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+schema), silent)
	if err != nil {
		t.Fatalf("打开测试 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	// 旧表：没有 deleting_at / last_used_at。
	if err := gdb.Exec(`CREATE TABLE blobs (
		sha256 varchar(64) PRIMARY KEY, size bigint NOT NULL DEFAULT 0,
		mime varchar(128) NOT NULL DEFAULT '', backend varchar(32) NOT NULL DEFAULT '',
		bucket varchar(128) NOT NULL DEFAULT '', storage_key varchar(256) NOT NULL DEFAULT '',
		owner_id bigint NOT NULL DEFAULT 0, source varchar(32) NOT NULL DEFAULT '',
		created_at timestamptz NOT NULL
	)`).Error; err != nil {
		t.Fatalf("建旧表失败: %v", err)
	}
	oldCreated := time.Now().Add(-90 * 24 * time.Hour).UTC()
	if err := gdb.Exec(`INSERT INTO blobs (sha256, created_at) VALUES (?, ?)`,
		strings.Repeat("a", 64), oldCreated).Error; err != nil {
		t.Fatalf("插入旧行失败: %v", err)
	}

	before := time.Now().Add(-5 * time.Second)
	if err := MigrateBlobLifecycle(gdb); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	var got struct {
		LastUsedAt time.Time
		DeletingAt *time.Time
	}
	if err := gdb.Raw(`SELECT last_used_at, deleting_at FROM blobs WHERE sha256 = ?`,
		strings.Repeat("a", 64)).Scan(&got).Error; err != nil {
		t.Fatalf("查询迁移结果失败: %v", err)
	}
	if got.LastUsedAt.Before(before) {
		t.Fatalf("last_used_at 应回填为迁移时刻而非 created_at: %v (created=%v)", got.LastUsedAt, oldCreated)
	}
	if got.DeletingAt != nil {
		t.Fatalf("新列 deleting_at 应为 NULL: %v", *got.DeletingAt)
	}
	// 模拟时间流逝：第二次迁移不得把已经变旧的 last_used_at 重新刷成 now。
	aged := time.Now().Add(-48 * time.Hour).UTC()
	if err := gdb.Exec(`UPDATE blobs SET last_used_at = ? WHERE sha256 = ?`,
		aged, strings.Repeat("a", 64)).Error; err != nil {
		t.Fatalf("改旧时间失败: %v", err)
	}
	if err := MigrateBlobLifecycle(gdb); err != nil {
		t.Fatalf("重复执行应幂等: %v", err)
	}
	if err := gdb.Raw(`SELECT last_used_at FROM blobs WHERE sha256 = ?`,
		strings.Repeat("a", 64)).Scan(&got.LastUsedAt).Error; err != nil {
		t.Fatalf("二次查询失败: %v", err)
	}
	if got.LastUsedAt.Sub(aged).Abs() > time.Millisecond {
		t.Fatalf("重复迁移不得重置 last_used_at: got=%v want=%v", got.LastUsedAt, aged)
	}
}
