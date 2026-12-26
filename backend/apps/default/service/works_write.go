package service

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	dm "lingdong-api/apps/default/model"
	storagemodel "lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/upload"
)

// CreateDraftInput 是建草稿请求体：项目元信息在打包阶段就已确定。
type CreateDraftInput struct {
	Title          string `json:"title"`
	Description    string `json:"description"`
	CategoryID     string `json:"category_id"`
	LicenseVersion string `json:"license_version"`
	Agreed         bool   `json:"agreed"`
	ProjectName    string `json:"project_name"`
	SchemaVersion  int    `json:"schema_version"`
	ProjectSHA256  string `json:"project_sha256"`
}

// AssetResult 是上传成功后的资产摘要。
type AssetResult struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// workKindOf 只接受三种资产种类。
func workKindOf(kind string) (string, bool) {
	switch strings.TrimSpace(kind) {
	case dm.WorkAssetCover:
		return dm.WorkAssetCover, true
	case dm.WorkAssetVideo:
		return dm.WorkAssetVideo, true
	case dm.WorkAssetProject:
		return dm.WorkAssetProject, true
	}
	return "", false
}

// allottedExt 判断扩展名是否属于该资产允许集合（cover/video 来自 uploads 配置）。
func allottedExt(kind, ext string) bool {
	if kind == dm.WorkAssetProject {
		return ext == "zip"
	}
	limits := Limits()
	list := limits.AllowedCoverExts
	if kind == dm.WorkAssetVideo {
		list = limits.AllowedVideoExts
	}
	for _, item := range list {
		if item == ext {
			return true
		}
	}
	return false
}

func sizeLimit(kind string) int64 {
	switch kind {
	case dm.WorkAssetCover:
		return MaxCoverBytes
	case dm.WorkAssetVideo:
		return MaxVideoBytes
	}
	return MaxProjectBytes
}

// CreateDraft 建草稿：完成去重、待审计数与文本校验。
func CreateDraft(ctx context.Context, gdb *gorm.DB, appID, userID uint64, in CreateDraftInput) (*MyWorkView, error) {
	title := strings.TrimSpace(in.Title)
	desc := strings.TrimSpace(in.Description)
	switch {
	case title == "" || len([]rune(title)) > worksTitleMax:
		return nil, workInvalid("标题不能为空且不超过 80 字")
	case len([]rune(desc)) > worksDescMax:
		return nil, workInvalid("描述不能超过 500 字")
	case !validCategory(strings.TrimSpace(in.CategoryID)):
		return nil, workInvalid("分类不合法")
	case strings.TrimSpace(in.LicenseVersion) == "" || len(in.LicenseVersion) > 32:
		return nil, workInvalid("分享协议版本不合法")
	case !in.Agreed:
		return nil, workInvalid("请先同意分享协议")
	case strings.TrimSpace(in.ProjectName) == "" || len([]rune(in.ProjectName)) > 200:
		return nil, workInvalid("项目名称不合法")
	case in.SchemaVersion <= 0:
		return nil, workInvalid("项目版本不合法")
	case !sha256Pattern.MatchString(strings.ToLower(in.ProjectSHA256)):
		return nil, workInvalid("项目摘要不合法")
	}

	cleanupOldDrafts(ctx, gdb, appID, userID)

	var pending int64
	if err := gdb.WithContext(ctx).Model(&dm.Work{}).
		Where("app_id = ? AND user_id = ? AND status = ?", appID, userID, dm.WorkStatusPending).
		Count(&pending).Error; err != nil {
		return nil, err
	}
	if pending >= MaxPendingPerUser {
		return nil, ErrWorkQuota
	}

	var dup int64
	if err := gdb.WithContext(ctx).Model(&dm.Work{}).
		Where("app_id = ? AND user_id = ? AND project_sha256 = ? AND status IN ?",
			appID, userID, strings.ToLower(in.ProjectSHA256),
			[]int{dm.WorkStatusPending, dm.WorkStatusApproved}).
		Count(&dup).Error; err != nil {
		return nil, err
	}
	if dup > 0 {
		return nil, ErrWorkDuplicate
	}

	now := time.Now().UTC()
	w := &dm.Work{
		ID:             ulid.New(),
		AppID:          appID,
		UserID:         userID,
		Title:          title,
		Description:    desc,
		CategoryID:     strings.TrimSpace(in.CategoryID),
		Status:         dm.WorkStatusDraft,
		LicenseVersion: strings.TrimSpace(in.LicenseVersion),
		AgreedAt:       &now,
		ProjectName:    strings.TrimSpace(in.ProjectName),
		SchemaVersion:  in.SchemaVersion,
		ProjectSHA256:  strings.ToLower(in.ProjectSHA256),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := gdb.WithContext(ctx).Create(w).Error; err != nil {
		return nil, err
	}
	return &MyWorkView{
		ID: w.ID, Title: w.Title, Status: StatusWire(w.Status),
		CreatedAt: w.CreatedAt, CloneCount: w.CloneCount,
	}, nil
}

// PutAsset 写入（或替换）一类资产。
//
// body 由 controller 用 MaxBytesReader 包好；这里只按 kind 再做一次大小校验，
// 魔数用 Peek 读头后把同一个 reader 交给存储，避免「读完头就丢了流」。
func PutAsset(ctx context.Context, gdb *gorm.DB, appID, userID uint64, workID, kind, ext string, body io.Reader, size int64, filename, contentType string) (*AssetResult, error) {
	kind, ok := workKindOf(kind)
	if !ok {
		return nil, workInvalid("资产类型不合法")
	}
	var w dm.Work
	if err := gdb.WithContext(ctx).Where("id = ? AND app_id = ? AND user_id = ?", workID, appID, userID).
		First(&w).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrWorkNotFound
		}
		return nil, err
	}
	if w.Status != dm.WorkStatusDraft && w.Status != dm.WorkStatusRejected {
		return nil, ErrWorkState
	}

	ext = uploadcfg.NormalizeExt(ext)
	if !allottedExt(kind, ext) {
		return nil, ErrWorkTypeUnsupported
	}
	limit := sizeLimit(kind)
	if size <= 0 || size > limit {
		return nil, ErrWorkTooLarge
	}

	br := bufio.NewReaderSize(body, 4096)
	head, _ := br.Peek(512)
	if len(head) == 0 {
		return nil, workInvalid("文件为空")
	}
	if kind == dm.WorkAssetProject {
		if len(head) < 4 || head[0] != 'P' || head[1] != 'K' || head[2] != 0x03 || head[3] != 0x04 {
			return nil, ErrWorkTypeUnsupported
		}
		contentType = "application/zip"
	} else if !upload.ValidateType(ext, head) {
		return nil, ErrWorkTypeUnsupported
	}

	hasher := sha256.New()
	tee := io.TeeReader(br, hasher)
	assetID := ulid.New()
	key := fmt.Sprintf("works/%s/%s/%s.%s", workID, kind, assetID, ext)
	if contentType == "" {
		contentType = uploadcfg.Current().MimeFor(ext)
	}
	ref, err := storage.PutActive(ctx, key, tee, size, contentType)
	if err != nil {
		if errors.Is(err, storage.ErrNotConfigured) {
			return nil, err
		}
		return nil, err
	}
	sum := hex.EncodeToString(hasher.Sum(nil))
	now := time.Now().UTC()
	asset := &dm.WorkAsset{
		ID: assetID, WorkID: workID, Kind: kind,
		StorageBackend: ref.Backend, StorageBucket: ref.Bucket, StorageKey: ref.Key,
		Filename: truncateRunes(filename, 255), SafeName: sanitizeFileName(filename),
		SizeBytes: size, ContentType: contentType, SHA256: sum, CreatedAt: now,
	}

	var old dm.WorkAsset
	hadOld := false
	if err := gdb.WithContext(ctx).Where("work_id = ? AND kind = ?", workID, kind).First(&old).Error; err == nil {
		hadOld = true
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		deleteRef(ctx, gdb, ref, "works_put_compensate")
		return nil, err
	}

	err = gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if hadOld {
			if err := tx.Where("work_id = ? AND kind = ?", workID, kind).Delete(&dm.WorkAsset{}).Error; err != nil {
				return err
			}
		}
		return tx.Create(asset).Error
	})
	if err != nil {
		deleteRef(ctx, gdb, ref, "works_put_compensate")
		return nil, err
	}
	if hadOld {
		deleteRef(ctx, gdb, storage.Ref{Backend: old.StorageBackend, Bucket: old.StorageBucket, Key: old.StorageKey}, "works_asset_replace")
	}
	return &AssetResult{ID: assetID, Kind: kind, SizeBytes: size, SHA256: sum}, nil
}

// Submit 提交审核：三件资产齐全、项目摘要一致、日限额内。
func Submit(ctx context.Context, gdb *gorm.DB, appID, userID uint64, workID string) error {
	var w dm.Work
	if err := gdb.WithContext(ctx).Where("id = ? AND app_id = ? AND user_id = ?", workID, appID, userID).
		First(&w).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrWorkNotFound
		}
		return err
	}
	if w.Status != dm.WorkStatusDraft && w.Status != dm.WorkStatusRejected {
		return ErrWorkState
	}
	project, err := assetOf(ctx, gdb, workID, dm.WorkAssetProject)
	if err != nil {
		return workInvalid("项目包尚未上传")
	}
	if _, err := assetOf(ctx, gdb, workID, dm.WorkAssetCover); err != nil {
		return workInvalid("封面尚未上传")
	}
	if _, err := assetOf(ctx, gdb, workID, dm.WorkAssetVideo); err != nil {
		return workInvalid("演示视频尚未上传")
	}
	if project.SHA256 != w.ProjectSHA256 {
		return workInvalid("项目包与提交信息不一致，请重新上传")
	}

	dayStart := time.Now().UTC().Truncate(24 * time.Hour)
	var today int64
	if err := gdb.WithContext(ctx).Model(&dm.Work{}).
		Where("app_id = ? AND user_id = ? AND submitted_at >= ?", appID, userID, dayStart).
		Count(&today).Error; err != nil {
		return err
	}
	if today >= MaxDailySubmits {
		return ErrWorkQuota
	}

	now := time.Now().UTC()
	res := gdb.WithContext(ctx).Model(&dm.Work{}).
		Where("id = ? AND app_id = ? AND user_id = ? AND status IN ?", workID, appID, userID,
			[]int{dm.WorkStatusDraft, dm.WorkStatusRejected}).
		Updates(map[string]any{
			"status": dm.WorkStatusPending, "submitted_at": now,
			"reject_reason": "", "updated_at": now,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrWorkState
	}
	return nil
}

// DeleteMine 删除草稿或已驳回作品（行 + 对象）。
func DeleteMine(ctx context.Context, gdb *gorm.DB, appID, userID uint64, workID string) error {
	var w dm.Work
	if err := gdb.WithContext(ctx).Where("id = ? AND app_id = ? AND user_id = ?", workID, appID, userID).
		First(&w).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrWorkNotFound
		}
		return err
	}
	if w.Status != dm.WorkStatusDraft && w.Status != dm.WorkStatusRejected {
		return ErrWorkState
	}
	return hardDeleteWork(ctx, gdb, &w)
}

// hardDeleteWork 删除作品、全部资产行与对象；对象删除失败登记到持久待删队列。
func hardDeleteWork(ctx context.Context, gdb *gorm.DB, w *dm.Work) error {
	var assets []dm.WorkAsset
	if err := gdb.WithContext(ctx).Where("work_id = ?", w.ID).Find(&assets).Error; err != nil {
		return err
	}
	now := time.Now().UTC()
	pending := make([]storagemodel.StoragePendingDelete, 0, len(assets))
	for _, a := range assets {
		if a.StorageKey == "" {
			continue
		}
		pending = append(pending, storagemodel.StoragePendingDelete{
			ID:         ulid.New(),
			Backend:    a.StorageBackend,
			Bucket:     a.StorageBucket,
			StorageKey: a.StorageKey,
			Reason:     "works_delete",
			CreatedAt:  now,
			UpdatedAt:  now,
		})
	}
	err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("work_id = ?", w.ID).Delete(&dm.WorkAsset{}).Error; err != nil {
			return err
		}
		if err := tx.Where("id = ?", w.ID).Delete(&dm.Work{}).Error; err != nil {
			return err
		}
		if len(pending) == 0 {
			return nil
		}
		return tx.Create(&pending).Error
	})
	if err != nil {
		return err
	}
	CleanupWorkUploadSessions(ctx, gdb, w.ID)
	if len(pending) == 0 {
		return nil
	}
	refs := make([]storage.Ref, len(pending))
	for i, row := range pending {
		refs[i] = storage.Ref{Backend: row.Backend, Bucket: row.Bucket, Key: row.StorageKey}
	}
	results := storage.DeleteRefsVerified(ctx, refs)
	for i, row := range pending {
		res := results[i]
		if res.Err == nil && res.Outcome == storage.DeleteGone {
			if derr := gdb.WithContext(ctx).Where("id = ?", row.ID).
				Delete(&storagemodel.StoragePendingDelete{}).Error; derr != nil {
				logger.L().Warn("作品待删登记清理失败，等待重试",
					zap.String("id", row.ID), zap.Error(derr))
			}
			continue
		}
		errText := "unverified"
		if res.Err != nil {
			errText = res.Err.Error()
		}
		_ = gdb.WithContext(ctx).Model(&storagemodel.StoragePendingDelete{}).
			Where("id = ?", row.ID).
			Updates(map[string]any{
				"attempts":   gorm.Expr("attempts + 1"),
				"last_error": truncateRunes(errText, 240),
				"updated_at": time.Now().UTC(),
			}).Error
		logger.L().Warn("作品对象删除失败，已登记待删队列",
			zap.String("backend", row.Backend), zap.String("bucket", row.Bucket),
			zap.String("key", row.StorageKey), zap.String("error", errText))
	}
	return nil
}

// deleteRef 删除单个对象；失败时登记持久待删队列，由 worker 反复重试。
func deleteRef(ctx context.Context, gdb *gorm.DB, ref storage.Ref, reason string) {
	if ref.Key == "" {
		return
	}
	if out, err := storage.DeleteRefVerified(ctx, ref); err == nil && out == storage.DeleteGone {
		return
	} else {
		errText := "unverified"
		if err != nil {
			errText = err.Error()
		}
		if gdb != nil {
			now := time.Now().UTC()
			row := &storagemodel.StoragePendingDelete{
				ID: ulid.New(), Backend: ref.Backend, Bucket: ref.Bucket, StorageKey: ref.Key,
				Reason: reason, Attempts: 1, LastError: truncateRunes(errText, 240),
				CreatedAt: now, UpdatedAt: now,
			}
			if qerr := gdb.WithContext(ctx).Create(row).Error; qerr != nil {
				logger.L().Warn("作品对象待删登记写入失败",
					zap.String("key", ref.Key), zap.Error(qerr))
			}
		}
		logger.L().Warn("作品对象删除失败，已登记待删队列",
			zap.String("backend", ref.Backend), zap.String("bucket", ref.Bucket),
			zap.String("key", ref.Key), zap.String("error", errText))
	}
}

var unsafeNamePattern = regexp.MustCompile(`[^\p{L}\p{N}._-]+`)

func sanitizeFileName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "file"
	}
	name = unsafeNamePattern.ReplaceAllString(name, "_")
	return truncateRunes(name, 120)
}
