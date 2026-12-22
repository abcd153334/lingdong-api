package db

import "gorm.io/gorm"

// MigrateBlobLifecycle 为存量 blobs 表补齐生命周期列（幂等，只追加）。
//
// 存量行的 last_used_at 回填为迁移时刻而不是 created_at：上线后仍保留一个完整宽限期，
// 避免部署瞬间把历史孤儿一次性全部放入删除队列；之后由 Blob GC 按稳定节拍逐步收敛。
func MigrateBlobLifecycle(gdb *gorm.DB) error {
	if gdb.Dialector.Name() != "postgres" || !gdb.Migrator().HasTable("blobs") {
		return nil
	}
	stmts := []string{
		`ALTER TABLE blobs ADD COLUMN IF NOT EXISTS deleting_at timestamptz`,
		`ALTER TABLE blobs ADD COLUMN IF NOT EXISTS last_used_at timestamptz NOT NULL DEFAULT now()`,
		`UPDATE blobs SET last_used_at = now() WHERE last_used_at IS NULL`,
		`ALTER TABLE blobs ALTER COLUMN last_used_at SET DEFAULT now()`,
		`ALTER TABLE blobs ALTER COLUMN last_used_at SET NOT NULL`,
	}
	for _, stmt := range stmts {
		if err := gdb.Exec(stmt).Error; err != nil {
			return err
		}
	}
	return nil
}
