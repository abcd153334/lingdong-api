package db

import (
	"fmt"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/pkg/logger"
)

// MigrateReleaseRemove 删除「一键更新」遗留的两张表。
//
// 为什么整体删掉而不是留着停用：这套功能解决的是"管理员在后台点一下，把容器换成新版本"。
// 现在发布是自动的（CI 出镜像 + 自动更新），后台这一套等于在系统里长期放一条
// **能替换生产二进制**的通路 —— 它需要宿主机装一个特权 agent、需要一个能改清单的
// 配置项、还需要一条 PUT 到 Docker 的链路。功能不用了，通路就必须关掉，
// 否则它仍然是可以被误触发、也需要被持续审计的攻击面。
//
// 两张表里没有任何一列还是真相源：
//   - release_update_jobs：一次更新的执行记录（谁点的、走到哪步、回滚到哪个镜像）
//   - release_agent_state：宿主机更新程序的单行心跳
//
// 与 M46/M47 同款：靠 `DROP TABLE IF EXISTS` 自身幂等，不落 data_migrations 标记
// （标记会多出一个失败态：标记写进去了、删表失败 → 永远不再删）。
// 先看表在不在，只为了让日志能说清这次到底动了没有。
func MigrateReleaseRemove(gdb *gorm.DB) (bool, error) {
	// 配置行先删，且**不受"表还在不在"影响**：两次启动之间，表可能已经被删掉、
	// 而 `release_manifest_url` 那行还留着。放在存在性判断之后，这类库就永远清不掉。
	if err := purgeReleaseConfigKey(gdb); err != nil {
		return false, err
	}
	var exists bool
	if err := gdb.Raw(
		`SELECT to_regclass('release_update_jobs') IS NOT NULL OR to_regclass('release_agent_state') IS NOT NULL`,
	).Scan(&exists).Error; err != nil {
		return false, fmt.Errorf("db: 检查一键更新表是否存在失败: %w", err)
	}
	if !exists {
		return false, nil
	}
	// 不加 CASCADE：若真有别的对象依赖它们，宁可让迁移失败并被人看见。
	if err := gdb.Exec(`DROP TABLE IF EXISTS release_update_jobs, release_agent_state`).Error; err != nil {
		return false, fmt.Errorf("db: 删除一键更新表失败: %w", err)
	}
	return true, nil
}

// purgeReleaseConfigKey 删掉「发布清单地址」这条配置行。
//
// 为什么要单独删：`systemconfig.Keys` 已经没有这个键，所以它读不出来（功能上是死的），
// 但它仍然是库里的**一行残留数据** —— 备份、审计导出、排障时都会让人误以为
// "这台机器还能配置更新源"。DELETE 本身幂等，不需要额外标记。
func purgeReleaseConfigKey(gdb *gorm.DB) error {
	if err := gdb.Exec(`DELETE FROM system_config WHERE key = ?`, "release_manifest_url").Error; err != nil {
		return fmt.Errorf("db: 删除发布清单配置失败: %w", err)
	}
	return nil
}

// LogReleaseRemove 打一行说明（删表只跑一次，出事后的唯一线索就是它）。
func LogReleaseRemove(applied bool) {
	if !applied {
		return
	}
	logger.L().Info("已删除一键更新的两张表（release_update_jobs / release_agent_state）",
		zap.String("reason", "发布已改为自动更新，后台不再提供替换生产的入口"))
}
