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

const longTermOriginMigTestSchema = "ld_test_m72_longterm_origin"

func withLongTermOriginMigDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("DROP SCHEMA IF EXISTS " + longTermOriginMigTestSchema + " CASCADE").Error; err != nil {
		t.Fatalf("清理 schema 失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA " + longTermOriginMigTestSchema).Error; err != nil {
		t.Fatalf("建 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+longTermOriginMigTestSchema), silent)
	if err != nil {
		t.Fatalf("连接 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.LongTermFile{}, &model.CanvasMediaItem{}, &model.LlmChatAttachment{}, &model.DataMigration{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + longTermOriginMigTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return gdb
}

func TestMigrateLongTermOrigin(t *testing.T) {
	gdb := withLongTermOriginMigDB(t)
	now := time.Now().UTC()
	exp := now.Add(24 * time.Hour)
	rows := []model.LongTermFile{
		{ID: "M72LT1", UserID: 1, SizeBytes: 10, CreatedAt: now, ExpiresAt: exp},
		{ID: "M72LT2", UserID: 1, SizeBytes: 20, CreatedAt: now, ExpiresAt: exp},
		{ID: "M72LT3", UserID: 1, SizeBytes: 30, CreatedAt: now, ExpiresAt: exp},
	}
	if err := gdb.Create(&rows).Error; err != nil {
		t.Fatalf("造长期文件失败: %v", err)
	}
	if err := gdb.Create(&model.CanvasMediaItem{
		ID: "M72MI1", UserID: 1, Type: "image", Name: "a", LongTermFileID: "M72LT1", Origin: "upload",
		CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("造素材失败: %v", err)
	}
	if err := gdb.Create(&model.LlmChatAttachment{
		ID: "lca_m72", UserID: 1, Name: "b", Kind: "image", Mime: "image/png", Size: 20,
		LongtermFileID: "M72LT2", CreatedAt: now, ExpiresAt: exp,
	}).Error; err != nil {
		t.Fatalf("造聊天附件失败: %v", err)
	}

	rep, err := MigrateLongTermOrigin(gdb, false)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if rep.MediaLibrary != 1 || rep.ChatAttach != 1 {
		t.Fatalf("回填数量不正确: %+v", rep)
	}
	want := map[string]string{
		"M72LT1": model.LongTermOriginMediaLibrary,
		"M72LT2": model.LongTermOriginChatAttachment,
		"M72LT3": model.LongTermOriginOpenAPI,
	}
	for id, origin := range want {
		var got model.LongTermFile
		if err := gdb.Where("id = ?", id).First(&got).Error; err != nil {
			t.Fatalf("读取 %s 失败: %v", id, err)
		}
		if got.Origin != origin {
			t.Fatalf("%s origin 期望 %q，实际 %q", id, origin, got.Origin)
		}
	}
	second, err := MigrateLongTermOrigin(gdb, false)
	if err != nil {
		t.Fatalf("二次迁移失败: %v", err)
	}
	if !second.Skipped {
		t.Fatalf("二次迁移应跳过: %+v", second)
	}
}
