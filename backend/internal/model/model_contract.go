package model

import "time"

// ModelContract 是每个模型的**对外契约**作者数据（features / params / operations / limits）。
//
// 单行、带 version 乐观锁：保存即生效。display / billing 不在本表，
// 由 service/contract 在编译期从 models 行投影，避免客户端写入金额或展示文案。
// payload 只存 authoring 字段，具体形状见 modelcontract/model-contract.schema.json。
type ModelContract struct {
	ModelID string `gorm:"column:model_id;size:64;primaryKey"`
	Version uint64 `gorm:"column:version;not null;default:1"`
	// ContractHash 是该模型对象的 canonical hash（sha256:...），不含 generated_at。
	ContractHash string    `gorm:"column:contract_hash;size:71;not null"`
	Payload      JSON      `gorm:"column:payload;type:jsonb;not null"`
	UpdatedBy    uint64    `gorm:"column:updated_by;not null;default:0"`
	UpdatedAt    time.Time `gorm:"column:updated_at;type:timestamptz;not null;autoUpdateTime"`
}

func (ModelContract) TableName() string { return "model_contracts" }
