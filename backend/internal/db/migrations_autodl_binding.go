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

// M78：清理 AutoDL 绑定上的旧「上游模型名」。
//
// 旧适配器从不读取 model_bindings.upstream_model（始终按渠道四模式 workflows 路由），
// 历史上该字段可能被填成公开模型 ID 或别名。单工作流上线后，显式填写会被当成
// ComfyUI workflow ID 直接拼进请求路径 —— 旧别名会被误当成工作流。
// 这里一次性清空「有效适配器为 autodl 且值非空且非哨兵 autodl-video」的行：
// 清空后绑定回落为「未显式填写」，仍走旧四模式，与旧行为等价；运营如需单工作流，
// 在管理台重新填写工作流 ID 即可生效。
const migrationAutoDLBindingClear = "m78_autodl_binding_clear"

func MigrateAutoDLBindingClear(gdb *gorm.DB) (int64, error) {
	if !gdb.Migrator().HasTable(&model.DataMigration{}) ||
		!gdb.Migrator().HasTable(&model.ModelBinding{}) ||
		!gdb.Migrator().HasTable(&model.Channel{}) {
		return 0, nil
	}

	var changed int64
	err := gdb.Transaction(func(tx *gorm.DB) error {
		claim := model.DataMigration{
			Name:      migrationAutoDLBindingClear,
			AppliedAt: time.Now().UTC(),
		}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&claim)
		if res.Error != nil {
			return fmt.Errorf("M78 写入迁移标记失败: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return nil
		}

		var ids []uint64
		err := tx.Raw(`
			UPDATE model_bindings AS b
			   SET upstream_model = '', updated_at = NOW()
			  FROM channels AS c
			 WHERE b.channel_id = c.id
			   AND b.deleted_at IS NULL
			   AND COALESCE(NULLIF(b.adapter_id, ''), c.adapter_id) = 'autodl'
			   AND b.upstream_model <> ''
			   AND b.upstream_model <> 'autodl-video'
			RETURNING b.id`).Scan(&ids).Error
		if err != nil {
			return fmt.Errorf("M78 清理 AutoDL 旧绑定上游模型名失败: %w", err)
		}
		changed = int64(len(ids))
		logger.L().Info("M78 AutoDL 旧绑定上游模型名清理完成",
			zap.Int64("rows", changed))
		return nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}
