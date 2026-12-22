package worker

import (
	"context"
	"sync/atomic"
	"time"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

const llmChatAttachmentCleanupInterval = time.Hour

// LlmChatAttachmentCleanupJob 回收顶部 LLM 对话附件残留元数据行：
// 已到期，或关联的长期文件行已被到期清理删除。字节由 LongTermPurgeJob 负责。
type LlmChatAttachmentCleanupJob struct{ last atomic.Int64 }

func NewLlmChatAttachmentCleanupJob() *LlmChatAttachmentCleanupJob {
	return &LlmChatAttachmentCleanupJob{}
}
func (*LlmChatAttachmentCleanupJob) Name() string { return "llm_chat_attachment_cleanup" }
func (*LlmChatAttachmentCleanupJob) Interval() time.Duration {
	return llmChatAttachmentCleanupInterval
}
func (j *LlmChatAttachmentCleanupJob) LastCount() int { return int(j.last.Load()) }

func (j *LlmChatAttachmentCleanupJob) Run(ctx context.Context) error {
	if db.DB == nil {
		return nil
	}
	now := time.Now()
	var total int64
	res := db.DB.WithContext(ctx).Where("expires_at <= ?", now).Delete(&model.LlmChatAttachment{})
	if res.Error != nil {
		return res.Error
	}
	total += res.RowsAffected
	res = db.DB.WithContext(ctx).
		Where("NOT EXISTS (SELECT 1 FROM longterm_files lt WHERE lt.id = llm_chat_attachments.longterm_file_id)").
		Delete(&model.LlmChatAttachment{})
	if res.Error != nil {
		return res.Error
	}
	total += res.RowsAffected
	j.last.Store(total)
	return nil
}
