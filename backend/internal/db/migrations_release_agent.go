package db

import (
	"fmt"

	"gorm.io/gorm"
)

// MigrateReleaseAgentDedup 把 `release_agent_state` 里同 (executor, host) 的重复行收敛成一行。
//
// 为什么必须在 EnsureIndexes 之前跑：紧随其后的 `uq_release_agent_state_executor_host`
// 是 required=true 的唯一索引，存量重复行会让它撞 23505 建不出来，而 required 的
// 语义是"拒绝启动" —— 一次没做的去重，代价是整个服务起不来。
//
// 留哪一行：seen_at 最大的（最新心跳）。其余删掉：它们只是"同一台机器的上一次启动"。
// 同 seen_at 时按 id 取大，保证结果确定（否则两台机器同时心跳时谁留下看运气）。
func MigrateReleaseAgentDedup(gdb *gorm.DB) error {
	const q = `
DELETE FROM release_agent_state a
 USING release_agent_state b
 WHERE a.executor = b.executor
   AND a.host     = b.host
   AND a.host    <> ''
   AND (a.seen_at < b.seen_at OR (a.seen_at = b.seen_at AND a.id < b.id))`
	if err := gdb.Exec(q).Error; err != nil {
		return fmt.Errorf("db: release_agent_state 去重失败: %w", err)
	}
	return nil
}
