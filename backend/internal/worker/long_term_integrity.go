package worker

import (
	"context"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

const (
	// longTermIntegrityInterval 与长期存储到期清理同节拍：先清理到期行，再对账归属。
	longTermIntegrityInterval = time.Hour
	// longTermIntegrityBatch 是单轮登记上限，避免长事务与存储请求尖峰。
	longTermIntegrityBatch = 500
	// longTermOrphanGrace 是「先传长期文件、后建 owner 行」窗口的宽限期。
	// 未过宽限期的文件无 owner 属正常中间态，不能登记清理，否则会误删正在上传的文件。
	longTermOrphanGrace = time.Hour
)

// LongTermIntegrityJob 对账长期文件与业务 owner 表的双向一致性。
//
// 覆盖三类残留（合并原 CanvasMediaOrphanJob 与 LlmChatAttachmentCleanupJob 的清理）：
//  1. 到期对话附件元数据行；
//  2. owner 行还在、长期文件已不存在（空壳行）；
//  3. 长期文件无 owner（上传/落库失败留下的孤儿）→ 登记待清理队列，
//     由 CanvasMediaPendingDeleteJob 真删对象与行；宽限期 1h 防止误删在途上传。
type LongTermIntegrityJob struct{ last atomic.Int64 }

// NewLongTermIntegrityJob 构造长期文件归属完整性对账任务。
func NewLongTermIntegrityJob() *LongTermIntegrityJob { return &LongTermIntegrityJob{} }

func (*LongTermIntegrityJob) Name() string { return "long_term_integrity" }

func (*LongTermIntegrityJob) Interval() time.Duration { return longTermIntegrityInterval }

func (j *LongTermIntegrityJob) LastCount() int { return int(j.last.Load()) }

func (j *LongTermIntegrityJob) Run(ctx context.Context) error {
	gdb := db.DB
	if gdb == nil {
		return nil
	}
	now := time.Now().UTC()
	var total int64

	// 1. 到期的对话附件元数据行（字节由 LongTermPurgeJob 清理）。
	res := gdb.WithContext(ctx).Where("expires_at <= ?", now).Delete(&model.LlmChatAttachment{})
	if res.Error != nil {
		return res.Error
	}
	total += res.RowsAffected

	// 2. owner 无文件：素材行 / 对话附件行。
	res = gdb.WithContext(ctx).
		Where("NOT EXISTS (SELECT 1 FROM longterm_files f WHERE f.id = canvas_media_items.longterm_file_id)").
		Delete(&model.CanvasMediaItem{})
	if res.Error != nil {
		return res.Error
	}
	total += res.RowsAffected
	res = gdb.WithContext(ctx).
		Where("NOT EXISTS (SELECT 1 FROM longterm_files f WHERE f.id = llm_chat_attachments.longterm_file_id)").
		Delete(&model.LlmChatAttachment{})
	if res.Error != nil {
		return res.Error
	}
	total += res.RowsAffected

	// 3. 文件无 owner：宽限期外仍无 owner 的素材库/对话附件长期文件登记待清理。
	res = gdb.WithContext(ctx).Exec(`INSERT INTO canvas_media_pending_deletes
		(longterm_file_id, user_id, created_at, attempts, last_error)
		SELECT f.id, f.user_id, now(), 0, ''
		FROM longterm_files f
		WHERE f.origin IN (?, ?)
		  AND f.created_at < ?
		  AND NOT EXISTS (SELECT 1 FROM canvas_media_items i WHERE i.longterm_file_id = f.id)
		  AND NOT EXISTS (SELECT 1 FROM llm_chat_attachments a WHERE a.longterm_file_id = f.id)
		ORDER BY f.created_at ASC
		LIMIT ?
		ON CONFLICT (longterm_file_id) DO NOTHING`,
		model.LongTermOriginMediaLibrary, model.LongTermOriginChatAttachment,
		now.Add(-longTermOrphanGrace), longTermIntegrityBatch)
	if res.Error != nil {
		return res.Error
	}
	total += res.RowsAffected

	j.last.Store(total)
	if total > 0 {
		logger.L().Info("长期文件完整性对账完成", zap.Int64("rows", total))
	}
	return nil
}
