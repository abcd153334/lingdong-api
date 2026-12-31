package artifactdelivery

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/service/storage"
)

// Meta 是一次交付的元信息；不同 Sink 只读取自己需要的字段。
type Meta struct {
	TaskID    uint64
	TaskRef   string // 画布任务 ID（字符串）
	Index     int
	UserID    uint64
	ProjectID string
	OutputDir string
	Link      string
	ExpiresAt *time.Time
}

// Result 是 Sink 写入后的产物引用。
type Result struct {
	FileID    uint64
	BlobID    string
	Path      string
	Mime      string
	MediaType string
}

// Sink 是产物交付目标（平台 files / 项目 blobs）。
type Sink interface {
	PutFile(ctx context.Context, meta Meta, src Downloaded) (Result, error)
}

// PlatformFileSink 把产物写入当前激活对象存储并登记 files 行。
type PlatformFileSink struct{}

// PutFile 实现 Sink。
func (PlatformFileSink) PutFile(ctx context.Context, meta Meta, src Downloaded) (Result, error) {
	if strings.TrimSpace(src.TempPath) == "" || src.Size <= 0 {
		return Result{}, deliveryErr(StoragePermanent, "sink", "empty", 0, nil)
	}
	f, err := os.Open(src.TempPath)
	if err != nil {
		return Result{}, ClassifyStorageError(err)
	}
	defer f.Close()
	key := PlatformFileKey(meta.UserID, meta.TaskID, meta.Index)
	ref, err := storage.PutActive(ctx, key, f, src.Size, src.Mime)
	if err != nil {
		return Result{}, ClassifyStorageError(err)
	}
	row := &model.File{
		TaskID: meta.TaskID, ArtifactIndex: meta.Index, UserID: meta.UserID,
		Filename:  ArtifactNameWithExt(meta.Link, meta.TaskID, src.Mime),
		SizeBytes: src.Size, StorageBackend: ref.Backend, StorageBucket: ref.Bucket,
		StorageKey: ref.Key, ContentType: src.Mime, ExpiresAt: meta.ExpiresAt,
	}
	if err := db.DB.WithContext(ctx).Create(row).Error; err != nil {
		if pgerr.IsUnique(err) {
			var exist model.File
			if qerr := db.DB.WithContext(ctx).
				Where("task_id = ? AND artifact_index = ?", meta.TaskID, meta.Index).
				First(&exist).Error; qerr == nil {
				return Result{FileID: exist.ID, Mime: src.Mime}, nil
			}
		}
		if _, derr := storage.DeleteRefVerified(ctx, ref); derr != nil {
			logger.L().Warn("产物补偿删除失败，可能留下孤儿对象",
				zap.String("backend", ref.Backend), zap.String("bucket", ref.Bucket),
				zap.String("key", ref.Key), zap.Error(derr))
		}
		return Result{}, ClassifyStorageError(err)
	}
	return Result{FileID: row.ID, Mime: src.Mime}, nil
}

// ProjectBlobSink 把产物写入项目不可变 blob，返回路径与 blob 标识（路径索引由调用方登记）。
type ProjectBlobSink struct {
	DB *gorm.DB
}

func (s ProjectBlobSink) db() *gorm.DB {
	if s.DB != nil {
		return s.DB
	}
	return db.DB
}

// PutFile 实现 Sink。
func (s ProjectBlobSink) PutFile(ctx context.Context, meta Meta, src Downloaded) (Result, error) {
	if strings.TrimSpace(src.TempPath) == "" || src.Size <= 0 {
		return Result{}, deliveryErr(StoragePermanent, "sink", "empty", 0, nil)
	}
	mime := src.Mime
	if strings.TrimSpace(mime) == "" {
		mime = "application/octet-stream"
	}
	blob, err := blobs.NewService(s.db()).PutFile(ctx, meta.UserID, src.TempPath, src.Size, src.Sha256, mime, "canvas-task")
	if err != nil {
		return Result{}, ClassifyStorageError(err)
	}
	rel := ArtifactPath(meta.OutputDir, meta.TaskRef, meta.Index, mime)
	return Result{BlobID: blob.Sha256, Path: rel, Mime: mime}, nil
}

// PutBytes 是内存字节写入项目 blob 的入口（同步结果/文本无需落临时文件）。
func (s ProjectBlobSink) PutBytes(ctx context.Context, meta Meta, data []byte, mime string) (Result, error) {
	if len(data) == 0 {
		return Result{}, deliveryErr(StoragePermanent, "sink", "empty", 0, nil)
	}
	if strings.TrimSpace(mime) == "" {
		mime = "application/octet-stream"
	}
	blob, err := blobs.NewService(s.db()).Put(ctx, meta.UserID, bytes.NewReader(data), int64(len(data)), mime, "canvas-task")
	if err != nil {
		return Result{}, ClassifyStorageError(err)
	}
	rel := ArtifactPath(meta.OutputDir, meta.TaskRef, meta.Index, mime)
	return Result{BlobID: blob.Sha256, Path: rel, Mime: mime}, nil
}

// IsUniqueDBError 暴露给调用方判断幂等冲突（测试/任务层共用同一口径）。
func IsUniqueDBError(err error) bool {
	if err == nil {
		return false
	}
	return pgerr.IsUnique(err) || errors.Is(err, gorm.ErrDuplicatedKey)
}
