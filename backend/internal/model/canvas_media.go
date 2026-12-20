package model

import "time"

// 素材库两张表（`canvas_media_*`）：用户级通用媒体素材的分组 / 素材（标签能力已整体移除）。
//
// 与既有三套「资产/素材」刻意隔离，命名不共用：
//   - 项目内叙事资产（library）、全局叙事资产（globalAssetLibrary）走各自链路；
//   - 画布项目素材是 `workspace_paths` + `blobs`，项目级。
//
// 三条不可违反的约定：
//   - **不存 `source` 列**：云端记录恒为云端，本机素材不在服务端；来源只存在于前端契约；
//   - **不存 `mime` / `size_bytes` / `expires_at`**：一律 join `longterm_files`，
//     存一份就是第二真相源（对象被压缩/到期后这里还是旧值）；
//   - `longterm_file_id` 唯一：素材库 ↔ 画布项目一律**复制对象**，禁止共享 key。

// CanvasMediaGroup 是素材分组（单层、可排序）。
type CanvasMediaGroup struct {
	// ID 是 26 位 ULID（与 longterm_files 同风格，按时间有序）。
	ID string `gorm:"size:26;primaryKey"`
	// UserID 是所有者。所有读写都必须按 user_id 收口（越权防线）。
	UserID uint64 `gorm:"not null"`
	Name   string `gorm:"size:120;not null"`
	// SortOrder 是左栏展示顺序（同一用户内递增）。
	SortOrder int       `gorm:"not null;default:0"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
	UpdatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (CanvasMediaGroup) TableName() string { return "canvas_media_groups" }

// CanvasMediaItem 是一条素材记录（字节在长期存储里，这里只存归属与展示元数据）。
type CanvasMediaItem struct {
	ID     string `gorm:"size:26;primaryKey"`
	UserID uint64 `gorm:"not null"`
	// GroupID 为空表示未分组；删除分组时素材的 group_id 置 NULL（不删素材）。
	GroupID *string `gorm:"size:26"`
	// Type 是上传时按 uploadcfg.TypeOf(ext) 一次性分类的结果（text 归入 other）。
	Type string `gorm:"size:16;not null"`
	// Name 是用户可改的显示名，与对象 key 无关。
	Name string `gorm:"size:255;not null"`
	// LongTermFileID 指向 longterm_files.id，不设外键（长期文件可被独立清理，
	// 清理后素材行由级联任务回收）。唯一索引在 db/indexes.go 单点声明。
	// 列名必须显式声明：默认命名策略会推导出 long_term_file_id。
	LongTermFileID string `gorm:"column:longterm_file_id;size:26;not null"`
	// Origin 记录来源（upload / canvas / global-asset），仅用于展示与审计。
	Origin    string    `gorm:"size:32;not null"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
	UpdatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (CanvasMediaItem) TableName() string { return "canvas_media_items" }
