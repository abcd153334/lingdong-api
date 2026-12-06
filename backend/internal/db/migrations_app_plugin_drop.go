package db

import (
	"fmt"

	"gorm.io/gorm"
)

// MigrateAppPluginDrop 删除已下线的声明式应用插件表。
//
// 这是不可逆的数据删除，属于产品决策：应用包已经取代该能力。
// DROP TABLE IF EXISTS 本身幂等，不需要写 data_migrations 标记。
func MigrateAppPluginDrop(gdb *gorm.DB) error {
	for _, table := range []string{
		"app_plugin_records",
		"app_plugin_installs",
		"app_plugins",
	} {
		if err := gdb.Exec("DROP TABLE IF EXISTS " + table).Error; err != nil {
			return fmt.Errorf("db: 删除已下线插件表 %s 失败: %w", table, err)
		}
	}
	return nil
}
