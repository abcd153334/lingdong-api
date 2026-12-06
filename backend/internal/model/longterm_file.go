package model

import "time"

// LongTermFile 对应 longterm_files 表：按用户组分配容量与有效期的长期存储。
//
// 与 uploads（临时上传）刻意分表：
//   - uploads 的有效期由全局 uploads.retention_hours 决定（≤72h），到期即视为不存在；
//   - longterm_files 的有效期由用户当前分组的 retention_days 决定，上传时固化为
//     expires_at，后续改组只影响新上传；
//   - 两者容量口径不同（全局 user_total_mb vs 分组 storage_mb），混表会让配额统计
//     和清理任务互相污染。
//
// storage_* 三列与 uploads/files/icons 同形：每条记录自己带后端标识，读/删按它路由，
// 永不看当前配置里的 active/bucket。
type LongTermFile struct {
	ID     string `gorm:"size:26;primaryKey"`
	UserID uint64 `gorm:"not null;index:idx_lt_user_expires,priority:1;index:idx_lt_user_id"`
	KeyID  uint64 `gorm:"index:idx_lt_key_id"`
	// Filename 是**压缩后**对外展示的文件名（压缩改变格式时后缀同步变化）。
	Filename string `gorm:"size:255"`
	SafeName string `gorm:"size:80"`
	// SizeBytes 是实际写入存储的字节数（压缩后），不是 multipart 声明大小。
	SizeBytes   int64  `gorm:"not null;default:0"`
	ContentType string `gorm:"size:100"`

	StorageBackend string `gorm:"size:16;not null;default:''"`
	StorageBucket  string `gorm:"size:128;not null;default:''"`
	StorageKey     string `gorm:"size:512"`

	CreatedAt time.Time `gorm:"type:timestamptz"`
	// ExpiresAt 非空：长期存储的保留期固定为 1–3650 天，到期由 LongTermPurgeJob 清理。
	ExpiresAt time.Time `gorm:"type:timestamptz;not null;index:idx_lt_user_expires,priority:2;index:idx_lt_expires"`
}

func (LongTermFile) TableName() string { return "longterm_files" }
