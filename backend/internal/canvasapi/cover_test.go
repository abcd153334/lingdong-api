package canvasapi

import (
	"os"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

// 本文件守的是「封面路径由路径索引派生」的可验证契约：
//  1. 固定名 `thumbs/project-cover.<ext>` 优先于历史裁剪产物 `thumbs/project-cover_*`；
//  2. 列表批量派生与单项目派生口径一致；
//  3. 没有封面路径时返回空串，不臆造路径。

const coverTestSchema = "ld_test_canvas_cover"

func coverTestDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + coverTestSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if containsQuery(dsn) {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+coverTestSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.WorkspacePath{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + coverTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func TestCoverPathDerivation(t *testing.T) {
	gdb := coverTestDB(t)
	now := time.Now()
	rows := []model.WorkspacePath{
		{ProjectID: "p1", Path: "thumbs/project-cover_old.png", Kind: "file", Version: 1, UpdatedAt: now.Add(-time.Hour)},
		{ProjectID: "p1", Path: "thumbs/project-cover.webp", Kind: "file", Version: 1, UpdatedAt: now},
		{ProjectID: "p2", Path: "thumbs/project-cover_abc.png", Kind: "file", Version: 1, UpdatedAt: now},
		{ProjectID: "p2", Path: "assets/a.png", Kind: "file", Version: 1, UpdatedAt: now},
	}
	if err := gdb.Create(&rows).Error; err != nil {
		t.Fatalf("写入路径索引失败: %v", err)
	}

	if got := coverPathOf("p1"); got != "thumbs/project-cover.webp" {
		t.Fatalf("固定名应优先: got %q", got)
	}
	if got := coverPathOf("p2"); got != "thumbs/project-cover_abc.png" {
		t.Fatalf("历史裁剪产物应可回退: got %q", got)
	}
	if got := coverPathOf("p3"); got != "" {
		t.Fatalf("无封面应为空: got %q", got)
	}

	covers := coverPathsOf([]string{"p1", "p2", "p3"})
	if covers["p1"] != "thumbs/project-cover.webp" || covers["p2"] != "thumbs/project-cover_abc.png" {
		t.Fatalf("批量派生与单项目不一致: %#v", covers)
	}
	if _, ok := covers["p3"]; ok {
		t.Fatalf("无封面项目不应出现在结果里: %#v", covers)
	}
}
