package model

import "time"

// CanvasLocalModel 是本地模型权重的**安装记录**（平台级，不含权重字节）。
//
// 三条边界（改之前先读）：
//  1. 权重是平台级资源，不按用户隔离；安装/启停只由管理员执行并写审计，
//     任务（canvas_tasks.kind=local_model）才按项目归属。
//  2. size / sha256 / fileName **不落这里**：摘要真相在共享目录或 longterm_files，
//     重复存一份就是第二份真相。
//  3. 启停只改 enabled：能力派生读「安装记录 ∧ enabled」，不另设每模型开关表。
type CanvasLocalModel struct {
	ID      uint64 `gorm:"primaryKey"`
	AppID   uint64 `gorm:"not null"`
	ModelID string `gorm:"size:64;not null"`
	Version string `gorm:"size:100;not null"`
	// LongTermFileID 是管理台上传权重时的长期存储引用；卷内安装时为空。
	LongTermFileID *uint64
	// VolumePath 是权重卷内的相对路径（`/models/<fileName>`）。
	VolumePath  string    `gorm:"size:512;not null;default:''"`
	Enabled     bool      `gorm:"not null;default:true"`
	InstalledAt time.Time `gorm:"type:timestamptz;not null"`
}

func (CanvasLocalModel) TableName() string { return "canvas_local_models" }
