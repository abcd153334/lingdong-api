package db

import (
	"fmt"

	"gorm.io/gorm"
)

// MigrateModelManifestDrop 删除旧的 manifest 表。
//
// 模型对外契约已收敛到 model_contracts；当前是新开发阶段、没有历史数据兼容要求，
// 因此直接 DROP 而不是回填。幂等：表不存在时直接返回。
func MigrateModelManifestDrop(gdb *gorm.DB) error {
	if err := gdb.Exec(`DROP TABLE IF EXISTS model_manifest_revisions`).Error; err != nil {
		return fmt.Errorf("db: 删除 model_manifest_revisions 失败: %w", err)
	}
	if err := gdb.Exec(`DROP TABLE IF EXISTS model_manifests`).Error; err != nil {
		return fmt.Errorf("db: 删除 model_manifests 失败: %w", err)
	}
	return nil
}
