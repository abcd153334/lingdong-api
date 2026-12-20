package db

import (
	"fmt"

	"gorm.io/gorm"
)

// MigrateCanvasMediaTagsDrop 删除已下线的素材库标签表。
//
// 标签能力已整体移除（前端契约、桌面主进程、服务端 handler 全部删除），表随之废弃。
// 这是不可逆的数据删除，属于产品决策：素材库为全新开发，无历史标签数据需要保留。
// DROP TABLE IF EXISTS 本身幂等，不需要写 data_migrations 标记。
func MigrateCanvasMediaTagsDrop(gdb *gorm.DB) error {
	for _, table := range []string{
		"canvas_media_tag_links",
		"canvas_media_tags",
	} {
		if err := gdb.Exec("DROP TABLE IF EXISTS " + table).Error; err != nil {
			return fmt.Errorf("db: 删除素材库标签表 %s 失败: %w", table, err)
		}
	}
	return nil
}
