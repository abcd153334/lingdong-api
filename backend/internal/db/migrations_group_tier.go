package db

import (
	"fmt"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// M67：用户分组累充升级的存量兼容。
//
// 三件事：
//  1. 补齐 system_config.group_tiers 默认行。Seed 用的是 OnConflict{DoNothing}，
//     老库不会自动出现这个新键；缺键时管理台表单为空、自动升级永远关闭。
//     该语句天然幂等，不需要 DataMigration 标记。
//  2. 把空分组归一成 default（历史手工数据可能有空串）。
//  3. 只执行一次：把所有非 default 分组标记为「管理员手动设置」，避免首次开启
//     自动升级时把运营手工分配的档位覆盖掉。
const migrationUserGroupManual = "m67_user_group_manual_backfill"

// MigrateUserGroupManual 返回本次被锁定的用户行数（重复执行恒为 0）。
func MigrateUserGroupManual(gdb *gorm.DB) (int64, error) {
	if !gdb.Migrator().HasTable(&model.User{}) {
		return 0, nil
	}

	// ① 配置键补齐：不依赖 data_migrations，重复执行也是 no-op。
	if gdb.Migrator().HasTable(&model.SystemConfig{}) {
		if err := gdb.Exec(`
			INSERT INTO system_config (key, value, updated_at)
			VALUES (?, ?::jsonb, NOW())
			ON CONFLICT (key) DO NOTHING`,
			"group_tiers", `{"groups":{"default":{"threshold":0,"auto":true}}}`).Error; err != nil {
			return 0, fmt.Errorf("M67 补齐 group_tiers 配置失败: %w", err)
		}
	}

	// ② 空分组归一：幂等。
	if err := gdb.Exec(`
		UPDATE users SET "group" = 'default'
		 WHERE "group" = '' OR "group" IS NULL`).Error; err != nil {
		return 0, fmt.Errorf("M67 归一空分组失败: %w", err)
	}

	if !gdb.Migrator().HasTable(&model.DataMigration{}) {
		return 0, nil
	}

	// ③ 一次性锁档回填：claim 行与 UPDATE 同事务，多副本只有一个会执行。
	var changed int64
	err := gdb.Transaction(func(tx *gorm.DB) error {
		claim := model.DataMigration{Name: migrationUserGroupManual, AppliedAt: time.Now().UTC()}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&claim)
		if res.Error != nil {
			return fmt.Errorf("M67 写入迁移标记失败: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return nil
		}
		r := tx.Exec(`
			UPDATE users SET group_manual = TRUE
			 WHERE "group" <> 'default' AND group_manual = FALSE`)
		if r.Error != nil {
			return fmt.Errorf("M67 回填手动锁档失败: %w", r.Error)
		}
		changed = r.RowsAffected
		return nil
	})
	if err != nil {
		return 0, err
	}
	if changed > 0 {
		logger.L().Info("M67 已把存量非 default 分组标记为手动锁定",
			zap.Int64("rows", changed))
	}
	return changed, nil
}
