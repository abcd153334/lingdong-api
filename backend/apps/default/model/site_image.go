package model

import "time"

// SiteImage 是官网单个页面图位的覆盖配置。
//
// slot_key 的合法白名单在官网前端 normalizeSiteImages 收口，后端只校验格式与长度，
// 避免前后端各维护一份图位清单。
type SiteImage struct {
	ID    uint64 `gorm:"primaryKey"`
	AppID uint64 `gorm:"not null"`

	SlotKey string `gorm:"size:64;not null"`
	URL     string `gorm:"size:1024;not null;default:''"`
	Alt     string `gorm:"size:200;not null;default:''"`

	CreatedAt time.Time `gorm:"type:timestamptz"`
	UpdatedAt time.Time `gorm:"type:timestamptz"`
}

func (SiteImage) TableName() string { return "app_default_site_images" }
