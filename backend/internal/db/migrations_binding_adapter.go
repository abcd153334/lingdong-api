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

// M70：把存量绑定回填为渠道当前适配器。
//
// 绑定级适配器上线后，运行期只认 model_bindings.adapter_id；历史行如果没有值，
// 同一个绑定在不同代码路径会分别回落渠道适配器，看起来一致、实际无法被审计。
// 这里一次性把空值回填成渠道适配器，行为与改造前完全一致。
//
// 判据是 adapter_id = ”（AutoMigrate 新列的默认值），本身幂等；DataMigration
// 标记只用于避免每轮启动都扫全表，并让“跑没跑过”在库里可查。
const migrationBindingAdapter = "m70_binding_adapter"

func MigrateBindingAdapter(gdb *gorm.DB) (int64, error) {
	if !gdb.Migrator().HasTable(&model.DataMigration{}) ||
		!gdb.Migrator().HasTable(&model.ModelBinding{}) ||
		!gdb.Migrator().HasTable(&model.Channel{}) {
		return 0, nil
	}

	var changed int64
	err := gdb.Transaction(func(tx *gorm.DB) error {
		claim := model.DataMigration{
			Name:      migrationBindingAdapter,
			AppliedAt: time.Now().UTC(),
		}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&claim)
		if res.Error != nil {
			return fmt.Errorf("M70 写入迁移标记失败: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return nil
		}

		var ids []uint64
		err := tx.Raw(`
			UPDATE model_bindings AS b
			   SET adapter_id = c.adapter_id, updated_at = NOW()
			  FROM channels AS c
			 WHERE b.channel_id = c.id
			   AND b.deleted_at IS NULL
			   AND b.adapter_id = ''
			   AND c.adapter_id <> ''
			RETURNING b.id`).Scan(&ids).Error
		if err != nil {
			return fmt.Errorf("M70 回填绑定适配器失败: %w", err)
		}
		changed = int64(len(ids))
		logger.L().Info("M70 绑定适配器回填完成",
			zap.Int64("rows", changed))
		return nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}
