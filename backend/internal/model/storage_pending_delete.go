package model

import "time"

// StoragePendingDelete 是对象删除失败后的持久待删登记。
//
// 为什么需要它：对象存储删除无法参与数据库事务。作品删除等路径先把业务行删掉，
// 若同步删对象失败，旧实现只打日志并依赖每日 StorageGC + 48h 安全窗兜底；
// 本表让「业务行已删 ⇔ 待删对象一定有可重试线索」成立：登记行与业务行同事务写入，
// 由 worker 反复重试，确认对象不存在（Gone）后删掉登记。
type StoragePendingDelete struct {
	ID         string    `gorm:"column:id;size:26;primaryKey"`
	Backend    string    `gorm:"column:backend;size:32;not null;default:''"`
	Bucket     string    `gorm:"column:bucket;size:128;not null;default:''"`
	StorageKey string    `gorm:"column:storage_key;size:512;not null"`
	Reason     string    `gorm:"column:reason;size:32;not null;default:''"`
	Attempts   int       `gorm:"column:attempts;not null;default:0"`
	LastError  string    `gorm:"column:last_error;size:255"`
	CreatedAt  time.Time `gorm:"column:created_at;type:timestamptz;not null"`
	UpdatedAt  time.Time `gorm:"column:updated_at;type:timestamptz;not null"`
}

// TableName 返回表名。
func (StoragePendingDelete) TableName() string { return "storage_pending_deletes" }
