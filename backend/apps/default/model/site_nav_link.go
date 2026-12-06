package model

import "time"

// SiteNavLink 是官网顶部自定义外链。
type SiteNavLink struct {
	ID    uint64 `gorm:"primaryKey"`
	AppID uint64 `gorm:"not null"`

	Label string `gorm:"size:10;not null"`
	Href  string `gorm:"size:1024;not null"`
	Sort  int    `gorm:"not null;default:0"`

	CreatedAt time.Time `gorm:"type:timestamptz"`
	UpdatedAt time.Time `gorm:"type:timestamptz"`
}

func (SiteNavLink) TableName() string { return "app_default_site_nav_links" }
