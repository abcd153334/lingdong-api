package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"gorm.io/gorm"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/upload"
)

// MaxMediaBytes 是官网单个媒资的上限（64MB，与旧官网一致）。
const MaxMediaBytes = 64 << 20

var (
	ErrMediaEmpty       = errors.New("site media: 文件内容为空")
	ErrMediaTooLarge    = errors.New("site media: 文件超过 64MB")
	ErrMediaType        = errors.New("site media: 只支持 PNG/JPEG/WEBP/GIF/MP4/WEBM")
	ErrMediaNotFound    = errors.New("site media: 媒资不存在")
	ErrStorageNotReady  = errors.New("site media: 平台尚未配置存储位置")
	ErrStorageUnhealthy = errors.New("site media: 存储服务不可用")
)

// MediaInput 是一次官网媒资上传。
type MediaInput struct {
	AppID        uint64
	CreatedBy    uint64
	OriginalName string
	Size         int64
	Reader       io.Reader
}

// SaveMedia 保存一个媒资并返回记录（同应用同 sha256 幂等复用）。
func SaveMedia(ctx context.Context, gdb *gorm.DB, in MediaInput) (*dm.Media, error) {
	if in.Size > MaxMediaBytes {
		return nil, ErrMediaTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(in.Reader, MaxMediaBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, ErrMediaEmpty
	}
	if len(body) > MaxMediaBytes {
		return nil, ErrMediaTooLarge
	}
	kind, mime, ext, ok := detectMedia(body)
	if !ok {
		return nil, ErrMediaType
	}
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])

	var existing dm.Media
	if err := gdb.WithContext(ctx).Where("app_id = ? AND sha256 = ?", in.AppID, sha).Limit(1).Find(&existing).Error; err != nil {
		return nil, err
	}
	if existing.ID != "" {
		return &existing, nil
	}

	id := strings.ToLower(ulid.New())
	key := fmt.Sprintf("app-default/site/%s/%s.%s", time.Now().UTC().Format("20060102"), id, ext)
	ref, perr := storage.PutActive(ctx, key, bytes.NewReader(body), int64(len(body)), mime)
	if perr != nil {
		if errors.Is(perr, storage.ErrNotConfigured) {
			return nil, ErrStorageNotReady
		}
		return nil, fmt.Errorf("%w: %v", ErrStorageUnhealthy, perr)
	}
	rec := &dm.Media{
		ID: id, AppID: in.AppID, Kind: kind, MIME: mime, Size: int64(len(body)), SHA256: sha,
		StorageBackend: ref.Backend, StorageBucket: ref.Bucket, StorageKey: ref.Key,
		OriginalName: strings.TrimSpace(in.OriginalName), CreatedBy: in.CreatedBy, CreatedAt: time.Now().UTC(),
	}
	err = gdb.WithContext(ctx).Table(rec.TableName()).Create(map[string]any{
		"id": rec.ID, "app_id": rec.AppID, "kind": rec.Kind, "mime": rec.MIME,
		"size": rec.Size, "sha256": rec.SHA256,
		"storage_backend": rec.StorageBackend, "storage_bucket": rec.StorageBucket, "storage_key": rec.StorageKey,
		"original_name": rec.OriginalName, "created_by": rec.CreatedBy, "created_at": rec.CreatedAt,
	}).Error
	if err != nil {
		if pgerr.IsUnique(err) {
			_ = deleteObject(ctx, ref)
			var row dm.Media
			if e := gdb.WithContext(ctx).Where("app_id = ? AND sha256 = ?", in.AppID, sha).Limit(1).Find(&row).Error; e == nil && row.ID != "" {
				return &row, nil
			}
		}
		_ = deleteObject(ctx, ref)
		return nil, err
	}
	return rec, nil
}

// LookupMedia 按应用 + 媒资 ID 取记录。
func LookupMedia(ctx context.Context, gdb *gorm.DB, appID uint64, id string) (*dm.Media, error) {
	var row dm.Media
	err := gdb.WithContext(ctx).Where("app_id = ? AND id = ?", appID, strings.ToLower(strings.TrimSpace(id))).Limit(1).Find(&row).Error
	if err != nil {
		return nil, err
	}
	if row.ID == "" {
		return nil, ErrMediaNotFound
	}
	return &row, nil
}

// RefOf 把记录还原成存储定位。
func RefOf(m *dm.Media) storage.Ref {
	return storage.Ref{Backend: m.StorageBackend, Bucket: m.StorageBucket, Key: m.StorageKey}
}

func deleteObject(ctx context.Context, ref storage.Ref) error {
	_, err := storage.DeleteRefVerified(ctx, ref)
	return err
}

func detectMedia(body []byte) (kind, mime, ext string, ok bool) {
	head := body
	if len(head) > 512 {
		head = head[:512]
	}
	family, danger := upload.DetectFamily(head)
	if danger {
		return "", "", "", false
	}
	switch {
	case bytes.HasPrefix(head, []byte{0x89, 'P', 'N', 'G'}):
		return dm.MediaKindImage, "image/png", "png", true
	case bytes.HasPrefix(head, []byte{0xFF, 0xD8, 0xFF}):
		return dm.MediaKindImage, "image/jpeg", "jpg", true
	case bytes.HasPrefix(head, []byte("GIF8")):
		return dm.MediaKindImage, "image/gif", "gif", true
	case bytes.HasPrefix(head, []byte("RIFF")) && len(head) >= 12 && bytes.Equal(head[8:12], []byte("WEBP")):
		return dm.MediaKindImage, "image/webp", "webp", true
	case family == "ftyp":
		return dm.MediaKindVideo, "video/mp4", "mp4", true
	case family == "webm":
		return dm.MediaKindVideo, "video/webm", "webm", true
	default:
		return "", "", "", false
	}
}
