package model

import "time"

// LlmChatSessionRow 是 Web 顶部 LLM 对话的服务端会话（与桌面本地会话明确不互通）。
//
// `Session` 直接存 `LlmChatSession` JSON（messages/attachments 只存元数据）；
// ActiveMessageID 是多标签并发发送闸：非空表示有进行中的助手消息。
type LlmChatSessionRow struct {
	UserID          uint64     `gorm:"primaryKey"`
	Session         JSON       `gorm:"type:jsonb;not null;default:'{}'"`
	ActiveMessageID string     `gorm:"size:64;not null;default:''"`
	ActiveStartedAt *time.Time `gorm:"type:timestamptz"`
	UpdatedAt       time.Time  `gorm:"type:timestamptz;not null"`
}

func (LlmChatSessionRow) TableName() string { return "llm_chat_sessions" }

// LlmChatAttachment 是顶部对话的附件元数据；字节在 longterm_files。
type LlmChatAttachment struct {
	ID             string    `gorm:"size:32;primaryKey"`
	UserID         uint64    `gorm:"not null;index:idx_llm_chat_attachments_user"`
	Name           string    `gorm:"size:255;not null"`
	Kind           string    `gorm:"size:16;not null"`
	Mime           string    `gorm:"size:128;not null"`
	Size           int64     `gorm:"not null"`
	LongtermFileID string    `gorm:"size:32;not null"`
	CreatedAt      time.Time `gorm:"type:timestamptz;not null"`
	ExpiresAt      time.Time `gorm:"type:timestamptz;not null"`
}

func (LlmChatAttachment) TableName() string { return "llm_chat_attachments" }
