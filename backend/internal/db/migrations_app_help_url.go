package db

import (
	"fmt"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// M71：应用品牌「官网 / 支持链接」改名「帮助文档链接」，列 support_url → help_url。
//
// AutoMigrate 只会新建 help_url 列，旧列 support_url 里的运营配置不会自动搬过去；
// 这条迁移负责先把旧值回填到新列（仅新列为空时），再删除旧列，避免两列并存形成第二真相源。
const MigrationNameAppHelpURL = "m71_app_help_url"

type AppHelpURLReport struct {
	Skipped       bool
	DryRun        bool
	Copied        int64
	DroppedColumn bool
}

// MigrateAppHelpURL 执行 m71（幂等）。失败阻断启动：缺帮助文档链接不会报错，
// 但品牌页保存/公开接口读取会静默为空，属于运营不可接受的静默丢配置。
func MigrateAppHelpURL(gdb *gorm.DB, dryRun bool) (AppHelpURLReport, error) {
	rep := AppHelpURLReport{DryRun: dryRun}
	if !dryRun {
		var n int64
		if err := gdb.Model(&model.DataMigration{}).
			Where("name = ?", MigrationNameAppHelpURL).Count(&n).Error; err != nil {
			return rep, fmt.Errorf("db: 查询帮助文档链接迁移标记失败: %w", err)
		}
		if n > 0 {
			rep.Skipped = true
			return rep, nil
		}
	}

	hasOld, err := columnExists(gdb, "apps", "support_url")
	if err != nil {
		return rep, err
	}
	hasNew, err := columnExists(gdb, "apps", "help_url")
	if err != nil {
		return rep, err
	}
	if hasOld && !hasNew {
		return rep, fmt.Errorf("db: apps.help_url 列不存在，无法迁移 support_url")
	}
	if hasOld {
		if err := gdb.Raw(
			`SELECT count(*) FROM apps WHERE help_url = '' AND support_url <> ''`,
		).Scan(&rep.Copied).Error; err != nil {
			return rep, fmt.Errorf("db: 统计帮助文档链接待迁移行失败: %w", err)
		}
	}
	if dryRun {
		return rep, nil
	}

	return rep, gdb.Transaction(func(tx *gorm.DB) error {
		if hasOld {
			res := tx.Exec(
				`UPDATE apps SET help_url = support_url WHERE help_url = '' AND support_url <> ''`,
			)
			if res.Error != nil {
				return fmt.Errorf("db: 回填 apps.help_url 失败: %w", res.Error)
			}
			rep.Copied = res.RowsAffected
			if err := tx.Exec(`ALTER TABLE apps DROP COLUMN IF EXISTS support_url`).Error; err != nil {
				return fmt.Errorf("db: 删除 apps.support_url 失败: %w", err)
			}
			rep.DroppedColumn = true
		}
		if err := tx.Create(&model.DataMigration{
			Name: MigrationNameAppHelpURL, AppliedAt: time.Now(),
		}).Error; err != nil {
			return fmt.Errorf("db: 写入帮助文档链接迁移标记失败: %w", err)
		}
		return nil
	})
}

func LogAppHelpURL(rep AppHelpURLReport) {
	if rep.Skipped {
		return
	}
	if rep.DryRun {
		logger.L().Info("帮助文档链接迁移（dry-run，未写库）",
			zap.Int64("copied", rep.Copied))
		return
	}
	logger.L().Info("帮助文档链接迁移完成",
		zap.Int64("copied", rep.Copied),
		zap.Bool("dropped_old_column", rep.DroppedColumn))
}
