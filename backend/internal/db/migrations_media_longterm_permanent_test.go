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

func withMediaLongtermPermanentDB(t *testing.T, schema string, models ...any) *gorm.DB {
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
	if err := admin.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE").Error; err != nil {
		t.Fatalf("清理 schema 失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("建 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+schema), silent)
	if err != nil {
		t.Fatalf("连接 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(models...); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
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
	return gdb
}

func TestMigrateMediaLongtermPermanent(t *testing.T) {
	gdb := withMediaLongtermPermanentDB(t, "ld_test_m79_media_longterm_permanent",
		&model.LongTermFile{}, &model.CanvasMediaItem{}, &model.LlmChatAttachment{}, &model.DataMigration{})
	// 模拟升级前表结构：llm_chat_attachments 仍有 expires_at 镜像列（新模型已不包含）。
	if err := gdb.Exec(`ALTER TABLE llm_chat_attachments
		ADD COLUMN expires_at timestamptz NOT NULL DEFAULT '2020-01-01T00:00:00Z'::timestamptz`).Error; err != nil {
		t.Fatalf("补建旧镜像列失败: %v", err)
	}

	now := time.Now().UTC()
	future := now.Add(24 * time.Hour)
	past := now.Add(-time.Hour)
	rows := []model.LongTermFile{
		{ID: "M79LT_ML_ACTIVE", UserID: 1, Origin: model.LongTermOriginMediaLibrary, CreatedAt: now, ExpiresAt: future},
		{ID: "M79LT_CHAT_ACTIVE", UserID: 1, Origin: model.LongTermOriginChatAttachment, CreatedAt: now, ExpiresAt: future},
		{ID: "M79LT_MISCLASS", UserID: 1, Origin: model.LongTermOriginOpenAPI, CreatedAt: now, ExpiresAt: future},
		{ID: "M79LT_OPENAPI_ACTIVE", UserID: 1, Origin: model.LongTermOriginOpenAPI, CreatedAt: now, ExpiresAt: future},
		{ID: "M79LT_ML_EXPIRED", UserID: 1, Origin: model.LongTermOriginMediaLibrary, CreatedAt: now, ExpiresAt: past},
		{ID: "M79LT_CHAT_EXPIRED", UserID: 1, Origin: model.LongTermOriginChatAttachment, CreatedAt: now, ExpiresAt: past},
	}
	if err := gdb.Create(&rows).Error; err != nil {
		t.Fatalf("造长期文件失败: %v", err)
	}
	items := []model.CanvasMediaItem{
		{ID: "M79MI_ACTIVE", UserID: 1, Type: "image", Name: "a", LongTermFileID: "M79LT_ML_ACTIVE", Origin: "upload", CreatedAt: now, UpdatedAt: now},
		{ID: "M79MI_MISCLASS", UserID: 1, Type: "image", Name: "b", LongTermFileID: "M79LT_MISCLASS", Origin: "upload", CreatedAt: now, UpdatedAt: now},
	}
	if err := gdb.Create(&items).Error; err != nil {
		t.Fatalf("造素材行失败: %v", err)
	}
	atts := []model.LlmChatAttachment{
		{ID: "M79LCA_ACTIVE", UserID: 1, Name: "a.txt", Kind: "document", Mime: "text/plain", Size: 1, LongtermFileID: "M79LT_CHAT_ACTIVE", CreatedAt: now},
		{ID: "M79LCA_EXPIRED", UserID: 1, Name: "b.txt", Kind: "document", Mime: "text/plain", Size: 1, LongtermFileID: "M79LT_CHAT_EXPIRED", CreatedAt: now},
	}
	if err := gdb.Create(&atts).Error; err != nil {
		t.Fatalf("造附件行失败: %v", err)
	}

	// dry-run：只统计，不改数据也不删列。
	dry, err := MigrateMediaLongtermPermanent(gdb, true)
	if err != nil {
		t.Fatalf("dry-run 失败: %v", err)
	}
	if !dry.DryRun || dry.LongTermRows != 3 || !dry.ChatAttachmentColDropped || dry.ExpiredLeft != 2 {
		t.Fatalf("dry-run 报告不符: %+v", dry)
	}
	if has, err := columnExists(gdb, "llm_chat_attachments", "expires_at"); err != nil || !has {
		t.Fatalf("dry-run 不应删列: has=%v err=%v", has, err)
	}

	rep, err := MigrateMediaLongtermPermanent(gdb, false)
	if err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	if rep.Skipped || rep.LongTermRows != 3 || !rep.ChatAttachmentColDropped || rep.ExpiredLeft != 2 {
		t.Fatalf("迁移报告不符: %+v", rep)
	}
	if has, err := columnExists(gdb, "llm_chat_attachments", "expires_at"); err != nil || has {
		t.Fatalf("镜像列应被删除: has=%v err=%v", has, err)
	}

	expect := map[string]bool{
		"M79LT_ML_ACTIVE":      true,
		"M79LT_CHAT_ACTIVE":    true,
		"M79LT_MISCLASS":       true,
		"M79LT_OPENAPI_ACTIVE": false,
		"M79LT_ML_EXPIRED":     false,
		"M79LT_CHAT_EXPIRED":   false,
	}
	for id, wantPermanent := range expect {
		var got model.LongTermFile
		if err := gdb.Where("id = ?", id).Take(&got).Error; err != nil {
			t.Fatalf("查询 %s 失败: %v", id, err)
		}
		if model.IsPermanentExpiresAt(got.ExpiresAt) != wantPermanent {
			t.Fatalf("%s 永久标记不符：expires_at=%v want=%v", id, got.ExpiresAt, wantPermanent)
		}
	}
	var stillFuture model.LongTermFile
	if err := gdb.Where("id = ?", "M79LT_OPENAPI_ACTIVE").Take(&stillFuture).Error; err != nil {
		t.Fatal(err)
	}
	if d := stillFuture.ExpiresAt.Sub(future); d < -time.Millisecond || d > time.Millisecond {
		t.Fatalf("openapi 行不应改动：%v", stillFuture.ExpiresAt)
	}
	var expired model.LongTermFile
	if err := gdb.Where("id = ?", "M79LT_ML_EXPIRED").Take(&expired).Error; err != nil {
		t.Fatal(err)
	}
	if !expired.ExpiresAt.Before(now) {
		t.Fatalf("已过期存量不应被恢复：%v", expired.ExpiresAt)
	}
	var attCount int64
	if err := gdb.Model(&model.LlmChatAttachment{}).Count(&attCount).Error; err != nil {
		t.Fatal(err)
	}
	if attCount != 2 {
		t.Fatalf("迁移不应删除附件行：%d", attCount)
	}

	// 幂等：第二次执行直接跳过。
	again, err := MigrateMediaLongtermPermanent(gdb, false)
	if err != nil {
		t.Fatalf("二次迁移失败: %v", err)
	}
	if !again.Skipped {
		t.Fatalf("二次迁移应 Skipped: %+v", again)
	}

	// 删列已完成、marker 被清掉时重跑：不报错、不重复改数据。
	if err := gdb.Exec("DELETE FROM data_migrations WHERE name = ?", MigrationNameMediaLongtermPermanent).Error; err != nil {
		t.Fatal(err)
	}
	rerun, err := MigrateMediaLongtermPermanent(gdb, false)
	if err != nil {
		t.Fatalf("删列后重跑失败: %v", err)
	}
	if rerun.LongTermRows != 0 || rerun.ChatAttachmentColDropped {
		t.Fatalf("删列后重跑不应再有变更: %+v", rerun)
	}
}

func TestMigrateMediaLongtermPermanentSkipsWithoutTable(t *testing.T) {
	gdb := withMediaLongtermPermanentDB(t, "ld_test_m79_missing_lt", &model.DataMigration{})
	rep, err := MigrateMediaLongtermPermanent(gdb, false)
	if err != nil {
		t.Fatalf("缺表跳过不应报错: %v", err)
	}
	if !rep.Skipped {
		t.Fatalf("缺 longterm_files 应跳过: %+v", rep)
	}
}
