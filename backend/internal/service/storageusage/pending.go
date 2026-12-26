package storageusage

import (
	"context"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/groupcfg"
	"lingdong-api/internal/pkg/ulid"
)

// PendingReservationTTL 是空 BlobID 僵尸预留的清理阈值（流式上传中断兜底）。
const PendingReservationTTL = 24 * time.Hour

// MaxProjectInternalBytes 是单个项目服务端内部运行态（.agent/.preview）占用上限。
// 内部态不计入用户 billable，但必须有硬上限，避免无限占用对象存储。
const MaxProjectInternalBytes int64 = 256 << 20

// LockProjectInternalTx 串行化同一项目的内部运行态写入，保证上限检查与写入原子。
func LockProjectInternalTx(tx *gorm.DB, projectID string) error {
	if tx == nil || strings.TrimSpace(projectID) == "" {
		return nil
	}
	return tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`,
		"canvas-internal:"+projectID).Error
}

// InternalProjectBytesTx 统计单个项目内部运行态路径的去重活跃 blob 字节。
func InternalProjectBytesTx(tx *gorm.DB, projectID string) (int64, error) {
	var total int64
	err := tx.Raw(`SELECT COALESCE(SUM(b.size), 0)
		FROM (
			SELECT DISTINCT wp.blob_id
			FROM workspace_paths wp
			WHERE wp.project_id = ? AND wp.blob_id <> ''
			  AND (lower(wp.path) LIKE '.agent/%' OR lower(wp.path) LIKE '.preview/%')
		) d
		JOIN blobs b ON b.sha256 = d.blob_id AND b.deleting_at IS NULL`, projectID).Scan(&total).Error
	return total, err
}

// pendingBytesForOwnerTx 计算 owner 名下项目的待绑定上传占用。
//
// 口径：
//   - BlobID 为空的行（流式上传尚未回填 sha）按声明大小累加，覆盖写入对象前的并发窗口；
//   - BlobID 已回填的行按 blob 去重，且排除已进入 live billable refs 的同一 blob，
//     避免与 projectBytesQuery 重复计费；路径/聊天绑定成功时 pending 行会在同事务删除。
func pendingBytesForOwnerTx(tx *gorm.DB, userID uint64) (int64, error) {
	sql := "WITH " + projectRefsCTE(ownerScope(userID)) + `,
	billable_blobs AS (
		SELECT DISTINCT blob_id FROM refs WHERE billable
	),
	pending_known AS (
		SELECT p.blob_id, MAX(p.size_bytes) AS size_bytes
		FROM project_upload_pending p
		JOIN scoped_projects sp ON sp.id = p.project_id
		WHERE p.blob_id <> ''
		  AND NOT EXISTS (SELECT 1 FROM billable_blobs bb WHERE bb.blob_id = p.blob_id)
		GROUP BY p.blob_id
	),
	pending_unknown AS (
		SELECT COALESCE(SUM(p.size_bytes), 0) AS size_bytes
		FROM project_upload_pending p
		JOIN scoped_projects sp ON sp.id = p.project_id
		WHERE p.blob_id = ''
	)
	SELECT COALESCE((SELECT SUM(size_bytes) FROM pending_known), 0)
	     + COALESCE((SELECT size_bytes FROM pending_unknown), 0)`
	var total int64
	if err := tx.Raw(sql, userID).Scan(&total).Error; err != nil {
		return 0, err
	}
	return total, nil
}

// AdmitProjectUploadTx 在事务内为项目 blob 上传做权威配额准入并写入待绑定预留。
//
// 调用方必须已锁定项目行（FOR KEY SHARE），锁序为：项目行 → 用户配额 advisory →
// 插入 pending；同一事务内再写 blob/路径时锁序一致。
func AdmitProjectUploadTx(tx *gorm.DB, userID uint64, projectID string, incoming int64) (string, error) {
	if err := AdvisoryLockTx(tx, userID); err != nil {
		return "", err
	}
	group, err := userGroupTx(tx, userID)
	if err != nil {
		return "", err
	}
	policy, ok := groupcfg.StoragePolicy(group)
	if !ok {
		return "", ErrStorageDisabled
	}
	used, err := billableUsedTx(tx, userID)
	if err != nil {
		return "", err
	}
	quota := policy.StorageMB << 20
	if incoming > 0 && used+incoming > quota {
		return "", &QuotaError{Used: used, Quota: quota, Need: incoming, Over: overOf(used, quota)}
	}
	now := time.Now().UTC()
	id := ulid.New()
	row := &model.ProjectUploadPending{
		ID:        id,
		ProjectID: projectID,
		BlobID:    "",
		SizeBytes: incoming,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := tx.Create(row).Error; err != nil {
		return "", err
	}
	return id, nil
}

// AttachUploadPendingBlob 在 Put 成功后回填真实 blob 引用与实际字节。
func AttachUploadPendingBlob(ctx context.Context, gdb *gorm.DB, pendingID, blobID string, size int64) error {
	if strings.TrimSpace(pendingID) == "" || gdb == nil {
		return nil
	}
	return gdb.WithContext(ctx).Model(&model.ProjectUploadPending{}).
		Where("id = ?", pendingID).
		Updates(map[string]any{
			"blob_id":    blobID,
			"size_bytes": size,
			"updated_at": time.Now().UTC(),
		}).Error
}

// ReleaseUploadPending 删除未完成的预留（Put 失败等确定未产生对象的路径）。
func ReleaseUploadPending(ctx context.Context, gdb *gorm.DB, pendingID string) error {
	if strings.TrimSpace(pendingID) == "" || gdb == nil {
		return nil
	}
	return gdb.WithContext(ctx).Where("id = ?", pendingID).Delete(&model.ProjectUploadPending{}).Error
}

// ClearUploadPendingTx 在路径/聊天引用落库事务内清除已绑定的待绑定行。
func ClearUploadPendingTx(tx *gorm.DB, projectID string, blobIDs []string) error {
	if tx == nil || strings.TrimSpace(projectID) == "" {
		return nil
	}
	ids := make([]string, 0, len(blobIDs))
	seen := map[string]struct{}{}
	for _, raw := range blobIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	return tx.Where("project_id = ? AND blob_id IN ?", projectID, ids).
		Delete(&model.ProjectUploadPending{}).Error
}

// CleanupStaleUploadPending 清理流式上传中断留下的空 BlobID 僵尸预留。
func CleanupStaleUploadPending(ctx context.Context, gdb *gorm.DB, before time.Time) (int64, error) {
	if gdb == nil {
		return 0, nil
	}
	res := gdb.WithContext(ctx).Where("blob_id = '' AND created_at < ?", before).Delete(&model.ProjectUploadPending{})
	return res.RowsAffected, res.Error
}
