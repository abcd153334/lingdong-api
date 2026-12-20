package service

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"gorm.io/gorm"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/upload"
)

// MaxPackageBytes 是内容包体的上限（20MB，与桌面安装器一致）。
const MaxPackageBytes = 20 << 20

// MaxIconBytes 是插件图标的上限（2MB）。
const MaxIconBytes = 2 << 20

var (
	ErrMediaEmpty       = errors.New("content media: 文件内容为空")
	ErrMediaNotFound    = errors.New("content media: 媒资不存在")
	ErrStorageNotReady  = errors.New("content media: 平台尚未配置存储位置")
	ErrStorageUnhealthy = errors.New("content media: 存储服务不可用")

	ErrPackageTooLarge = errors.New("content package: 文件超过 20MB")
	ErrPackageType     = errors.New("content package: 只支持 zip")

	ErrIconTooLarge = errors.New("content icon: 图标超过 2MB")
	ErrIconType     = errors.New("content icon: 图标必须是图片")
)

// MediaInput 是一次插件包或插件图标上传。
type MediaInput struct {
	AppID        uint64
	CreatedBy    uint64
	OriginalName string
	Size         int64
	Reader       io.Reader
}

// SavePackageMedia 保存一个内容包体（zip），同应用同 sha256 幂等复用。
//
// 只读根清单派生身份，不落盘解压；解压安全由桌面安装器唯一负责。
func SavePackageMedia(ctx context.Context, gdb *gorm.DB, in MediaInput) (*dm.Media, PackageDetected, error) {
	if in.Size > MaxPackageBytes {
		return nil, PackageDetected{}, ErrPackageTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(in.Reader, MaxPackageBytes+1))
	if err != nil {
		return nil, PackageDetected{}, err
	}
	if err := validateZipPackage(body); err != nil {
		return nil, PackageDetected{}, err
	}
	detected, err := DetectPackage(body)
	if err != nil {
		return nil, PackageDetected{}, err
	}
	in.OriginalName = cleanPackageFileName(in.OriginalName)
	rec, err := persistMedia(ctx, gdb, in, body, dm.MediaKindPackage, "application/zip", "zip", "app-default/packages")
	return rec, detected, err
}

// SaveIconMedia 保存插件图标（图片，2MB 上限），同应用同 sha256 幂等复用。
func SaveIconMedia(ctx context.Context, gdb *gorm.DB, in MediaInput) (*dm.Media, error) {
	if in.Size > MaxIconBytes {
		return nil, ErrIconTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(in.Reader, MaxIconBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, ErrMediaEmpty
	}
	if len(body) > MaxIconBytes {
		return nil, ErrIconTooLarge
	}
	kind, mime, ext, ok := detectMedia(body)
	if !ok || kind != dm.MediaKindImage {
		return nil, ErrIconType
	}
	in.OriginalName = cleanPackageFileName(in.OriginalName)
	return persistMedia(ctx, gdb, in, body, dm.MediaKindImage, mime, ext, "app-default/icons")
}

// validateZipPackage 只确认是 zip 且中央目录可读，不展开条目。
func validateZipPackage(body []byte) error {
	if len(body) == 0 {
		return ErrMediaEmpty
	}
	if !(bytes.HasPrefix(body, []byte("PK\x03\x04")) || bytes.HasPrefix(body, []byte("PK\x05\x06"))) {
		return ErrPackageType
	}
	if _, err := zip.NewReader(bytes.NewReader(body), int64(len(body))); err != nil {
		return ErrPackageType
	}
	return nil
}

// persistMedia 是唯一写存储 + 写 media 的入口：sha 复用、PutActive、唯一冲突回查、失败删对象。
func persistMedia(
	ctx context.Context,
	gdb *gorm.DB,
	in MediaInput,
	body []byte,
	kind, mime, ext, prefix string,
) (*dm.Media, error) {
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
	key := fmt.Sprintf("%s/%s/%s.%s", prefix, time.Now().UTC().Format("20060102"), id, ext)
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
	err := gdb.WithContext(ctx).Table(rec.TableName()).Create(map[string]any{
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

// cleanPackageFileName 只保留文件名本身，去掉路径、控制字符并限制长度。
func cleanPackageFileName(name string) string {
	name = strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	name = path.Base(name)
	if name == "." || name == "/" {
		name = ""
	}
	name = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	runes := []rune(name)
	if len(runes) > 120 {
		name = string(runes[:120])
	}
	if name == "" {
		return "package.zip"
	}
	return name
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
	_, danger := upload.DetectFamily(head)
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
	default:
		return "", "", "", false
	}
}
