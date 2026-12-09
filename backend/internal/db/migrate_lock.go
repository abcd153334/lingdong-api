package db

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"time"

	"gorm.io/gorm"
)

// migrateLockID 是迁移用的 advisory lock 编号。
//
// 取值规则：任意固定的 int64，只要全平台一致。选这个数是因为它不像业务 ID，
// 全局 grep 能唯一定位；**改它等于换锁**，两个版本共存时会各锁各的（等于没锁）。
const migrateLockID int64 = 741923001

// migrateLockWait 是第二个实例等锁的上限。
//
// 迁移本身通常 <10s，但首次建库 + 索引 CONCURRENTLY 可能到分钟级。
// 超时后**拒绝启动**而不是跳过迁移：跳过意味着带着旧表结构对外服务，
// 表现是随机 500（列不存在），比启动失败难查得多。
//
// 这里必须覆盖「另一个节点首启、且数据库跨机房」的最坏情况：
// 实测外置库 RTT 55ms 时，首启的迁移+种子约 4–5 分钟。按 120s 等锁会让
// 第二个节点在第一个节点还没跑完时就 FATAL 退出并进入重启循环 ——
// 集群冷启动看起来像"起不来"。等锁上限与容器健康检查窗口（900s）对齐。
const migrateLockWait = 600 * time.Second

// DocsWarmLockID 是「文档预热」的 advisory lock 编号。
//
// 与迁移锁不同号：两者可能同时发生（一个实例在迁移、另一个已完成并开始预热），
// 共号会让预热被迁移锁挡住或反之。编号一旦发布就不要改 —— 改了等于换锁，
// 滚动升级期间新旧版本会各锁各的（等于没锁）。
const DocsWarmLockID int64 = 741923002

// UpdaterLockID 是「一键更新执行器」的 advisory lock 编号。
//
// 一台机器只允许一个执行器：两个实例会各自领到一条任务，然后并发切同一台机器
// （一个在备份、一个在换容器）。任务表的唯一索引只防"两条 active 并存"，
// 防不住"两个执行者抢同一条" —— 那要靠这把锁。
//
// 仍然与迁移锁/预热锁不同号：执行器要长时间持锁（分钟级的构建），
// 共号会把后端启动卡在执行器后面。
const UpdaterLockID int64 = 741923003

// LockHandle 是 TryAdvisoryLock 返回的锁句柄。
//
// 为什么不是裸的 release 函数：advisory lock 是**会话级**的，连接被中间层
// （PgBouncer / LB / 网络抖动）断开时锁会静默释放，而进程仍以为独占。
// 长任务（分钟级的构建/切换）必须能周期性确认"锁还在这条连接上"。
type LockHandle struct {
	conn *sql.Conn
	id   int64
	once sync.Once
}

// Alive 校验锁是否仍由本连接持有。
//
// 查询走**持锁的同一条连接**，因此 pid = pg_backend_pid() 就是锁的持有者；
// 这条连接只用于持锁，不会混入其它 advisory lock。查询失败（连接已断）即视为丢失。
func (h *LockHandle) Alive(ctx context.Context) bool {
	if h == nil || h.conn == nil {
		return false
	}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var n int
	err := h.conn.QueryRowContext(qctx,
		`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid()`).Scan(&n)
	return err == nil && n > 0
}

// Release 解锁并归还连接；可重复调用（defer 与丢失重建同时发生也安全）。
func (h *LockHandle) Release() {
	if h == nil {
		return
	}
	h.once.Do(func() {
		if h.conn == nil {
			return
		}
		_, _ = h.conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", h.id)
		_ = h.conn.Close()
	})
}

// TryAdvisoryLock 尝试获取一个会话级 advisory lock；拿不到立即返回 ok=false（不阻塞）。
//
// 用途：只允许一个实例做「全表重算」这类一次性工作（main.warmDocs），
// 以及一台机器只允许一个更新执行器（UpdaterLockID）。
// 与 WithMigrationLock 的区别：迁移必须**等到**锁（跳过迁移会带着旧表结构对外），
// 而预热是幂等增强，等锁只会把启动拖慢、把容器探针拖过 timeout，所以 try + 跳过。
func TryAdvisoryLock(gdb *gorm.DB, id int64) (*LockHandle, bool, error) {
	return TryAdvisoryLockCtx(context.Background(), gdb, id)
}

// TryAdvisoryLockCtx 是带超时的版本：执行器的启动/重建锁不能无限期挂住。
func TryAdvisoryLockCtx(ctx context.Context, gdb *gorm.DB, id int64) (*LockHandle, bool, error) {
	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, false, fmt.Errorf("db: 取连接池失败: %w", err)
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// 必须独占一条连接：advisory lock 是会话级的，从池里随手取会导致
	// "锁在这条、解锁在另一条"，锁要等连接被回收才释放。
	conn, err := sqlDB.Conn(qctx)
	if err != nil {
		return nil, false, fmt.Errorf("db: 取独占连接失败: %w", err)
	}
	var got bool
	if err := conn.QueryRowContext(qctx, "SELECT pg_try_advisory_lock($1)", id).Scan(&got); err != nil {
		_ = conn.Close()
		return nil, false, fmt.Errorf("db: 获取 advisory lock 失败: %w", err)
	}
	if !got {
		_ = conn.Close()
		return nil, false, nil
	}
	return &LockHandle{conn: conn, id: id}, true, nil
}

// WithMigrationLock 在会话级 advisory lock 内执行 fn。
//
// 为什么必须加锁：多副本同时启动时，AutoMigrate 会并发执行 ALTER TABLE。
// PG 的 DDL 虽然有表级锁，但 GORM 的 AutoMigrate 是「先查 information_schema
// 再决定 ALTER」，两个副本都查到"缺列"就都会 ALTER，第二个必然报
// duplicate column，于是**整个副本启动失败**并进入重启循环。
// 索引 CONCURRENTLY 更糟：并发建同名索引会留下 invalid 索引。
//
// 会话级（pg_advisory_lock）而不是事务级：AutoMigrate 与个别数据迁移内部
// 有自己的事务，把 DDL 包进外层事务会让 CONCURRENTLY 直接不可用。
func WithMigrationLock(gdb *gorm.DB, fn func() error) error {
	sqlDB, err := gdb.DB()
	if err != nil {
		return fmt.Errorf("db: 取连接池失败: %w", err)
	}
	ctx := context.Background()
	// 必须独占一条连接：advisory lock 是会话级的，从连接池里随手取连接
	// 会导致"锁在这条、解锁在另一条"，锁永远不释放（直到那条连接被回收）。
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("db: 取独占连接失败: %w", err)
	}
	defer func() { _ = conn.Close() }()

	// lock_timeout 让「另一个副本正在迁移」表现为可控的错误，而不是无限挂住
	// （编排层看到的是容器一直 not healthy，没有任何日志）。
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("SET lock_timeout = '%dms'", migrateLockWait.Milliseconds())); err != nil {
		return fmt.Errorf("db: 设置 lock_timeout 失败: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", migrateLockID); err != nil {
		return fmt.Errorf("db: 获取迁移锁失败（另一实例正在迁移或等待超时）: %w", err)
	}
	// 解锁失败不值得阻断：连接关闭时会话级锁自动释放。
	defer func() {
		_, _ = conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", migrateLockID)
	}()

	return fn()
}
