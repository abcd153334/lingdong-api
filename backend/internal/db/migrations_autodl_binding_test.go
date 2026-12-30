package db

import (
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/model"
)

const autoDLBindingMigSchema = "ld_test_m78"

func withAutoDLBindingMigDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("DROP SCHEMA IF EXISTS " + autoDLBindingMigSchema + " CASCADE").Error; err != nil {
		t.Fatalf("清理 schema 失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA " + autoDLBindingMigSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+autoDLBindingMigSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.Channel{}, &model.ModelBinding{}, &model.DataMigration{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + autoDLBindingMigSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return gdb
}

func mkMigChannel(t *testing.T, gdb *gorm.DB, name, adapter string) uint64 {
	t.Helper()
	ch := &model.Channel{
		Name: name, AdapterID: adapter, BaseURL: "https://example.test",
		Status: model.ChannelStatusEnabled, MultiKeyMode: "random",
		Weight: 1, Priority: 1, RPMLimit: 60, MaxConcurrency: 10,
	}
	if err := gdb.Create(ch).Error; err != nil {
		t.Fatalf("创建渠道失败: %v", err)
	}
	return ch.ID
}

func mkMigBinding(t *testing.T, gdb *gorm.DB, modelID string, channelID uint64, adapter, upstream string) {
	t.Helper()
	row := map[string]any{
		"model_id": modelID, "channel_id": channelID, "adapter_id": adapter,
		"upstream_model": upstream, "weight": 1, "priority": 1, "enabled": true,
		"created_at": time.Now(), "updated_at": time.Now(),
	}
	if err := gdb.Table("model_bindings").Create(row).Error; err != nil {
		t.Fatalf("创建绑定失败: %v", err)
	}
}

func bindingUpstreamOf(t *testing.T, gdb *gorm.DB, modelID string) string {
	t.Helper()
	var upstream string
	if err := gdb.Table("model_bindings").Select("upstream_model").
		Where("model_id = ?", modelID).Scan(&upstream).Error; err != nil {
		t.Fatalf("读取绑定 %s 失败: %v", modelID, err)
	}
	return upstream
}

// TestMigrateAutoDLBindingClear：只清空「有效适配器为 autodl 且非空且非旧哨兵」的旧别名；
// 旧哨兵、空值、非 AutoDL 有效适配器的行原样保留；重复执行幂等。
func TestMigrateAutoDLBindingClear(t *testing.T) {
	gdb := withAutoDLBindingMigDB(t)
	autoCh := mkMigChannel(t, gdb, "autodl-ch", "autodl")
	otherCh := mkMigChannel(t, gdb, "openai-ch", "openai")

	mkMigBinding(t, gdb, "m-alias", autoCh, "", "minimax-h3-flash")       // 旧别名 → 清空
	mkMigBinding(t, gdb, "m-legacy", autoCh, "", "autodl-video")          // 旧哨兵 → 保留
	mkMigBinding(t, gdb, "m-empty", autoCh, "", "")                       // 空 → 保留
	mkMigBinding(t, gdb, "m-override", otherCh, "autodl", "my_workflow")  // 行级覆盖为 autodl → 清空
	mkMigBinding(t, gdb, "m-openai", otherCh, "", "gpt-4o")               // 非 autodl → 保留
	mkMigBinding(t, gdb, "m-override-openai", autoCh, "openai", "gpt-4o") // 行级覆盖为 openai → 保留

	changed, err := MigrateAutoDLBindingClear(gdb)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if changed != 2 {
		t.Fatalf("应清空 2 行，实际 %d", changed)
	}
	cases := map[string]string{
		"m-alias":           "",
		"m-legacy":          "autodl-video",
		"m-empty":           "",
		"m-override":        "",
		"m-openai":          "gpt-4o",
		"m-override-openai": "gpt-4o",
	}
	for modelID, want := range cases {
		if got := bindingUpstreamOf(t, gdb, modelID); got != want {
			t.Fatalf("%s 期望 %q，实际 %q", modelID, want, got)
		}
	}

	// 幂等：再次执行命中 DataMigration 标记，不再改动。
	again, err := MigrateAutoDLBindingClear(gdb)
	if err != nil {
		t.Fatalf("重复迁移失败: %v", err)
	}
	if again != 0 {
		t.Fatalf("重复迁移应跳过，实际改动 %d 行", again)
	}
}
