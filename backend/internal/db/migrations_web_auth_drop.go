package db

import (
	"fmt"

	"gorm.io/gorm"
)

// MigrateWebAuthDrop 删除已下线的 Web 独立站内认证表。
//
// Web 端已统一使用开放接口会话票（/api/user/login），不再签发授权码/独立访问令牌；
// 这是未上线阶段的整体重构，无历史数据保留需求。DROP TABLE IF EXISTS 幂等。
func MigrateWebAuthDrop(gdb *gorm.DB) error {
	for _, table := range []string{
		"web_oauth_codes",
		"web_access_tokens",
	} {
		if err := gdb.Exec("DROP TABLE IF EXISTS " + table).Error; err != nil {
			return fmt.Errorf("db: 删除 Web 站内认证表 %s 失败: %w", table, err)
		}
	}
	return nil
}
