package model

import "time"

// Media 是官网模块上传的图片/视频对象。
//
// 与核心 icons 表分开：图标上限 512KB 且只收 png/jpeg/webp；
// 官网首屏视频/作品要允许 64MB 与 mp4/webm。
type Media struct {
	ID    string `gorm:"size:26;primaryKey"`
	AppID uint64 `gorm:"not null"`

	Kind string `gorm:"size:16;not null"`
	MIME string `gorm:"size:64;not null"`
	Size int64  `gorm:"not null"`

	SHA256 string `gorm:"size:64;not null"`

	StorageBackend string `gorm:"size:32;not null"`
	StorageBucket  string `gorm:"size:128;not null"`
	StorageKey     string `gorm:"size:512;not null"`

	OriginalName string    `gorm:"size:255;not null;default:''"`
	CreatedBy    uint64    `gorm:"not null;default:0"`
	CreatedAt    time.Time `gorm:"type:timestamptz"`
}

func (Media) TableName() string { return "app_default_media" }

// 媒资种类。进库也进校验分支，不要随意改名。
const (
	MediaKindImage = "image"
	MediaKindVideo = "video"
)
