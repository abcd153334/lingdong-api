package model

import "time"

// UserData 是**用户级键值数据的唯一真相**：设置域（general/ai/prompts/canvas/indexTts）
// 与插件状态（plugin.state）都落在这一张表里，桌面与 Web 共用同一份服务端数据。
//
// 边界（改之前先读）：
//   - 只存「用户级」数据，项目数据仍在 canvas_projects / 项目工作区；
//   - 云端是账号真相，桌面 `config.json` 只是当前身份的离线工作副本；
//   - 单行上限、命名空间白名单与同步白名单的唯一来源是
//     `packages/shared/src/user-data/namespaces.json`（生成 Go 白名单）。
//
// 不存字节列：配额按 `sum(octet_length(value::text))` 实时汇总，存一份计数就是第二真相源。
type UserData struct {
	ID uint64 `gorm:"primaryKey"`
	// UserID 是所有者。所有读写都必须带 user_id 条件（越权防线）。
	UserID uint64 `gorm:"not null"`
	// AppID 是应用隔离维度；画布/桌面用户数据固定为 0，保留列用于后续接入应用级数据。
	AppID uint64 `gorm:"not null;default:0"`
	// Namespace 是命名空间（如 `settings.ai`），必须在生成的白名单内。
	Namespace string `gorm:"size:48;not null"`
	// ItemKey 是命名空间内的条目键：设置域固定 `default`，插件状态为 `<kind>:<id>`。
	ItemKey string `gorm:"size:64;not null;default:default"`
	// SchemaVersion 供客户端做未来结构迁移；服务端原样保存、原样下发。
	SchemaVersion int16 `gorm:"not null;default:1"`
	// Revision 是该行最后一次写入时分配的同步版本（来自 user_data_clock，单调递增）。
	Revision int64 `gorm:"not null"`
	// Value 是业务 JSON 对象；服务端不解释字段语义。
	Value JSON `gorm:"type:jsonb;not null;default:'{}'"`
	// 时间列由 GORM 自动维护，REST 下发时按 UTC RFC3339 序列化。
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
	UpdatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (UserData) TableName() string { return "user_data" }

// UserDataClock 是**每个用户一份**的同步游标（取号器）。
//
// 只按 (user_id, app_id) 一行，刻意不做「每命名空间一个时钟」：
// 多个时钟会让 `since` 游标出现多套序列，客户端必须按命名空间分别记录、
// 服务端也要分别取号，复杂度换不来任何正确性收益。
// 取号与写入必须在同一事务内：先 bump 再回读，保证 revision 全局单调。
type UserDataClock struct {
	UserID   uint64 `gorm:"primaryKey"`
	AppID    uint64 `gorm:"primaryKey"`
	Revision int64  `gorm:"not null;default:0"`
}

func (UserDataClock) TableName() string { return "user_data_clock" }
