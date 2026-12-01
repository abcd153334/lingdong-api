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

const factoryBindingMigSchema = "ld_test_m65"

func withFactoryBindingMigDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + factoryBindingMigSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+factoryBindingMigSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.Model{}, &model.Channel{}, &model.ModelBinding{},
		&model.DataMigration{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + factoryBindingMigSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return gdb
}

// putFactoryFixture 用 map 插入（enabled 带 default:true，结构体表达不了显式 false）。
func putFactoryFixture(t *testing.T, gdb *gorm.DB, modelID, presetGroup string,
	status int16, keys string, bindingEnabled bool, deleted bool) uint64 {
	t.Helper()
	if err := gdb.Table("models").Create(map[string]any{
		"id": modelID, "display_name": modelID, "vendor": "v", "modality": "chat",
		"billing_mode": model.BillingModeCall, "enabled": false, "is_free": false,
		"version": 1, "preset_group": presetGroup,
		"created_at": time.Now(), "updated_at": time.Now(),
	}).Error; err != nil {
		t.Fatalf("插入模型 %s 失败: %v", modelID, err)
	}
	chName := modelID + "-ch"
	if err := gdb.Table("channels").Create(map[string]any{
		"name": chName, "adapter_id": "openai", "base_url": "https://example.test/v1",
		"keys": keys, "multi_key_mode": "random", "groups": `["default"]`,
		"status": status, "preset_group": presetGroup, "weight": 1, "priority": 1,
		"auto_ban": false, "created_at": time.Now(), "updated_at": time.Now(),
	}).Error; err != nil {
		t.Fatalf("插入渠道失败: %v", err)
	}
	var ch model.Channel
	if err := gdb.Where("name = ?", chName).First(&ch).Error; err != nil {
		t.Fatalf("回读渠道失败: %v", err)
	}
	chID := ch.ID
	row := map[string]any{
		"model_id": modelID, "channel_id": chID, "upstream_model": "",
		"weight": 1, "priority": 1, "enabled": bindingEnabled,
		"created_at": time.Now(), "updated_at": time.Now(),
	}
	if deleted {
		row["deleted_at"] = time.Now()
	}
	if err := gdb.Table("model_bindings").Create(row).Error; err != nil {
		t.Fatalf("插入绑定失败: %v", err)
	}
	return chID
}

func bindingEnabledOf(t *testing.T, gdb *gorm.DB, modelID string) bool {
	t.Helper()
	var enabled bool
	if err := gdb.Table("model_bindings").Select("enabled").
		Where("model_id = ?", modelID).Scan(&enabled).Error; err != nil {
		t.Fatalf("读取绑定 %s 失败: %v", modelID, err)
	}
	return enabled
}

// M65 只扶正"出厂模型 × 停用空密钥出厂渠道"上的停用绑定，其余四态一律不动；
// 重复执行因 DataMigration 标记直接跳过。
func TestMigrateFactoryBindingEnable(t *testing.T) {
	gdb := withFactoryBindingMigDB(t)

	cases := []struct {
		modelID     string
		presetGroup string
		status      int16
		keys        string
		enabled     bool
		deleted     bool
		wantEnabled bool
	}{
		{"m-factory", "builtin.test", model.ChannelStatusDisabled, "[]", false, false, true},
		{"m-operator", "", model.ChannelStatusDisabled, "[]", false, false, false},
		{"m-live-channel", "builtin.test", model.ChannelStatusEnabled, `["cipher"]`, false, false, false},
		{"m-with-key", "builtin.test", model.ChannelStatusDisabled, `["cipher"]`, false, false, false},
		{"m-already-on", "builtin.test", model.ChannelStatusDisabled, "[]", true, false, true},
		{"m-deleted", "builtin.test", model.ChannelStatusDisabled, "[]", false, true, false},
	}
	for _, c := range cases {
		putFactoryFixture(t, gdb, c.modelID, c.presetGroup, c.status, c.keys, c.enabled, c.deleted)
	}

	changed, err := MigrateFactoryBindingEnable(gdb)
	if err != nil {
		t.Fatalf("M65 执行失败: %v", err)
	}
	if changed != 1 {
		t.Fatalf("应只改 1 行，实际 %d", changed)
	}
	for _, c := range cases {
		if got := bindingEnabledOf(t, gdb, c.modelID); got != c.wantEnabled {
			t.Errorf("%s 的 enabled = %v, want %v", c.modelID, got, c.wantEnabled)
		}
	}

	var n int64
	if err := gdb.Model(&model.DataMigration{}).
		Where("name = ?", migrationFactoryBindingEnable).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("M65 标记应恰好一行，实际 %d", n)
	}

	// 再手工停掉一条已扶正的绑定，重复执行不得重新扶正（运营决定优先）。
	if err := gdb.Table("model_bindings").Where("model_id = ?", "m-factory").
		Update("enabled", false).Error; err != nil {
		t.Fatal(err)
	}
	changed, err = MigrateFactoryBindingEnable(gdb)
	if err != nil {
		t.Fatalf("M65 重复执行失败: %v", err)
	}
	if changed != 0 {
		t.Fatalf("重复执行应 0 改动，实际 %d", changed)
	}
	if bindingEnabledOf(t, gdb, "m-factory") {
		t.Fatal("运营手工停用的绑定被重复扶正了")
	}
}
