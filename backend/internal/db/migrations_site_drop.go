package db

import (
	"fmt"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
)

// MigrationNameSiteDrop 是官网能力下线迁移在 data_migrations 里的标记名。
//
// 官网接口与模型已整体移除，但**旧表与官网媒资行必须保留**：升级不能删除
// 存量数据，回滚到旧版本时也需要继续读取它们。这里只写迁移标记（幂等）。
const MigrationNameSiteDrop = "m72_site_drop"

// MigrateSiteDrop 标记官网能力已下线（m72，无损）。
//
// 保留 5 张 app_default_site_* 旧表与 app_default_media 中的官网媒资行；
// 新代码不再读写它们，测试仍会校验迁移标记的幂等性。
func MigrateSiteDrop(gdb *gorm.DB) error {
	var done int64
	if err := gdb.Model(&model.DataMigration{}).
		Where("name = ?", MigrationNameSiteDrop).Count(&done).Error; err != nil {
		return fmt.Errorf("db: 查询官网下线迁移标记失败: %w", err)
	}
	if done > 0 {
		return nil
	}
	return gdb.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&model.DataMigration{
			Name: MigrationNameSiteDrop, AppliedAt: time.Now(),
		}).Error; err != nil {
			return fmt.Errorf("db: 写入官网下线迁移标记失败: %w", err)
		}
		return nil
	})
}
