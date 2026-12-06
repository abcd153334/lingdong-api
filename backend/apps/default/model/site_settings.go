package model

import "time"

// SiteSettings 是默认应用（官网）的单值配置。
//
// 列表型配置不放在这里：作品、教程、导航、图位各有独立子表，
// 避免把可逐条校验/排序的数据塞进 JSON 文本。
type SiteSettings struct {
	ID    uint64 `gorm:"primaryKey"`
	AppID uint64 `gorm:"not null"`

	Enabled bool `gorm:"not null;default:false"`

	// 媒体字段只存三种值：空串 / http(s) 外链 / asset:<ulid>。
	// 由 service 层统一归一与校验。
	FaviconURL         string `gorm:"size:1024;not null;default:''"`
	HeroVideoURL       string `gorm:"size:1024;not null;default:''"`
	HeroVideoPosterURL string `gorm:"size:1024;not null;default:''"`
	HeroImageURL       string `gorm:"size:1024;not null;default:''"`
	HeroPreviewURL     string `gorm:"size:1024;not null;default:''"`
	DemoVideoURL       string `gorm:"size:1024;not null;default:''"`
	DemoVideoPosterURL string `gorm:"size:1024;not null;default:''"`

	DownloadWindowsURL string `gorm:"size:1024;not null;default:''"`
	DownloadMacURL     string `gorm:"size:1024;not null;default:''"`

	SEOTitle       string `gorm:"size:80;not null;default:''"`
	SEODescription string `gorm:"size:200;not null;default:''"`
	OGImageURL     string `gorm:"size:1024;not null;default:''"`

	ContactQQGroup   string `gorm:"size:32;not null;default:''"`
	ContactQQSupport string `gorm:"size:32;not null;default:''"`
	ContactQRURL     string `gorm:"size:1024;not null;default:''"`

	ICPNumber    string `gorm:"size:64;not null;default:''"`
	PoliceNumber string `gorm:"size:64;not null;default:''"`

	CreatedAt time.Time `gorm:"type:timestamptz"`
	UpdatedAt time.Time `gorm:"type:timestamptz"`
}

func (SiteSettings) TableName() string { return "app_default_site_settings" }
