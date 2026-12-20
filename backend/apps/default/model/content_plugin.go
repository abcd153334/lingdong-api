package model

import "time"

// 插件版本状态。组状态由版本派生，不落库。
const (
	ContentPluginStatusDraft     = 1
	ContentPluginStatusPublished = 2
	ContentPluginStatusWithdrawn = 3
)

// 插件类型，与桌面统一插件契约的 PluginKind 对齐。
const (
	ContentKindSkill = "skill"
	ContentKindAgent = "agent"
	ContentKindNode  = "node"
	ContentKindTool  = "tool"
)

// 插件平台。
const (
	PlatformAll    = "all"
	PlatformWin32  = "win32"
	PlatformDarwin = "darwin"
	PlatformLinux  = "linux"
)

// ContentPlugin 是插件组（身份 + 组级元数据 + 图标外键）。
//
// 身份（kind/slug）来自包内根清单，创建后不可改；名称/描述/作者/图标可编辑。
// 版本、状态、包体信息都在 ContentPluginVersion 与 app_default_media，不在此表。
type ContentPlugin struct {
	ID          string    `gorm:"size:26;primaryKey"`
	AppID       uint64    `gorm:"not null"`
	Kind        string    `gorm:"size:16;not null"`
	Slug        string    `gorm:"size:64;not null"`
	DisplayName string    `gorm:"size:80;not null"`
	Description string    `gorm:"type:text;not null;default:''"`
	Author      string    `gorm:"size:64;not null;default:''"`
	IconMediaID string    `gorm:"column:icon_media_id;size:26;not null;default:''"`
	CreatedBy   uint64    `gorm:"not null;default:0"`
	CreatedAt   time.Time `gorm:"type:timestamptz"`
	UpdatedAt   time.Time `gorm:"type:timestamptz"`
}

func (ContentPlugin) TableName() string { return "app_default_content_plugins" }

// ContentPluginVersion 是插件的一个版本；包体大小/摘要/文件名只在 app_default_media。
type ContentPluginVersion struct {
	ID          string     `gorm:"size:26;primaryKey"`
	PackageID   string     `gorm:"column:package_id;size:26;not null"`
	Version     string     `gorm:"size:32;not null"`
	Platform    string     `gorm:"size:16;not null;default:'all'"`
	MediaID     string     `gorm:"column:media_id;size:26;not null"`
	Status      int        `gorm:"not null;default:1"`
	PublishedAt *time.Time `gorm:"type:timestamptz"`
	CreatedBy   uint64     `gorm:"not null;default:0"`
	CreatedAt   time.Time  `gorm:"type:timestamptz"`
	UpdatedAt   time.Time  `gorm:"type:timestamptz"`
}

func (ContentPluginVersion) TableName() string { return "app_default_content_plugin_versions" }
