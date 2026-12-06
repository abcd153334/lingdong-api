package model

import "time"

// SiteTutorial 是官网教程条目。
//
// kind 只允许 link / video；旧服务的 kind=doc 在迁移时归一为 link。
type SiteTutorial struct {
	ID    uint64 `gorm:"primaryKey"`
	AppID uint64 `gorm:"not null"`

	Title     string `gorm:"size:80;not null"`
	Kind      string `gorm:"size:16;not null"`
	URL       string `gorm:"size:1024;not null"`
	PosterURL string `gorm:"size:1024;not null;default:''"`
	Sort      int    `gorm:"not null;default:0"`

	CreatedAt time.Time `gorm:"type:timestamptz"`
	UpdatedAt time.Time `gorm:"type:timestamptz"`
}

func (SiteTutorial) TableName() string { return "app_default_site_tutorials" }
