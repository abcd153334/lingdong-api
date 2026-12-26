package storageusage

import (
	"context"
	"database/sql"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/groupcfg"
)

// Snapshot 读取用户存储用量快照（REPEATABLE READ, READ ONLY）。
//
// 所有字段都由原始表实时派生，不维护计数器/汇总表：这是「用量准确且实时」的唯一真相。
func Snapshot(ctx context.Context, userID uint64) (UsageSnapshot, error) {
	var out UsageSnapshot
	err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		sn, err := snapshotTx(tx, userID)
		if err != nil {
			return err
		}
		out = sn
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return UsageSnapshot{}, err
	}
	return out, nil
}

// snapshotTx 在给定连接/事务上计算快照（写后校验与读快照共用同一实现）。
func snapshotTx(tx *gorm.DB, userID uint64) (UsageSnapshot, error) {
	group, err := userGroupTx(tx, userID)
	if err != nil {
		return UsageSnapshot{}, err
	}
	if strings.TrimSpace(group) == "" {
		group = "default"
	}
	out := UsageSnapshot{Group: group}
	policy, ok := groupcfg.StoragePolicy(group)
	if ok {
		out.Enabled = true
		out.QuotaMB = policy.StorageMB
		out.RetentionDays = policy.RetentionDays
	}

	// 长期存储：按来源分组统计活跃文件，过期未清理单列不计入 used_bytes。
	var lt struct {
		UsedBytes           int64 `gorm:"column:used_bytes"`
		FileCount           int64 `gorm:"column:file_count"`
		MediaLibraryBytes   int64 `gorm:"column:media_library_bytes"`
		MediaLibraryCount   int64 `gorm:"column:media_library_count"`
		ChatAttachmentBytes int64 `gorm:"column:chat_attachment_bytes"`
		ChatAttachmentCount int64 `gorm:"column:chat_attachment_count"`
		OpenAPIBytes        int64 `gorm:"column:openapi_bytes"`
		OpenAPICount        int64 `gorm:"column:openapi_count"`
		ExpiredPendingBytes int64 `gorm:"column:expired_pending_bytes"`
	}
	if err := tx.Raw(`SELECT
		COALESCE(SUM(size_bytes) FILTER (WHERE expires_at > now()), 0) AS used_bytes,
		COUNT(*) FILTER (WHERE expires_at > now()) AS file_count,
		COALESCE(SUM(size_bytes) FILTER (WHERE expires_at > now() AND origin = 'media_library'), 0) AS media_library_bytes,
		COUNT(*) FILTER (WHERE expires_at > now() AND origin = 'media_library') AS media_library_count,
		COALESCE(SUM(size_bytes) FILTER (WHERE expires_at > now() AND origin = 'chat_attachment'), 0) AS chat_attachment_bytes,
		COUNT(*) FILTER (WHERE expires_at > now() AND origin = 'chat_attachment') AS chat_attachment_count,
		COALESCE(SUM(size_bytes) FILTER (WHERE expires_at > now() AND origin = 'openapi'), 0) AS openapi_bytes,
		COUNT(*) FILTER (WHERE expires_at > now() AND origin = 'openapi') AS openapi_count,
		COALESCE(SUM(size_bytes) FILTER (WHERE expires_at <= now()), 0) AS expired_pending_bytes
		FROM longterm_files WHERE user_id = ?`, userID).Scan(&lt).Error; err != nil {
		return UsageSnapshot{}, err
	}
	out.LongTerm = LongTermUsage{
		UsedBytes:           lt.UsedBytes,
		FileCount:           lt.FileCount,
		MediaLibraryBytes:   lt.MediaLibraryBytes,
		MediaLibraryCount:   lt.MediaLibraryCount,
		ChatAttachmentBytes: lt.ChatAttachmentBytes,
		ChatAttachmentCount: lt.ChatAttachmentCount,
		OpenAPIBytes:        lt.OpenAPIBytes,
		OpenAPICount:        lt.OpenAPICount,
		ExpiredPendingBytes: lt.ExpiredPendingBytes,
	}

	// 云端项目：按 owner 归集、按 blob 去重；internal_bytes = used - billable。
	pb, err := projectBytesForOwner(tx, userID)
	if err != nil {
		return UsageSnapshot{}, err
	}
	projCount, err := projectCountForOwnerTx(tx, userID)
	if err != nil {
		return UsageSnapshot{}, err
	}
	docBytes, err := documentBytesForOwnerTx(tx, userID)
	if err != nil {
		return UsageSnapshot{}, err
	}
	internal := pb.UsedBytes - pb.BillableBytes
	if internal < 0 {
		internal = 0
	}
	pending, err := pendingBytesForOwnerTx(tx, userID)
	if err != nil {
		return UsageSnapshot{}, err
	}
	out.Projects = ProjectUsage{
		UsedBytes:     pb.UsedBytes,
		BillableBytes: pb.BillableBytes,
		PendingBytes:  pending,
		InternalBytes: internal,
		DocumentBytes: docBytes,
		ProjectCount:  projCount,
		BlobCount:     pb.BlobCount,
	}

	// 临时区：临时上传活跃件 + 任务产物可读件（不占长期配额，仅展示）。
	var up struct {
		Bytes int64 `gorm:"column:bytes"`
		Cnt   int64 `gorm:"column:cnt"`
	}
	if err := tx.Raw(`SELECT COALESCE(SUM(size_bytes), 0) AS bytes, COUNT(*) AS cnt
		FROM uploads WHERE user_id = ? AND expires_at > now()`, userID).Scan(&up).Error; err != nil {
		return UsageSnapshot{}, err
	}
	var art struct {
		Bytes int64 `gorm:"column:bytes"`
		Cnt   int64 `gorm:"column:cnt"`
	}
	if err := tx.Raw(`SELECT COALESCE(SUM(size_bytes), 0) AS bytes, COUNT(*) AS cnt
		FROM files WHERE user_id = ? AND (expires_at IS NULL OR expires_at > now())`, userID).Scan(&art).Error; err != nil {
		return UsageSnapshot{}, err
	}
	out.Temp = TempUsage{
		UploadsBytes:   up.Bytes,
		UploadsCount:   up.Cnt,
		ArtifactsBytes: art.Bytes,
		ArtifactsCount: art.Cnt,
	}

	// 用量展示与配额校验共用同一公式，禁止在快照里手写第二份加法。
	billable, err := billableUsedTx(tx, userID)
	if err != nil {
		return UsageSnapshot{}, err
	}
	out.UsedBytes = billable
	out.FileCount = out.LongTerm.FileCount
	out.State = StateOf(out.Enabled, billable, out.quotaBytes())
	if out.Enabled {
		quota := out.quotaBytes()
		if billable < quota {
			out.RemainingBytes = quota - billable
		}
		out.OverBytes = overOf(billable, quota)
	}
	return out, nil
}

func (s UsageSnapshot) quotaBytes() int64 {
	if !s.Enabled || s.QuotaMB <= 0 {
		return 0
	}
	return s.QuotaMB << 20
}

func userGroupTx(tx *gorm.DB, userID uint64) (string, error) {
	type row struct {
		Group string `gorm:"column:group"`
	}
	var rows []row
	if err := tx.Raw(`SELECT "group" FROM users WHERE id = ?`, userID).Scan(&rows).Error; err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", gorm.ErrRecordNotFound
	}
	return rows[0].Group, nil
}
