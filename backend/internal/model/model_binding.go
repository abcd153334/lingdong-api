package model

import (
	"strings"
	"time"

	"gorm.io/gorm"
)

// ModelBinding 对应 model_bindings 表（v2.0 §4.2.3.1）。编辑入口唯一 = 模型资源。
type ModelBinding struct {
	ID        uint64 `gorm:"primaryKey"`
	ModelID   string `gorm:"size:64;uniqueIndex:idx_model_channel;not null"`
	ChannelID uint64 `gorm:"uniqueIndex:idx_model_channel;not null"`
	// AdapterID 是该绑定**实际出站**的适配器。
	//
	// 空串只用于历史行/未迁移行：运行时回落到渠道 adapter_id。
	// 新绑定由 modelcfg.ResolveBindingAdapter 解析后写入，禁止各调用方自行判断协议。
	AdapterID     string         `gorm:"size:64;not null;default:''"`
	UpstreamModel string         `gorm:"size:128"` // 别名，空 = 同名
	Weight        int            `gorm:"not null;default:1"`
	Priority      int            `gorm:"not null;default:1"` // 小优先
	Enabled       bool           `gorm:"not null;default:true"`
	CreatedAt     time.Time      `gorm:"type:timestamptz"`
	UpdatedAt     time.Time      `gorm:"type:timestamptz"`
	DeletedAt     gorm.DeletedAt `gorm:"index;type:timestamptz"`
}

func (ModelBinding) TableName() string { return "model_bindings" }

// EffectiveAdapterID 是绑定实际出站适配器的**唯一读侧取值**：
// 绑定值优先，空值回落到渠道适配器（仅历史行兼容）。
//
// 写侧解析只有 modelcfg.ResolveBindingAdapter；本函数不判断模态、不做兜底，
// 避免选路/契约/异步判定各写一份“空值回落”而产生分叉。
func EffectiveAdapterID(bindingAdapterID, channelAdapterID string) string {
	if v := strings.TrimSpace(bindingAdapterID); v != "" {
		return v
	}
	return strings.TrimSpace(channelAdapterID)
}
