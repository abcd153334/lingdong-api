package canvasjob

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/model"
)

const callWaitSchema = "ld_test_canvasjob_wait"

func callWaitDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + callWaitSchema).Error; err != nil {
		t.Fatalf("创建 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+callWaitSchema), silent)
	if err != nil {
		t.Fatalf("打开测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.CanvasCall{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + callWaitSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return gdb
}

// TestWaitCallNotifyResult 守：WaitCall 在调用被 FinishCall 写回后返回结果/错误码，超时返回 ErrCallTimeout。
func TestWaitCallNotifyResult(t *testing.T) {
	gdb := callWaitDB(t)
	ctx := context.Background()

	// 成功写回。
	call, err := CreateCall(ctx, gdb, 7, "PWAIT1", "session.list", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := ClaimCall(ctx, gdb, "worker-1", []string{"session.list"})
	if err != nil || claimed == nil || claimed.ID != call.ID {
		t.Fatalf("领单失败: %+v err=%v", claimed, err)
	}
	go func() {
		time.Sleep(120 * time.Millisecond)
		_ = FinishCall(context.Background(), gdb, call.ID, "worker-1", model.CanvasCallDone, []byte(`{"ok":true}`), "")
	}()
	started := time.Now()
	result, errorCode, err := WaitCall(ctx, gdb, call.ID)
	if err != nil || errorCode != "" || !strings.Contains(string(result), `"ok": true`) && !strings.Contains(string(result), `"ok":true`) {
		t.Fatalf("WaitCall 应返回结果: result=%s errorCode=%s err=%v", string(result), errorCode, err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("收到写回后应尽快返回，实际 %v", elapsed)
	}

	// 失败写回：返回 errorCode 且 err 为 nil（由调用方按 errorCode 映射）。
	failCall, err := CreateCall(ctx, gdb, 7, "PWAIT2", "session.list", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if claimed, err = ClaimCall(ctx, gdb, "worker-1", []string{"session.list"}); err != nil || claimed == nil {
		t.Fatalf("领单失败: %+v err=%v", claimed, err)
	}
	go func() {
		time.Sleep(120 * time.Millisecond)
		_ = FinishCall(context.Background(), gdb, failCall.ID, "worker-1", model.CanvasCallFailed, nil, "session_failed")
	}()
	result, errorCode, err = WaitCall(ctx, gdb, failCall.ID)
	if err != nil || errorCode != "session_failed" || len(result) != 0 {
		t.Fatalf("失败写回应返回 errorCode: result=%s errorCode=%s err=%v", string(result), errorCode, err)
	}

	// 一直未写回：按调用方 context 截止返回 ErrCallTimeout。
	timeoutCall, err := CreateCall(ctx, gdb, 7, "PWAIT3", "session.list", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	shortCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	started = time.Now()
	_, _, err = WaitCall(shortCtx, gdb, timeoutCall.ID)
	if !errors.Is(err, ErrCallTimeout) {
		t.Fatalf("超时应返回 ErrCallTimeout，实际 %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("超时应按 context 截止返回，实际 %v", elapsed)
	}
}
