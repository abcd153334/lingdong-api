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

// M65：把「出厂模型 × 停用且空密钥的出厂渠道」上的绑定扶正为启用。
//
// 背景：老库的出厂绑定原本全部停用（预置 ≠ 开通），于是"填密钥 → 启渠道 →
// 启模型"在最后一步被 CountUsableBindings=0 拒绝，运营被迫回头再开一遍绑定
// 开关。新语义是"勾选即绑定且启用"，渠道停用本身就是流量闸门，绑定不需要
// 再停一道；本迁移只扶正**确定不会放流**的那批行：
//
//   - 模型属于某个预设组（运营自建模型上的停用绑定可能是刻意的备用线路，不动）；
//   - 渠道属于某个预设组且当前停用、密钥为空（启用且有密钥的认领渠道绝不动）；
//   - 绑定当前停用且未软删。
//
// DataMigration 标记保证只跑一次：运营后来又在出厂渠道上手工停掉的绑定不会被
// 下次启动重新扶正。回滚清单由 RETURNING b.id 打进日志（改行时才有）。
const migrationFactoryBindingEnable = "m65_factory_binding_enable"

// MigrateFactoryBindingEnable 扶正出厂绑定，返回本次改动行数（重复执行恒为 0）。
func MigrateFactoryBindingEnable(gdb *gorm.DB) (int64, error) {
	if !gdb.Migrator().HasTable(&model.DataMigration{}) ||
		!gdb.Migrator().HasTable(&model.ModelBinding{}) ||
		!gdb.Migrator().HasTable(&model.Channel{}) {
		return 0, nil
	}

	var changed int64
	err := gdb.Transaction(func(tx *gorm.DB) error {
		// claim 行与 UPDATE 同事务：多副本只有一个能插入成功（主键冲突即跳过）。
		claim := model.DataMigration{
			Name: migrationFactoryBindingEnable, AppliedAt: time.Now().UTC(),
		}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&claim)
		if res.Error != nil {
			return fmt.Errorf("M65 写入迁移标记失败: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return nil
		}

		// keys 是密文 JSONB：出厂渠道写空数组 []，配过密钥的渠道是密文数组。
		// 同时接受 NULL / 'null' 是为了兼容历史行（读侧本就按空数组处理）。
		var ids []uint64
		err := tx.Raw(`
			UPDATE model_bindings AS b
			   SET enabled = true, updated_at = NOW()
			  FROM models AS m, channels AS c
			 WHERE b.model_id = m.id AND b.channel_id = c.id
			   AND b.deleted_at IS NULL AND c.deleted_at IS NULL
			   AND m.preset_group <> '' AND c.preset_group <> ''
			   AND b.enabled = false
			   AND c.status = ?
			   AND (c.keys IS NULL OR c.keys = '[]'::jsonb OR c.keys = 'null'::jsonb)
			RETURNING b.id`,
			model.ChannelStatusDisabled).Scan(&ids).Error
		if err != nil {
			return fmt.Errorf("M65 扶正出厂绑定失败: %w", err)
		}
		changed = int64(len(ids))

		logger.L().Info("M65 出厂绑定扶正完成",
			zap.Int64("rows", changed),
			zap.Uint64s("binding_ids", ids))
		return nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}
