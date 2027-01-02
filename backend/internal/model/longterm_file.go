package model

import "time"

// 长期文件来源分类（longterm_files.origin，不可变）。
//
// 归属关系仍由各自的 owner 表表达（素材库 canvas_media_items、对话附件
// llm_chat_attachments），origin 只回答「这个文件属于哪类业务」，用于用量分组、
// 孤儿判定与删除守卫，不承担归属关系（不存 owner_id，避免第二真相）。
const (
	LongTermOriginOpenAPI        = "openapi"
	LongTermOriginMediaLibrary   = "media_library"
	LongTermOriginChatAttachment = "chat_attachment"
)

// PermanentExpiresAt 是「永久保存」在 longterm_files.expires_at 上的哨兵时间。
//
// 列不可为空，且全仓以 `expires_at > now()` / `expires_at <= now()` 判定活跃/过期；
// 用极远未来时间表示永久，既有 SQL 判据无需改写。只由素材库、对话附件使用，
// 开放接口长期存储仍按用户分组 retention_days 到期。
func PermanentExpiresAt() time.Time {
	return time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
}

// LongTermOriginPermanent 是「永久保存」来源的唯一判定。
func LongTermOriginPermanent(origin string) bool {
	return origin == LongTermOriginMediaLibrary || origin == LongTermOriginChatAttachment
}

// IsPermanentExpiresAt 只精确匹配哨兵，避免把任意更远的未来时间误判为永久。
func IsPermanentExpiresAt(t time.Time) bool {
	return t.Equal(PermanentExpiresAt())
}

// LongTermExpiresAt 是长期文件 expires_at 的唯一计算函数。
func LongTermExpiresAt(origin string, now time.Time, retentionDays int64) time.Time {
	if LongTermOriginPermanent(origin) {
		return PermanentExpiresAt()
	}
	return now.Add(time.Duration(retentionDays) * 24 * time.Hour)
}

// LongTermFile 对应 longterm_files 表：按用户组分配容量与有效期的长期存储。
//
// 与 uploads（临时上传）刻意分表：
//   - uploads 的有效期由全局 uploads.retention_hours 决定（≤72h），到期即视为不存在；
//   - longterm_files 中开放接口文件的有效期由用户当前分组的 retention_days 决定，上传时
//     固化为 expires_at，后续改组只影响新上传；素材库与对话附件永久保存（哨兵时间）；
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
	// Origin 是来源分类（见 LongTermOrigin* 常量）；历史行由 M72 回填。
	Origin string `gorm:"size:24;not null;default:'openapi'"`

	CreatedAt time.Time `gorm:"type:timestamptz"`
	// ExpiresAt 非空：openapi 为上传时分组保留期，到点由 LongTermPurgeJob 清理；
	// 素材库/对话附件为 PermanentExpiresAt() 哨兵（永久，不参与到期清理）。
	ExpiresAt time.Time `gorm:"type:timestamptz;not null;index:idx_lt_user_expires,priority:2;index:idx_lt_expires"`
}

func (LongTermFile) TableName() string { return "longterm_files" }
