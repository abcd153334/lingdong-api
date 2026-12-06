package db

import (
	"fmt"

	"gorm.io/gorm"
)

// MigrateDropModelCapabilityColumns 删除 models 上已废弃的 capabilities / endpoints 列。
//
// 能力与端点唯一作者是 model_contracts；这两列不再由 model.Model 映射，
// 必须显式 DROP（GORM AutoMigrate 不会删除列）。幂等。
func MigrateDropModelCapabilityColumns(gdb *gorm.DB) error {
	if !gdb.Migrator().HasTable("models") {
		return nil
	}
	for _, column := range []string{"capabilities", "endpoints"} {
		if err := gdb.Exec("ALTER TABLE models DROP COLUMN IF EXISTS " + column).Error; err != nil {
			return fmt.Errorf("db: 删除 models.%s 失败: %w", column, err)
		}
	}
	return nil
}
