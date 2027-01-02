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

// M79：素材库 / 对话附件长期存储永久化（方案 A）。
//
// 背景：素材库与对话附件的长期文件原来按用户分组 retention_days 固化 expires_at，
// 到期后列表隐藏、内容 410、LongTermPurgeJob 物理删除；这两类文件属于用户长期存储，
// 必须永久可读。方案：只把「当前仍未到期」的这两类长期文件改为永久哨兵
// （model.PermanentExpiresAt），并删除 llm_chat_attachments.expires_at 镜像列
// （有效期唯一真相是 longterm_files.expires_at）。
//
// 三条边界：
//   - 只迁移 expires_at > now() 的活跃行；已过期存量不恢复（对象可能已物理清理），
//     继续由既有过滤与 LongTermPurgeJob 回收；
//   - 除 origin 命中 media_library/chat_attachment 外，owner 表（canvas_media_items /
//     llm_chat_attachments）仍引用且活跃的行同样纳入（覆盖 M72 之前 origin 归类异常）；
//   - 迁移与代码同版本发布：删列后旧二进制无法读写该表，需全部实例更新后重启；
//     失败整事务回滚且不写 marker，下次启动重试（条件幂等）。
const MigrationNameMediaLongtermPermanent = "m79_media_longterm_permanent"

type MediaLongtermPermanentReport struct {
	Skipped                  bool
	DryRun                   bool
	LongTermRows             int64 // 本次永久化的活跃长期文件行数
	ExpiredLeft              int64 // 仍有已过期存量（不恢复，留给清理任务）
	ChatAttachmentColDropped bool
}

func MigrateMediaLongtermPermanent(gdb *gorm.DB, dryRun bool) (MediaLongtermPermanentReport, error) {
	rep := MediaLongtermPermanentReport{DryRun: dryRun}
	if !dryRun {
		var n int64
		if err := gdb.Model(&model.DataMigration{}).
			Where("name = ?", MigrationNameMediaLongtermPermanent).Count(&n).Error; err != nil {
			return rep, fmt.Errorf("db: 查询长期存储永久化迁移标记失败: %w", err)
		}
		if n > 0 {
			rep.Skipped = true
			return rep, nil
		}
	}
	if !gdb.Migrator().HasTable(&model.LongTermFile{}) {
		// 测试用的子集 schema 可能没有长期文件表；主程序 AutoMigrate 后必然存在。
		rep.Skipped = true
		return rep, nil
	}
	hasItems := gdb.Migrator().HasTable(&model.CanvasMediaItem{})
	hasAtts := gdb.Migrator().HasTable(&model.LlmChatAttachment{})
	hasAttExpCol := false
	if hasAtts {
		ok, err := columnExists(gdb, "llm_chat_attachments", "expires_at")
		if err != nil {
			return rep, err
		}
		hasAttExpCol = ok
	}

	now := time.Now().UTC()
	sentinel := model.PermanentExpiresAt()
	where := "f.expires_at > ? AND f.expires_at < ? AND (f.origin IN (?, ?)"
	args := []any{now, sentinel, model.LongTermOriginMediaLibrary, model.LongTermOriginChatAttachment}
	if hasItems {
		where += " OR EXISTS (SELECT 1 FROM canvas_media_items i WHERE i.longterm_file_id = f.id)"
	}
	if hasAtts {
		where += " OR EXISTS (SELECT 1 FROM llm_chat_attachments a WHERE a.longterm_file_id = f.id)"
	}
	where += ")"

	var candidates int64
	if err := gdb.Raw("SELECT count(*) FROM longterm_files f WHERE "+where, args...).Scan(&candidates).Error; err != nil {
		return rep, fmt.Errorf("db: 统计待永久化长期文件失败: %w", err)
	}
	var expiredLeft int64
	if err := gdb.Raw(
		"SELECT count(*) FROM longterm_files f WHERE f.origin IN (?, ?) AND f.expires_at <= ?",
		model.LongTermOriginMediaLibrary, model.LongTermOriginChatAttachment, now,
	).Scan(&expiredLeft).Error; err != nil {
		return rep, fmt.Errorf("db: 统计已过期长期文件失败: %w", err)
	}
	rep.ExpiredLeft = expiredLeft
	if dryRun {
		rep.LongTermRows = candidates
		rep.ChatAttachmentColDropped = hasAttExpCol
		return rep, nil
	}

	err := gdb.Transaction(func(tx *gorm.DB) error {
		upArgs := append([]any{sentinel}, args...)
		res := tx.Exec("UPDATE longterm_files f SET expires_at = ? WHERE "+where, upArgs...)
		if res.Error != nil {
			return fmt.Errorf("db: 永久化长期文件失败: %w", res.Error)
		}
		rep.LongTermRows = res.RowsAffected
		if hasAttExpCol {
			if err := tx.Exec(`ALTER TABLE llm_chat_attachments DROP COLUMN IF EXISTS expires_at`).Error; err != nil {
				return fmt.Errorf("db: 删除 llm_chat_attachments.expires_at 失败: %w", err)
			}
			rep.ChatAttachmentColDropped = true
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&model.DataMigration{
			Name: MigrationNameMediaLongtermPermanent, AppliedAt: time.Now(),
		}).Error; err != nil {
			return fmt.Errorf("db: 写入长期存储永久化迁移标记失败: %w", err)
		}
		return nil
	})
	if err != nil {
		return rep, err
	}
	return rep, nil
}

// LogMediaLongtermPermanent 记录本次迁移结果。
func LogMediaLongtermPermanent(rep MediaLongtermPermanentReport) {
	if rep.Skipped && !rep.DryRun {
		return
	}
	logger.L().Info("长期存储永久化迁移完成",
		zap.Bool("dry_run", rep.DryRun),
		zap.Int64("longterm_rows", rep.LongTermRows),
		zap.Int64("expired_left", rep.ExpiredLeft),
		zap.Bool("chat_attachment_column_dropped", rep.ChatAttachmentColDropped))
}
