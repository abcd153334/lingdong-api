package db

import (
	"fmt"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/pkg/logger"
)

// legacyCanvasTables 是已下线、待物理清理的旧画布表（新代码不再读写）。
var legacyCanvasTables = []string{
	"canvas_jobs",
	"canvas_job_messages",
	"canvas_job_calls",
	"canvas_media_tasks",
	"canvas_queue_state",
	"canvas_workspace_files",
	"processed_outbox",
}

// legacyCanvasProjectColumns 是 canvas_projects 上已下线的旧列。
var legacyCanvasProjectColumns = []string{
	"user_id",
	"collab_migrated_at",
}

// MigrateCanvasCollabLegacyDrop 清理已下线的旧画布表与旧列（幂等）。
//
// 当前是全新 v2 数据模型：不再读取任何旧表/旧列，仅保留一次性清理避免旧库残留。
func MigrateCanvasCollabLegacyDrop(gdb *gorm.DB) error {
	dropped := make([]string, 0, len(legacyCanvasTables))
	for _, table := range legacyCanvasTables {
		if !gdb.Migrator().HasTable(table) {
			continue
		}
		if err := gdb.Exec(fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE", table)).Error; err != nil {
			return fmt.Errorf("db: 删除旧画布表 %s 失败: %w", table, err)
		}
		dropped = append(dropped, table)
	}
	if gdb.Migrator().HasTable("canvas_projects") {
		for _, column := range legacyCanvasProjectColumns {
			if !gdb.Migrator().HasColumn("canvas_projects", column) {
				continue
			}
			if err := gdb.Exec(fmt.Sprintf("ALTER TABLE canvas_projects DROP COLUMN IF EXISTS %s CASCADE", column)).Error; err != nil {
				return fmt.Errorf("db: 删除旧画布列 %s 失败: %w", column, err)
			}
			dropped = append(dropped, "canvas_projects."+column)
		}
	}
	if len(dropped) > 0 {
		logger.L().Info("旧画布表/列已清理",
			zap.Strings("dropped", dropped), zap.String("at", time.Now().Format(time.RFC3339)))
	}
	return nil
}
