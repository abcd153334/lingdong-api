package assistantmemory

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

const testSchema = "ld_test_assistantmemory"

func withTestDB(t *testing.T) {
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
	if err := gdb.AutoMigrate(&model.UserData{}, &model.UserDataClock{}); err != nil {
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
}

func TestReadSaveConflictUndo(t *testing.T) {
	withTestDB(t)
	ctx := context.Background()
	uid := uint64(901)

	empty, err := Read(ctx, uid)
	if err != nil || empty.Content != "" || empty.Revision != RevisionOf("") || empty.UndoAvailable {
		t.Fatalf("首次读取应为空文档: %+v err=%v", empty, err)
	}

	saved, err := Save(ctx, uid, "记住：默认中文分镜", empty.Revision, false)
	if err != nil || saved.Content != "记住：默认中文分镜" || saved.Revision != RevisionOf(saved.Content) || saved.UndoAvailable {
		t.Fatalf("保存失败: %+v err=%v", saved, err)
	}

	// 旧 revision 保存 → 冲突，不覆盖。
	if _, err := Save(ctx, uid, "覆盖", RevisionOf(""), false); !errors.Is(err, errs.AssistantMemoryConflict) {
		var def errs.Def
		if !errors.As(err, &def) || def.Code != errs.AssistantMemoryConflict.Code {
			t.Fatalf("期望冲突错误，得到 %v", err)
		}
	}

	// 自动提炼保存保留撤销槽。
	auto, err := Save(ctx, uid, "记住：默认中文分镜\n- 默认 16:9", saved.Revision, true)
	if err != nil || !auto.UndoAvailable {
		t.Fatalf("自动保存应保留撤销: %+v err=%v", auto, err)
	}
	restored, err := Undo(ctx, uid, auto.Revision)
	if err != nil || restored.Content != saved.Content || restored.UndoAvailable {
		t.Fatalf("撤销失败: %+v err=%v", restored, err)
	}
	// 撤销槽已清空：再次撤销不可用。
	if _, err := Undo(ctx, uid, restored.Revision); err == nil {
		t.Fatalf("无撤销槽时应报错")
	}
}

func TestSaveTooLarge(t *testing.T) {
	withTestDB(t)
	ctx := context.Background()
	_, err := Save(ctx, 902, strings.Repeat("记", MaxChars+1), RevisionOf(""), false)
	var def errs.Def
	if !errors.As(err, &def) || def.Code != errs.AssistantMemoryTooLarge.Code {
		t.Fatalf("期望超长错误，得到 %v", err)
	}
}

// 并发同 revision 保存必须严格一个成功、一个冲突（不能双成功互相覆盖）。
func TestConcurrentSaveCAS(t *testing.T) {
	withTestDB(t)
	ctx := context.Background()
	uid := uint64(903)
	base, err := Read(ctx, uid)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	type outcome struct {
		doc Document
		err error
	}
	results := make(chan outcome, 2)
	for _, content := range []string{"AAA", "BBB"} {
		go func(text string) {
			doc, saveErr := Save(ctx, uid, text, base.Revision, false)
			results <- outcome{doc: doc, err: saveErr}
		}(content)
	}
	success, conflict := 0, 0
	for i := 0; i < 2; i++ {
		got := <-results
		if got.err == nil {
			success++
			continue
		}
		var def errs.Def
		if errors.As(got.err, &def) && def.Code == errs.AssistantMemoryConflict.Code {
			conflict++
			continue
		}
		t.Fatalf("并发保存返回了意外错误: %v", got.err)
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("期望 1 成功 1 冲突，得到 success=%d conflict=%d", success, conflict)
	}
}
