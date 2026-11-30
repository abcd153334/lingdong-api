package db

import (
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/model"
	"lingdong-api/internal/testutil"
)

// 本文件守「一键更新已彻底移除」这一件事：表没了、配置行没了，且再跑一次不出错。
//
// 为什么要测"再跑一次"：这条迁移每次启动都会执行（没有 data_migrations 标记），
// 幂等性一旦破坏，第二次启动就会因"表不存在"而阻断启动 —— 那是升级之后才发作的故障。
func TestMigrateReleaseRemoveDropsTablesAndConfig(t *testing.T) {
	dsn := testutil.DSN(t)
	const schema = "ld_test_release_remove"
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}

	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + schema).Error; err != nil {
		t.Fatalf("建 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	// search_path 走 DSN 而不是 `SET`：连接池会换连接，会话级的 SET 不保证生效。
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+schema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	if err := gdb.AutoMigrate(&model.SystemConfig{}); err != nil {
		t.Fatalf("建 system_config 失败: %v", err)
	}
	// 手工造出旧版本的形状：两张表 + 一行配置。
	for _, ddl := range []string{
		`CREATE TABLE release_update_jobs (id bigserial PRIMARY KEY, request_id varchar(64))`,
		`CREATE TABLE release_agent_state (id smallint PRIMARY KEY, host varchar(128))`,
	} {
		if err := gdb.Exec(ddl).Error; err != nil {
			t.Fatalf("造旧表失败: %v", err)
		}
	}
	if err := gdb.Create(&model.SystemConfig{
		Key: "release_manifest_url", Value: model.MustJSON("off"),
	}).Error; err != nil {
		t.Fatalf("造旧配置行失败: %v", err)
	}

	applied, err := MigrateReleaseRemove(gdb)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if !applied {
		t.Fatal("表存在时应报告已删除")
	}

	var tables int64
	if err := gdb.Raw(
		`SELECT count(*) FROM pg_tables WHERE schemaname = current_schema()
		   AND tablename IN ('release_update_jobs','release_agent_state')`,
	).Scan(&tables).Error; err != nil {
		t.Fatalf("统计表失败: %v", err)
	}
	if tables != 0 {
		t.Fatalf("两张表应已删除，实际还剩 %d 张", tables)
	}

	var rows int64
	if err := gdb.Model(&model.SystemConfig{}).
		Where("key = ?", "release_manifest_url").Count(&rows).Error; err != nil {
		t.Fatalf("统计配置行失败: %v", err)
	}
	if rows != 0 {
		t.Fatal("release_manifest_url 配置行应已删除")
	}

	// 再跑一次：表已不存在、配置行已不存在，必须仍然是 nil 错误（启动不阻断）。
	applied2, err := MigrateReleaseRemove(gdb)
	if err != nil {
		t.Fatalf("第二次迁移不应报错: %v", err)
	}
	if applied2 {
		t.Fatal("表已不存在时不应报告「已删除」")
	}
}
