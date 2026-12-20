package model

import "time"

// CanvasPluginInstall 是「某个用户装了哪个版本插件」的安装记录。
//
// 只由服务端安装接口写入，客户端只读；包体分发与引用计数由后续阶段承担。
// 卸载 = 删行；包体 GC 按 sha256 引用计数判定（不在这张表里存包体）。
type CanvasPluginInstall struct {
	ID     uint64 `gorm:"primaryKey"`
	UserID uint64 `gorm:"not null"`
	// AppID 与 user_data 保持同一隔离维度，当前固定 0。
	AppID uint64 `gorm:"not null;default:0"`
	// PluginKey 是插件标识（`<kind>:<id>`），同一用户同一插件只有一条安装记录。
	PluginKey string `gorm:"size:64;not null"`
	// VersionID 是市场版本号；上传包为空串（元数据落在下面几列）。
	VersionID string `gorm:"size:64;not null"`
	// Sha256 是包体摘要，用于引用计数与完整性校验（十六进制小写）。
	Sha256 string `gorm:"size:64;not null"`
	// EntryRel 是包内清单相对路径（node/tool=入口脚本、skill=SKILL.md、agent=AGENT.md）。
	EntryRel string `gorm:"size:255;not null;default:''"`
	// 以下元数据只对“用户上传包”写入；市场包由 content_plugin 联表提供。
	DisplayName string `gorm:"size:200;not null;default:''"`
	Description string `gorm:"size:2000;not null;default:''"`
	Author      string `gorm:"size:120;not null;default:''"`
	Version     string `gorm:"size:32;not null;default:''"`
	// IconURL 是市场目录图标或上传时选择的图标；空串表示无图标。
	IconURL string `gorm:"size:512;not null;default:''"`
	// NodeName 是节点插件声明的节点名（冲突校验用；非 node 为空）。
	NodeName string `gorm:"size:128;not null;default:''"`
	// ToolNames 是工具插件声明的工具名（逗号分隔；非 tool 为空）。
	ToolNames string    `gorm:"size:512;not null;default:''"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (CanvasPluginInstall) TableName() string { return "canvas_plugin_installs" }
