package model

import (
	"time"

	"gorm.io/gorm"
)

// AppAd 是应用级首页广告配置：按 app_id 隔离，供桌面端与 Web 端首页按平台筛选展示。
//
// 与 AppNotice 分开：公告是文本通知，广告是带图片/链接/打开方式/平台的运营位。
// 删除是物理删除（service/app.DeleteAd 使用 Unscoped），无回收站、无时间窗。
// 保留 DeletedAt 仅用于兼容线上已有可空列并过滤旧版本可能留下的软删行。
type AppAd struct {
	ID    uint64 `gorm:"primaryKey"`
	AppID uint64 `gorm:"not null"`
	// Slot 见 AppAdSlot*；决定展示位置。
	Slot string `gorm:"size:32;not null"`
	// Title 是管理名称，同时作为图片 alt。
	Title string `gorm:"size:100;not null"`
	// ImageIcon 是 icons 表的 upload:<ulid> 令牌（purpose=ad_banner）。
	ImageIcon string `gorm:"size:64;not null"`
	// ImageWidth/ImageHeight 为图片自然像素；允许同时为 0（未知）。
	ImageWidth  int `gorm:"not null;default:0"`
	ImageHeight int `gorm:"not null;default:0"`
	// LinkType 见 AppAdLinkType*；LinkURL 为外链 http(s) 或内链白名单路径。
	LinkType string `gorm:"size:16;not null;default:'none'"`
	LinkURL  string `gorm:"size:1024;not null;default:''"`
	// OpenMode 见 AppAdOpenMode*。
	OpenMode string `gorm:"size:16;not null;default:'new'"`
	// Platforms 见 AppAdPlatform*。
	Platforms string `gorm:"size:16;not null;default:'all'"`
	// SortOrder 越小越靠前，同值按 id ASC。
	SortOrder int `gorm:"not null;default:0"`
	// Enabled 为上下架开关；带 default:true 时新建必须用 map 显式写 enabled（同 AppNotice）。
	Enabled   bool      `gorm:"not null;default:true"`
	CreatedAt time.Time `gorm:"type:timestamptz"`
	UpdatedAt time.Time `gorm:"type:timestamptz"`
	// 历史兼容列（旧版本软删用）；业务删除一律物理删除，禁止新增恢复接口。
	DeletedAt gorm.DeletedAt `gorm:"index;type:timestamptz"`
}

func (AppAd) TableName() string { return "app_ads" }

const (
	AppAdSlotTopBanner    = "home_top_banner"
	AppAdSlotCreateCards  = "home_create_cards"
	AppAdLinkTypeNone     = "none"
	AppAdLinkTypeExternal = "external"
	AppAdLinkTypeInternal = "internal"
	AppAdOpenModeNew      = "new"
	AppAdOpenModeSame     = "same"
	AppAdPlatformAll      = "all"
	AppAdPlatformWeb      = "web"
	AppAdPlatformDesktop  = "desktop"
)

var AppAdSlots = map[string]bool{
	AppAdSlotTopBanner:   true,
	AppAdSlotCreateCards: true,
}

var AppAdLinkTypes = map[string]bool{
	AppAdLinkTypeNone:     true,
	AppAdLinkTypeExternal: true,
	AppAdLinkTypeInternal: true,
}

var AppAdOpenModes = map[string]bool{
	AppAdOpenModeNew:  true,
	AppAdOpenModeSame: true,
}

var AppAdPlatforms = map[string]bool{
	AppAdPlatformAll:     true,
	AppAdPlatformWeb:     true,
	AppAdPlatformDesktop: true,
}
