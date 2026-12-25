package db

import (
	"fmt"

	"gorm.io/gorm"
)

// MigrateWebAuthDrop 清理已下线的 Web 独立令牌表与 OAuth 授权码表。
//
// 当前 Web 认证：同源 Cookie 桥 / 跨域登录直接下发 lda_（HMAC 会话引用），
// 不再有授权码交换；两张旧表均无业务数据，幂等删除。
func MigrateWebAuthDrop(gdb *gorm.DB) error {
	for _, table := range []string{"web_access_tokens", "web_oauth_codes"} {
		if err := gdb.Exec("DROP TABLE IF EXISTS " + table).Error; err != nil {
			return fmt.Errorf("db: 删除 Web 旧认证表 %s 失败: %w", table, err)
		}
	}
	return nil
}
