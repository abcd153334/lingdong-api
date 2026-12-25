package model

import "time"

// CanvasWorkImport 是作品包导入云端项目的幂等映射。
//
// 一个用户对同一作品只应有一个导入项目：唯一键阻止并发/重复拉取反复建项目；
// 项目被删除时由 projectcleanup 按 project_id 同步清理本表，允许用户再次拉取。
type CanvasWorkImport struct {
	AppID     uint64    `gorm:"primaryKey;autoIncrement:false"`
	UserID    uint64    `gorm:"primaryKey;autoIncrement:false"`
	WorkID    string    `gorm:"primaryKey;size:26"`
	ProjectID string    `gorm:"size:26;not null"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (CanvasWorkImport) TableName() string { return "canvas_work_imports" }
