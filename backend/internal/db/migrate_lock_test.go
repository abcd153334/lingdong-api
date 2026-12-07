package db

import (
	"context"
	"os"
	"testing"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// testLockID 是测试专用编号：不复用 UpdaterLockID，避免与真实执行器互相干扰。
const testLockID int64 = 741923999

// TestTryAdvisoryLockAliveAndRelease 守住"长任务期间能确认锁还在一条活着的连接上"。
//
// 会话级锁在连接断开时会静默释放；没有 Alive 就没有任何办法发现
// "本进程以为独占、另一个执行器已经拿到锁" —— 两者会并发切同一台机器。
func TestTryAdvisoryLockAliveAndRelease(t *testing.T) {
	dsn := os.Getenv("LD_TEST_DSN")
	if dsn == "" {
		if os.Getenv("LD_REQUIRE_TEST_DSN") == "1" {
			t.Fatal("LD_REQUIRE_TEST_DSN=1 但未设置 LD_TEST_DSN：集成用例不允许被静默跳过")
		}
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	gdb, err := gorm.Open(postgres.Open(dsn),
		&gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	ctx := context.Background()

	lock, ok, err := TryAdvisoryLock(gdb, testLockID)
	if err != nil || !ok {
		t.Fatalf("首次获取锁失败: ok=%v err=%v", ok, err)
	}
	if !lock.Alive(ctx) {
		t.Fatal("刚获取的锁应报告存活")
	}

	// 同号锁只能被一个连接持有。
	second, ok2, err := TryAdvisoryLock(gdb, testLockID)
	if err != nil {
		t.Fatalf("第二次获取锁返回错误: %v", err)
	}
	if ok2 {
		second.Release()
		t.Fatal("同一把 advisory lock 不应被两个连接同时持有")
	}

	lock.Release()
	if lock.Alive(ctx) {
		t.Fatal("释放后的句柄不应再报告存活")
	}
	third, ok3, err := TryAdvisoryLock(gdb, testLockID)
	if err != nil || !ok3 {
		t.Fatalf("释放后应可重新获取: ok=%v err=%v", ok3, err)
	}
	third.Release()
}
