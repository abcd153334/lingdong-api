package usermodel

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/service/contract"
)

// 数据库集成用例：需要 LD_TEST_DSN（与 internal/userdata 的约定一致）。
const testSchema = "ld_test_usermodel"

func withTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("LD_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	t.Setenv("APP_ENCRYPTION_KEY", "usermodel-test-master-key-0123456789abcdef")
	conf.Load()

	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + testSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+testSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	// 只需配置本体两张表；密钥/适配器表已随自定义模型清退，不再参与迁移与断言。
	if err := gdb.AutoMigrate(
		&model.UserData{},
		&model.UserDataClock{},
	); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + testSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func TestConfigLoad(t *testing.T) {
	gdb := withTestDB(t)
	ctx := context.Background()
	const userID uint64 = 3001

	cfg := map[string]any{
		"aiVendors": []any{map[string]any{"id": "vendor_a", "name": "A"}},
		"aiModels": []any{map[string]any{
			"id": "entry_a", "vendorId": "vendor_a", "adapterId": "openai",
		}},
		"modelRouting":   map[string]any{"llm": []any{"entry_a"}},
		"imageEditModel": "entry_edit",
	}
	insertConfig(t, gdb, userID, cfg)

	snap, err := Load(ctx, userID)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if len(snap.Models) != 1 {
		t.Fatalf("快照数量不符: %+v", snap)
	}
	if entry, ok := snap.FindModel("entry_a"); !ok || entry.VendorID != "vendor_a" {
		t.Fatalf("FindModel 结果不符: %+v ok=%v", entry, ok)
	}
	if snap.ImageEditModel != "entry_edit" {
		t.Fatalf("ImageEditModel 读取不符: %q", snap.ImageEditModel)
	}
}

func TestCloudEntryFromContract(t *testing.T) {
	editImage := modelcontract.CapabilitiesImage{Edit: true}
	snap := &contract.Snapshot{Contract: modelcontract.ModelContract{Models: []modelcontract.ModelElement{
		{Model: "deepseek-flash", Capability: modelcontract.ModelCapabilityLlm},
		{Model: "gpt-image-2.5-flare", Capability: modelcontract.ModelCapabilityImage},
		{
			Model:        "seedream-edit",
			Capability:   modelcontract.ModelCapabilityImage,
			Capabilities: modelcontract.Capabilities{Image: &editImage},
		},
	}}}

	entry, ok := cloudEntryFrom(snap, "gpt-image-2.5-flare")
	if !ok {
		t.Fatal("契约里存在的模型应合成云端条目")
	}
	if entry.ID != "cloud:gpt-image-2.5-flare" || entry.VendorID != CloudVendorID ||
		entry.ModelID != "gpt-image-2.5-flare" || entry.Capability != "image" || !entry.Enabled {
		t.Fatalf("云端条目合成结果不符: %+v", entry)
	}
	if !isCloudModel(entry) {
		t.Fatal("合成的条目必须被判为云端模型")
	}

	if imageEntry, ok := cloudEntryFrom(snap, "seedream-edit"); !ok || !imageEntry.ImageEdit {
		t.Fatalf("图片编辑能力投影不符: %+v ok=%v", imageEntry, ok)
	}
	if plainImage, ok := cloudEntryFrom(snap, "gpt-image-2.5-flare"); !ok || plainImage.ImageEdit {
		t.Fatalf("未声明 image.edit 的图片模型不应标记可编辑: %+v", plainImage)
	}
	if _, ok := cloudEntryFrom(snap, "not-in-contract"); ok {
		t.Fatal("契约里没有的模型不应合成条目")
	}
	if _, ok := cloudEntryFrom(nil, "deepseek-flash"); ok {
		t.Fatal("空快照不应合成条目")
	}
}

func insertConfig(t *testing.T, gdb *gorm.DB, userID uint64, cfg map[string]any) {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("序列化配置失败: %v", err)
	}
	now := time.Now()
	row := model.UserData{
		UserID:        userID,
		AppID:         0,
		Namespace:     ConfigNamespace,
		ItemKey:       ConfigItemKey,
		SchemaVersion: 1,
		Revision:      1,
		Value:         model.JSON(raw),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := gdb.Create(&row).Error; err != nil {
		t.Fatalf("写入配置失败: %v", err)
	}
}
