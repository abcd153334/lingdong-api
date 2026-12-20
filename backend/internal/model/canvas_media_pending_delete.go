package model

import "time"

// CanvasMediaPendingDelete 是素材库硬删的**待清理登记**。
//
// 为什么需要它：素材删除要跨「对象存储 → longterm_files 行 → canvas_media_items 行」三步，
// 对象存储无法进数据库事务，任何一步失败都可能留下「素材已对用户消失、存储里还在」的残留。
// 素材行删除与本表登记放在**同一事务**里，于是「素材已删 ⇔ 一定有清理任务」，
// 同步删除失败时由 worker 反复真删（对象 + 行），直到确认对象已不存在。
//
// 只追加语义：行由删除流程写入，清理成功后删除；不做软删、不留墓碑。
type CanvasMediaPendingDelete struct {
	// LongTermFileID 是待清理的长期文件（与 longterm_files.id 同形）。
	LongTermFileID string `gorm:"column:longterm_file_id;size:26;primaryKey"`
	// UserID 是归属用户：清理时按归属复核，避免越权删他人对象。
	UserID uint64 `gorm:"not null"`
	// CreatedAt 是登记时间（worker 按它排序，先清老任务）。
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
	// Attempts 是已尝试次数（只用于观测与告警，不做放弃）。
	Attempts int `gorm:"not null;default:0"`
	// LastError 是最近一次失败原因（截断到 255）。
	LastError string `gorm:"size:255"`
}

func (CanvasMediaPendingDelete) TableName() string { return "canvas_media_pending_deletes" }
