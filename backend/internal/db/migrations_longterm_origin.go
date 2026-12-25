package db

import (
	"fmt"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// M72：按 owner 表回填 longterm_files.origin（只追加列，不改归属关系）。
//
// AutoMigrate 会为历史行写入默认值 openapi；素材库与顶部对话的长期文件需要
// 归到各自来源，否则用量分组、孤儿回收与删除守卫会把它们当成可直删的开放接口文件。
const MigrationNameLongTermOrigin = "m72_longterm_origin"

type LongTermOriginReport struct {
	Skipped      bool
	DryRun       bool
	MediaLibrary int64
	ChatAttach   int64
}

// MigrateLongTermOrigin 执行 M72（幂等）。失败阻断启动：来源分类错误会导致
// 用量统计与孤儿判定长期偏差，且不会产生任何报错，属于不可接受的静默错误。
func MigrateLongTermOrigin(gdb *gorm.DB, dryRun bool) (LongTermOriginReport, error) {
	rep := LongTermOriginReport{DryRun: dryRun}
	if !dryRun {
		var n int64
		if err := gdb.Model(&model.DataMigration{}).
			Where("name = ?", MigrationNameLongTermOrigin).Count(&n).Error; err != nil {
			return rep, fmt.Errorf("db: 查询长期存储来源迁移标记失败: %w", err)
		}
		if n > 0 {
			rep.Skipped = true
			return rep, nil
		}
	}
	if !gdb.Migrator().HasTable("longterm_files") ||
		!gdb.Migrator().HasTable("canvas_media_items") ||
		!gdb.Migrator().HasTable("llm_chat_attachments") {
		return rep, nil
	}

	countSQL := func(ownerTable string) string {
		return fmt.Sprintf(`SELECT count(*) FROM longterm_files f
			JOIN %s o ON o.longterm_file_id = f.id
			WHERE f.origin = 'openapi'`, ownerTable)
	}
	if err := gdb.Raw(countSQL("canvas_media_items")).Scan(&rep.MediaLibrary).Error; err != nil {
		return rep, fmt.Errorf("db: 统计素材库长期文件失败: %w", err)
	}
	if err := gdb.Raw(countSQL("llm_chat_attachments")).Scan(&rep.ChatAttach).Error; err != nil {
		return rep, fmt.Errorf("db: 统计对话附件长期文件失败: %w", err)
	}
	if dryRun {
		return rep, nil
	}

	err := gdb.Transaction(func(tx *gorm.DB) error {
		res := tx.Exec(`UPDATE longterm_files f SET origin = 'media_library'
			FROM canvas_media_items i
			WHERE i.longterm_file_id = f.id AND f.origin = 'openapi'`)
		if res.Error != nil {
			return fmt.Errorf("db: 回填素材库长期文件来源失败: %w", res.Error)
		}
		rep.MediaLibrary = res.RowsAffected

		res = tx.Exec(`UPDATE longterm_files f SET origin = 'chat_attachment'
			FROM llm_chat_attachments a
			WHERE a.longterm_file_id = f.id AND f.origin = 'openapi'`)
		if res.Error != nil {
			return fmt.Errorf("db: 回填对话附件长期文件来源失败: %w", res.Error)
		}
		rep.ChatAttach = res.RowsAffected
		if err := tx.Create(&model.DataMigration{
			Name: MigrationNameLongTermOrigin, AppliedAt: time.Now(),
		}).Error; err != nil {
			return fmt.Errorf("db: 写入长期存储来源迁移标记失败: %w", err)
		}
		return nil
	})
	return rep, err
}

func LogLongTermOrigin(rep LongTermOriginReport) {
	if rep.Skipped {
		return
	}
	if rep.DryRun {
		logger.L().Info("长期存储来源回填（dry-run，未写库）",
			zap.Int64("media_library", rep.MediaLibrary), zap.Int64("chat_attachment", rep.ChatAttach))
		return
	}
	logger.L().Info("长期存储来源回填完成",
		zap.Int64("media_library", rep.MediaLibrary), zap.Int64("chat_attachment", rep.ChatAttach))
}
