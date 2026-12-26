package blobs

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/storage"
)

const (
	// BlobGCGracePeriod 是普通回收的宽限期：最近被 Put 复用或刚建立归属的 blob 不回收。
	BlobGCGracePeriod = 24 * time.Hour
	// BlobObjectMinAge 是桶扫描回收无主对象的最小对象年龄，避开写入中的对象。
	BlobObjectMinAge = 48 * time.Hour

	defaultBlobGCBatch = 200
	defaultSweepPage   = 1000
	defaultSweepCap    = 100000
)

// ClaimOptions 控制无引用 blob 的 claim（置墓碑）。
type ClaimOptions struct {
	Limit     int
	MinAge    time.Duration // 普通回收 24h；项目删除传 0（仍受其他项目近期归属保护）
	LinkGrace time.Duration // project_blobs.created_at 作为上传→引用落盘的保护租约
	// BlobIDs 非空时只在这些候选里挑选（项目删除按本项目收集的 blob 精确登记），
	// 避免全局扫描配额被其他历史孤儿占用，也避免误把待登记计数算成无关 blob。
	BlobIDs []string
	Now     time.Time
}

// ClaimResult 是一次 claim 的统计。
type ClaimResult struct {
	BlobIDs []string
	Bytes   int64
}

// ClaimUnreferencedBlobs 按全局有效引用挑选并标记删除中（deleting_at）。
//
// 唯一 live ref 口径：workspace_paths.blob_id、project_outputs.blob_id、
// 未删除未召回 project_chat_messages.attachments[].blobId，且所属项目仍存在。
// cover_blob_id 与 task result JSON 内的 blobId 不参与存活判断。
func (s *Service) ClaimUnreferencedBlobs(ctx context.Context, opts ClaimOptions) (*ClaimResult, error) {
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultBlobGCBatch
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	linkGrace := opts.LinkGrace
	if linkGrace <= 0 {
		linkGrace = BlobGCGracePeriod
	}
	cutoff := now.Add(-opts.MinAge)
	linkCutoff := now.Add(-linkGrace)

	targetIDs := make([]string, 0, len(opts.BlobIDs))
	seen := make(map[string]struct{}, len(opts.BlobIDs))
	for _, raw := range opts.BlobIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		targetIDs = append(targetIDs, id)
	}

	query := `
		SELECT b.sha256
		FROM blobs b
		WHERE b.deleting_at IS NULL
		  AND b.last_used_at < ?
		  AND NOT EXISTS (
			SELECT 1 FROM workspace_paths wp
			JOIN canvas_projects p ON p.id = wp.project_id
			WHERE wp.blob_id = b.sha256
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM project_outputs po
			JOIN canvas_projects p ON p.id = po.project_id
			WHERE po.blob_id = b.sha256
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM project_chat_messages m
			JOIN canvas_projects p ON p.id = m.project_id
			WHERE m.deleted_at IS NULL AND m.recalled_at IS NULL
			  AND m.attachments @> jsonb_build_array(jsonb_build_object('blobId', b.sha256))
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM project_blobs pb
			WHERE pb.blob_id = b.sha256 AND pb.created_at >= ?
		  )`
	args := []any{cutoff, linkCutoff}
	if len(targetIDs) > 0 {
		query += ` AND b.sha256 IN ?`
		args = append(args, targetIDs)
	}
	query += ` ORDER BY b.last_used_at ASC LIMIT ?`
	args = append(args, limit)

	var candidates []string
	err := s.DB.WithContext(ctx).Raw(query, args...).Scan(&candidates).Error
	if err != nil {
		return nil, err
	}
	out := &ClaimResult{BlobIDs: make([]string, 0, len(candidates))}
	for _, sha := range candidates {
		bytes, claimed, err := s.claimOneBlob(ctx, sha, cutoff, linkCutoff, now)
		if err != nil {
			return out, err
		}
		if claimed {
			out.BlobIDs = append(out.BlobIDs, sha)
			out.Bytes += bytes
		}
	}
	return out, nil
}

func (s *Service) claimOneBlob(ctx context.Context, sha string, cutoff, linkCutoff, now time.Time) (int64, bool, error) {
	var claimedBytes int64
	claimed := false
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var blob model.Blob
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("sha256 = ? AND deleting_at IS NULL", sha).First(&blob).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !blob.LastUsedAt.Before(cutoff) {
			return nil
		}
		live, err := hasLiveRefTx(tx, sha)
		if err != nil {
			return err
		}
		if live {
			return nil
		}
		var recentLinks int64
		if err := tx.Model(&model.ProjectBlob{}).
			Where("blob_id = ? AND created_at >= ?", sha, linkCutoff).
			Count(&recentLinks).Error; err != nil {
			return err
		}
		if recentLinks > 0 {
			return nil
		}
		res := tx.Model(&model.Blob{}).
			Where("sha256 = ? AND deleting_at IS NULL", sha).
			Update("deleting_at", now)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		if err := tx.Where("blob_id = ?", sha).Delete(&model.ProjectBlob{}).Error; err != nil {
			return err
		}
		if err := tx.Where("blob_id = ?", sha).Delete(&model.ProjectUploadPending{}).Error; err != nil {
			return err
		}
		claimed = true
		claimedBytes = blob.Size
		return nil
	})
	return claimedBytes, claimed, err
}

// hasLiveRefTx 检查 blob 是否仍被任何现存项目有效引用。
func hasLiveRefTx(tx *gorm.DB, sha string) (bool, error) {
	queries := []string{
		`SELECT EXISTS(
			SELECT 1 FROM workspace_paths wp
			JOIN canvas_projects p ON p.id = wp.project_id
			WHERE wp.blob_id = ?
		)`,
		`SELECT EXISTS(
			SELECT 1 FROM project_outputs po
			JOIN canvas_projects p ON p.id = po.project_id
			WHERE po.blob_id = ?
		)`,
		`SELECT EXISTS(
			SELECT 1 FROM project_chat_messages m
			JOIN canvas_projects p ON p.id = m.project_id
			WHERE m.deleted_at IS NULL AND m.recalled_at IS NULL
			  AND m.attachments @> jsonb_build_array(jsonb_build_object('blobId', CAST(? AS text)))
		)`,
	}
	for _, q := range queries {
		var exists bool
		if err := tx.Raw(q, sha).Scan(&exists).Error; err != nil {
			return false, err
		}
		if exists {
			return true, nil
		}
	}
	return false, nil
}

// PurgeResult 是墓碑行物理清理统计。
type PurgeResult struct {
	Deleted int
	Failed  int
	Bytes   int64
}

// PurgeDeletingBlobs 清理 deleting_at 非空的墓碑行。
//
// 外部删除在数据库事务之外执行；仅 DeleteRefVerified 确认 Gone 后才硬删 blobs 行。
// 失败保留墓碑并刷新 deleting_at 排到队尾，避免单个坏对象长期阻塞整批。
func (s *Service) PurgeDeletingBlobs(ctx context.Context, limit int) (*PurgeResult, error) {
	if limit <= 0 {
		limit = defaultBlobGCBatch
	}
	var rows []model.Blob
	if err := s.DB.WithContext(ctx).
		Where("deleting_at IS NOT NULL").
		Order("deleting_at ASC").
		Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := &PurgeResult{}
	refs := make([]storage.Ref, len(rows))
	for i, b := range rows {
		refs[i] = storage.Ref{Backend: b.Backend, Bucket: b.Bucket, Key: b.StorageKey}
	}
	results := storage.DeleteRefsVerified(ctx, refs)
	for i, b := range rows {
		outcome, err := results[i].Outcome, results[i].Err
		if err != nil || outcome != storage.DeleteGone {
			out.Failed++
			_ = s.DB.WithContext(ctx).Model(&model.Blob{}).
				Where("sha256 = ? AND deleting_at IS NOT NULL AND storage_key = ?", b.Sha256, b.StorageKey).
				Update("deleting_at", time.Now()).Error
			continue
		}
		res := s.DB.WithContext(ctx).
			Where("sha256 = ? AND deleting_at IS NOT NULL AND storage_key = ?", b.Sha256, b.StorageKey).
			Delete(&model.Blob{})
		if res.Error != nil {
			out.Failed++
			continue
		}
		if res.RowsAffected > 0 {
			out.Deleted++
			out.Bytes += b.Size
		}
	}
	return out, nil
}

// BucketSweepOptions 控制对账无主对象。
type BucketSweepOptions struct {
	MinAge time.Duration
	Limit  int // claim 上限；<=0 不限
	Now    time.Time
}

// BucketSweepResult 是桶扫描统计。Supported=false 表示本地后端或不支持列举，已跳过。
type BucketSweepResult struct {
	Supported bool
	Scanned   int
	Claimed   int
	// Reclaimed 是「行仍指向新代 storage_key，旧代对象直接确认删除」的数量。
	Reclaimed int
	Skipped   int
}

// SweepOrphanBlobObjects 扫描当前激活存储位置（云桶或本地目录）的 blobs/ 前缀：
//   - 无 DB 行的老对象先登记墓碑（ON CONFLICT DO NOTHING），由 PurgeDeletingBlobs 统一确认删除；
//   - 行已指向其他代 storage_key 的旧代对象（复活/改用新代后遗留）直接经 DeleteRefVerified 回收，
//     该 key 唯一且不会再被写入，不存在与并发 Put 抢占同一 key 的问题。
func (s *Service) SweepOrphanBlobObjects(ctx context.Context, opts BucketSweepOptions) (*BucketSweepResult, error) {
	out := &BucketSweepResult{}
	st, err := storage.Active()
	if err != nil {
		return out, err
	}
	lister, ok := st.(storage.Lister)
	if !ok {
		return out, nil
	}
	out.Supported = true
	minAge := opts.MinAge
	if minAge <= 0 {
		minAge = BlobObjectMinAge
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	marker := ""
	scannedPages := 0
	for {
		if scannedPages >= defaultSweepCap/defaultSweepPage {
			break
		}
		page, err := lister.List(ctx, "blobs/", marker, defaultSweepPage)
		if err != nil {
			return out, err
		}
		for _, obj := range page.Objects {
			out.Scanned++
			sha, valid := blobShaOfObjectKey(obj.Key)
			if !valid || obj.ModTime.IsZero() || now.Sub(obj.ModTime) < minAge {
				out.Skipped++
				continue
			}
			if opts.Limit > 0 && out.Claimed+out.Reclaimed >= opts.Limit {
				return out, nil
			}
			var existing model.Blob
			qerr := s.DB.WithContext(ctx).Where("sha256 = ?", sha).First(&existing).Error
			if qerr == nil {
				if existing.StorageKey == obj.Key {
					out.Skipped++
					continue
				}
				// 旧代对象：行已经指向新代 key，旧 key 无主且不可能再被写入。
				if _, derr := storage.DeleteRefVerified(ctx, storage.Ref{
					Backend: st.Name(), Bucket: st.Bucket(), Key: obj.Key,
				}); derr != nil {
					out.Skipped++
					continue
				}
				out.Reclaimed++
				continue
			}
			if !errors.Is(qerr, gorm.ErrRecordNotFound) {
				return out, qerr
			}
			tombstone := model.Blob{
				Sha256: sha, Size: obj.Size, Mime: "application/octet-stream",
				Backend: st.Name(), Bucket: st.Bucket(), StorageKey: obj.Key,
				OwnerID: 0, Source: "gc_bucket_sweep", CreatedAt: now, LastUsedAt: now,
				DeletingAt: &now,
			}
			res := s.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&tombstone)
			if res.Error != nil {
				return out, res.Error
			}
			if res.RowsAffected > 0 {
				out.Claimed++
			} else {
				out.Skipped++
			}
		}
		scannedPages++
		if page.Next == "" || page.Next == marker {
			break
		}
		marker = page.Next
	}
	return out, nil
}

// blobShaOfObjectKey 匹配 `blobs/<64位小写hex>` 或代际 key `blobs/<64位小写hex>/<26位 alnum>`。
func blobShaOfObjectKey(key string) (string, bool) {
	if !strings.HasPrefix(key, "blobs/") {
		return "", false
	}
	rest := strings.TrimPrefix(key, "blobs/")
	if idx := strings.IndexByte(rest, '/'); idx >= 0 {
		gen := rest[idx+1:]
		rest = rest[:idx]
		if len(gen) != 26 {
			return "", false
		}
		for i := 0; i < len(gen); i++ {
			c := gen[i]
			if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
				return "", false
			}
		}
	}
	if len(rest) != 64 || !isHex(rest) {
		return "", false
	}
	return rest, true
}
