package canvasmedia

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/model"
	"lingdong-api/internal/service/artifactdelivery"
)

// MaxArtifactBytes 是**传输保护上限**；类型/大小上限以 uploads 配置（uploadcfg）为唯一真相。
const MaxArtifactBytes = 512 << 20

// Result 是 `NodeMediaResult` 的服务端投影。
type Result struct {
	Path      string `json:"path"`
	MimeType  string `json:"mimeType"`
	MediaType string `json:"mediaType"`
	// BlobID 是产物在不可变 blob 表中的 sha256 标识（路径/输出投影的唯一真相）。
	BlobID string `json:"blobId,omitempty"`
}

// errProjectGone 表示项目已被删除（或任务已被取消）。
//
// 项目删除与产物入库是两条并发链路：删除时先置 `canceled_at`/删项目行，
// 入库必须在这里被挡住，否则会在删除后重新上传对象并写回路径（幽灵文件 + 占配额）。
var errProjectGone = errors.New("canvasmedia: 项目已删除或任务已取消")

// ensureProjectAlive 校验项目行仍存在。
func ensureProjectAlive(ctx context.Context, db *gorm.DB, projectID string) error {
	if db == nil {
		return errors.New("canvasmedia: 数据库未初始化")
	}
	if strings.TrimSpace(projectID) == "" {
		return errProjectGone
	}
	var alive int64
	if err := db.WithContext(ctx).Model(&model.CanvasProject{}).
		Where("id = ?", projectID).Count(&alive).Error; err != nil {
		return err
	}
	if alive == 0 {
		return errProjectGone
	}
	return nil
}

// ArtifactPath 与桌面 materializer 逐字一致：`<outputDir>/<taskId>-<index+1><ext>`。
func ArtifactPath(outputDir, taskID string, index int, mime string) string {
	return artifactdelivery.ArtifactPath(outputDir, taskID, index, mime)
}

// ExtensionForMime 是产物后缀的唯一映射（与桌面 extensionForMime 同表）。
func ExtensionForMime(mime string) string {
	return artifactdelivery.ExtensionForMime(mime)
}

// MediaTypeOf 由 mime 前缀判定（与 `resultMediaType` 一致）。
func MediaTypeOf(mime string) string {
	switch {
	case strings.HasPrefix(mime, "image/"):
		return "image"
	case strings.HasPrefix(mime, "video/"):
		return "video"
	default:
		return "audio"
	}
}

// OutputPortOf 把产物 MIME 映射为节点输出端口（与画布节点 `outputs` 的键一致）。
func OutputPortOf(mime string) string {
	if strings.HasPrefix(mime, "text/") {
		return "text"
	}
	return MediaTypeOf(mime)
}

// ensureCanvasTaskAllowed = 项目存在 + 统一任务未被取消。
func ensureCanvasTaskAllowed(ctx context.Context, db *gorm.DB, projectID, taskID string) error {
	if err := ensureProjectAlive(ctx, db, projectID); err != nil {
		return err
	}
	if strings.TrimSpace(taskID) == "" {
		return nil
	}
	var canceled int64
	if err := db.WithContext(ctx).Model(&model.CanvasTask{}).
		Where("id = ? AND status = ?", taskID, model.CanvasTaskStatusCanceled).Count(&canceled).Error; err != nil {
		return err
	}
	if canceled > 0 {
		return errProjectGone
	}
	return nil
}

// MaterializeTaskBytes 是统一任务（canvas_tasks）的字节产物入库入口。
func MaterializeTaskBytes(
	ctx context.Context, db *gorm.DB, userID uint64,
	projectID, taskID, outputDir string, index int, mime string, data []byte,
) (Result, error) {
	if int64(len(data)) > MaxArtifactBytes {
		return Result{}, ErrTooLarge
	}
	if err := ensureCanvasTaskAllowed(ctx, db, projectID, taskID); err != nil {
		return Result{}, err
	}
	return materializeBytesAt(ctx, db, userID, projectID, taskID, outputDir, index, mime, data)
}

// materializeBytesAt 是字节入库的共用实现：命名 + 不可变 blob 写入。
func materializeBytesAt(
	ctx context.Context, db *gorm.DB, userID uint64,
	projectID, taskID, outputDir string, index int, mime string, data []byte,
) (Result, error) {
	if strings.TrimSpace(mime) == "" || mime == "application/octet-stream" {
		mime = SniffMime(data)
	}
	rel := ArtifactPath(outputDir, taskID, index, mime)
	blob, err := blobs.NewService(db).Put(ctx, userID, bytes.NewReader(data), int64(len(data)), mime, "canvas-task")
	if err != nil {
		return Result{}, artifactdelivery.ClassifyStorageError(err)
	}
	return Result{Path: rel, MimeType: mime, MediaType: MediaTypeOf(mime), BlobID: blob.Sha256}, nil
}

// StoreAt 把一个字节流写到**指定相对路径**（执行节点产出：ffmpeg 导出等）。
func StoreAt(ctx context.Context, db *gorm.DB, userID uint64, projectID, rel, mime string, data []byte) (Result, error) {
	result, _, err := StoreAtReader(ctx, db, userID, projectID, rel, mime, int64(len(data)), bytes.NewReader(data))
	return result, err
}

// StoreAtReader 是 StoreAt 的流式版本：产物字节不整段读入内存。
//
// 写入不可变 blob 并登记路径索引（同路径替换递增版本）；返回 blob 标识，供 worker 做项目级缓存。
func StoreAtReader(
	ctx context.Context, db *gorm.DB, userID uint64, projectID, rel, mime string,
	size int64, reader io.Reader,
) (Result, string, error) {
	if size > MaxArtifactBytes {
		return Result{}, "", ErrTooLarge
	}
	clean, err := normalizeStorePath(rel)
	if err != nil {
		return Result{}, "", err
	}
	if err := ensureProjectAlive(ctx, db, projectID); err != nil {
		return Result{}, "", err
	}
	head := make([]byte, 512)
	n, readErr := io.ReadFull(reader, head)
	if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) && !errors.Is(readErr, io.EOF) {
		return Result{}, "", readErr
	}
	head = head[:n]
	if strings.TrimSpace(mime) == "" || mime == "application/octet-stream" {
		mime = SniffMime(head)
	}
	svc := blobs.NewService(db)
	blob, err := svc.Put(ctx, userID, io.MultiReader(bytes.NewReader(head), reader), size, mime, "canvas-worker")
	if err != nil {
		return Result{}, "", err
	}
	// 执行节点在途产物走 allow-over：已准入任务不因配额/未开通丢结果，写后用量可暂时超额。
	if _, err := svc.PutPathAllowOverQuota(ctx, projectID, clean, "file", blob.Sha256, userID, 0); err != nil {
		return Result{}, "", err
	}
	return Result{Path: clean, MimeType: mime, MediaType: MediaTypeOf(mime), BlobID: blob.Sha256}, blob.Sha256, nil
}

// normalizeStorePath 归一相对路径并拒绝越界（worker 传入的路径同样是攻击面）。
func normalizeStorePath(rel string) (string, error) {
	clean := strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
	if clean == "" {
		return "", errors.New("canvasmedia: 路径为空")
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("canvasmedia: 路径不合法")
		}
	}
	return clean, nil
}

// MaterializeTaskURL 是统一任务（canvas_tasks）的链接产物入库入口。
func MaterializeTaskURL(
	ctx context.Context, db *gorm.DB, userID uint64,
	projectID, taskID, outputDir string, index int, mime, link string,
) (Result, error) {
	return MaterializeTaskURLKind(ctx, db, userID, projectID, taskID, outputDir, index, mime, link, "")
}

// MaterializeTaskURLKind 是带期望媒体大类的链接产物入库入口。
func MaterializeTaskURLKind(
	ctx context.Context, db *gorm.DB, userID uint64,
	projectID, taskID, outputDir string, index int, mime, link, kind string,
) (Result, error) {
	allowed := func() error { return ensureCanvasTaskAllowed(ctx, db, projectID, taskID) }
	src, err := artifactdelivery.Download(ctx, artifactdelivery.Options{
		Source:   link,
		Kind:     artifactdelivery.Kind(strings.ToLower(strings.TrimSpace(kind))),
		MimeHint: mime,
		MaxBytes: MaxArtifactBytes,
		Timeout:  artifactFetchTimeout,
		Allowed:  allowed,
	})
	if err != nil {
		return Result{}, mapDeliveryError(err)
	}
	defer src.Cleanup()
	meta := artifactdelivery.Meta{
		UserID: userID, ProjectID: projectID, TaskRef: taskID,
		OutputDir: outputDir, Index: index,
	}
	res, err := (artifactdelivery.ProjectBlobSink{DB: db}).PutFile(ctx, meta, src)
	if err != nil {
		return Result{}, mapDeliveryError(err)
	}
	return Result{
		Path: res.Path, MimeType: res.Mime,
		MediaType: MediaTypeOf(res.Mime), BlobID: res.BlobID,
	}, nil
}

func mapDeliveryError(err error) error {
	if err == nil {
		return nil
	}
	switch artifactdelivery.KindOf(err) {
	case artifactdelivery.ProjectGone:
		return errProjectGone
	case artifactdelivery.Cancelled:
		return context.Canceled
	}
	if artifactdelivery.ReasonOf(err) == "too_large" {
		return ErrTooLarge
	}
	return err
}

// SniffMime 在响应头缺失时按内容判定类型（CDN 常把 png/mp4 标成 octet-stream）。
func SniffMime(data []byte) string {
	if len(data) == 0 {
		return "application/octet-stream"
	}
	head := data
	if len(head) > 512 {
		head = head[:512]
	}
	ct := strings.TrimSpace(strings.Split(http.DetectContentType(head), ";")[0])
	if ct == "" {
		return "application/octet-stream"
	}
	return ct
}

// ErrTooLarge 单产物超上限（与桌面 512MB 一致）。
var ErrTooLarge = errors.New("canvasmedia: 产物超过单文件上限")

// artifactFetchTimeout 与平台产物转存一致：大视频允许 10 分钟。
const artifactFetchTimeout = 10 * time.Minute
