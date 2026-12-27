package model

import "time"

// AudioVoice 是平台统一的音色资源（音色设计 / 音色复刻）。
//
// 状态只有一列 status（processing / ready / failed / deleting）：
// 删除中不用软删列表达，上游删除成功后直接硬删行与预览对象。
type AudioVoice struct {
	ID string `gorm:"size:32;primaryKey"`
	// UserID 是归属用户；同一用户的任意 API KEY 都可复用其音色。
	UserID uint64 `gorm:"index;not null"`
	// CreatedKeyID 仅审计用，不参与归属判定。
	CreatedKeyID uint64 `gorm:"index"`
	ModelID      string `gorm:"size:128;index;not null"`
	Type         string `gorm:"size:16;not null"`
	Name         string `gorm:"size:128"`
	Status       string `gorm:"size:16;index;not null"`
	ErrorCode    string `gorm:"size:64"`
	// 上游绑定事实（永不下发）：TTS 使用该音色时据此强制路由亲和。
	ChannelID       uint64 `gorm:"index"`
	AdapterID       string `gorm:"size:128"`
	UpstreamVoiceID string `gorm:"size:256"`
	UpstreamModel   string `gorm:"size:128"`
	Language        string `gorm:"size:32"`
	// 预览音频对象位置（按记录路由，不读当前激活存储配置）。
	PreviewBackend     string `gorm:"size:16;not null;default:''"`
	PreviewBucket      string `gorm:"size:128;not null;default:''"`
	PreviewKey         string `gorm:"size:512"`
	PreviewContentType string `gorm:"size:100"`
	PreviewSize        int64  `gorm:"not null;default:0"`
	// Params 是非敏感创建参数摘要（用于重试/审计，不存音频字节与密钥）。
	Params       JSON       `gorm:"type:jsonb"`
	LastSyncedAt *time.Time `gorm:"type:timestamptz"`
	CreatedAt    time.Time  `gorm:"type:timestamptz"`
	UpdatedAt    time.Time  `gorm:"type:timestamptz"`
}

func (AudioVoice) TableName() string { return "audio_voices" }
