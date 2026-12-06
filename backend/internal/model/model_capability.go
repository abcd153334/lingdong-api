package model

import "time"

// ModelCapabilityConfig 是管理员配置的**完整能力规则**（唯一作者数据）。
//
// 它与桌面端 `AiModelCapabilities` 对齐；契约是它的机械编译产物。
// 不存历史；version 只做并发控制。
type ModelCapabilityConfig struct {
	ModelID     string    `gorm:"column:model_id;size:64;primaryKey"`
	Version     uint64    `gorm:"column:version;not null;default:1"`
	Rules       JSON      `gorm:"column:rules;type:jsonb"`
	ExtraParams JSON      `gorm:"column:extra_params;type:jsonb"`
	UpdatedBy   uint64    `gorm:"column:updated_by;not null;default:0"`
	UpdatedAt   time.Time `gorm:"column:updated_at;type:timestamptz"`
}

func (ModelCapabilityConfig) TableName() string { return "model_capabilities" }
