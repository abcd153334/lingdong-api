package model

import "time"

// SiteGalleryItem 是官网站点的单条作品。
//
// video_url 为空表示图片作品；两者都为空的行不允许落库。
type SiteGalleryItem struct {
	ID    uint64 `gorm:"primaryKey"`
	AppID uint64 `gorm:"not null"`

	VideoURL   string `gorm:"size:1024;not null;default:''"`
	ImageURL   string `gorm:"size:1024;not null;default:''"`
	PosterAuto bool   `gorm:"not null;default:false"`
	Alt        string `gorm:"size:200;not null;default:''"`
	Sort       int    `gorm:"not null;default:0"`

	CreatedAt time.Time `gorm:"type:timestamptz"`
	UpdatedAt time.Time `gorm:"type:timestamptz"`
}

func (SiteGalleryItem) TableName() string { return "app_default_site_gallery_items" }
