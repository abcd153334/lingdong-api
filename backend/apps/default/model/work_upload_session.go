package model

import "time"

// WorkUploadSession 是作品资产分片上传会话（桌面端大文件上传断点续传）。
// 会话只在活动发布期间有效：草稿删除或过期后分片对象与行一并清理。
type WorkUploadSession struct {
	ID        string    `gorm:"primaryKey;size:26"`
	AppID     uint64    `gorm:"not null;index"`
	UserID    uint64    `gorm:"not null;index"`
	WorkID    string    `gorm:"size:26;not null;index"`
	Kind      string    `gorm:"size:16;not null"`
	Ext       string    `gorm:"size:16;not null"`
	Filename  string    `gorm:"size:255;not null"`
	SizeBytes int64     `gorm:"not null"`
	SHA256    string    `gorm:"size:64;not null"`
	ChunkSize int64     `gorm:"not null"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
	ExpiresAt time.Time `gorm:"type:timestamptz;not null;index"`
}

func (WorkUploadSession) TableName() string { return "work_upload_sessions" }

// WorkUploadChunk 是上传会话中已写入的分片记录（片内容存对象存储 works-upload/<session>/<index>）。
type WorkUploadChunk struct {
	SessionID      string    `gorm:"primaryKey;size:26"`
	Index          int       `gorm:"primaryKey;column:chunk_index;autoIncrement:false"`
	SizeBytes      int64     `gorm:"not null"`
	SHA256         string    `gorm:"size:64;not null"`
	StorageBackend string    `gorm:"size:32;not null"`
	StorageBucket  string    `gorm:"size:128;not null"`
	CreatedAt      time.Time `gorm:"type:timestamptz;not null"`
}

func (WorkUploadChunk) TableName() string { return "work_upload_chunks" }
