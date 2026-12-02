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

// M66：托管密钥时限机制整体移除（2026-12-02 语义变更）。
//
// 三条时限（轮换重叠窗口 72h / 托管 180 天闲置过期 / 自举轮换 10 分钟间隔）
// 从代码中删除后，库里的存量痕迹一并清理，按「被取消的策略从未存在」口径处理：
//
//  1. 恢复被闲置过期自动禁用的托管密钥（status=2 + disabled_reason='expired'）。
//     该禁用的唯一成因是被删策略 —— 保留它等于继续惩罚存量用户（应用永久 401）。
//     admin_block 是人工处置，严格不动。
//  2. 托管密钥 expired_at 置 NULL（永不过期的新语义；字段保留，自建 KEY 仍用）。
//  3. DROP prev_key_hash / prev_key_expires_at 两列（重叠窗口的唯一痕迹；
//     部分索引 idx_api_keys_prev_hash 随列消失，obsoleteIndexes 另有兜底）。
//  4. system_config.hosted_key JSON 剔除 expire_days / rotate_overlap_hours
//     两个废弃键（新代码的解析已不认识它们；jsonb 的 `-` 运算符对不存在的键幂等）。
//
// DataMigration 标记保证只跑一次。
const migrationHostedKeySemantics = "m66_hosted_key_semantics"

// MigrateHostedKeySemantics 清理托管密钥时限痕迹，返回本次改动行数（重复执行恒为 0）。
func MigrateHostedKeySemantics(gdb *gorm.DB) (int64, error) {
	if !gdb.Migrator().HasTable(&model.DataMigration{}) ||
		!gdb.Migrator().HasTable(&model.APIKey{}) {
		return 0, nil
	}

	var changed int64
	err := gdb.Transaction(func(tx *gorm.DB) error {
		// claim 行与 UPDATE 同事务：多副本只有一个能插入成功（主键冲突即跳过）。
		claim := model.DataMigration{
			Name: migrationHostedKeySemantics, AppliedAt: time.Now().UTC(),
		}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&claim)
		if res.Error != nil {
			return fmt.Errorf("M66 写入迁移标记失败: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return nil
		}

		// ① 恢复被闲置过期的托管密钥。
		r1 := tx.Exec(`
			UPDATE api_keys
			   SET status = 1, disabled_reason = '', updated_at = NOW()
			 WHERE kind = 'hosted' AND status = 2
			   AND disabled_reason = 'expired' AND deleted_at IS NULL`)
		if r1.Error != nil {
			return fmt.Errorf("M66 恢复闲置过期托管密钥失败: %w", r1.Error)
		}

		// ② 托管密钥永不过期：expired_at 清空。
		r2 := tx.Exec(`
			UPDATE api_keys
			   SET expired_at = NULL, updated_at = NOW()
			 WHERE kind = 'hosted' AND expired_at IS NOT NULL AND deleted_at IS NULL`)
		if r2.Error != nil {
			return fmt.Errorf("M66 清空托管密钥有效期失败: %w", r2.Error)
		}

		// ③ 重叠窗口列与索引。列还在时先删索引再删列（顺带也等价）；IF EXISTS 幂等。
		if err := tx.Exec(`DROP INDEX IF EXISTS idx_api_keys_prev_hash`).Error; err != nil {
			return fmt.Errorf("M66 删除 prev 索引失败: %w", err)
		}
		if err := tx.Exec(`
			ALTER TABLE api_keys
				DROP COLUMN IF EXISTS prev_key_hash,
				DROP COLUMN IF EXISTS prev_key_expires_at`).Error; err != nil {
			return fmt.Errorf("M66 删除 prev 列失败: %w", err)
		}

		// ④ 策略 JSON 剔除废弃键。`-` 对不存在的键是 no-op，行不存在时 0 行。
		if tx.Migrator().HasTable(&model.SystemConfig{}) {
			r4 := tx.Exec(`
				UPDATE system_config
				   SET value = value - 'expire_days' - 'rotate_overlap_hours',
				       updated_at = NOW()
				 WHERE key = 'hosted_key'
				   AND (value ? 'expire_days' OR value ? 'rotate_overlap_hours')`)
			if r4.Error != nil {
				return fmt.Errorf("M66 清理 hosted_key 策略 JSON 失败: %w", r4.Error)
			}
		}

		changed = r1.RowsAffected + r2.RowsAffected
		logger.L().Info("M66 托管密钥时限痕迹清理完成",
			zap.Int64("restored_expired_rows", r1.RowsAffected),
			zap.Int64("cleared_expired_at_rows", r2.RowsAffected))
		return nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}
