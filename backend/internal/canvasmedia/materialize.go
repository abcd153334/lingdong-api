package canvasmedia

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/mediaurl"
	"lingdong-api/internal/pkg/ssrf"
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

// ArtifactPath 与桌面 `canvas-artifact-materializer.ts:517` 逐字一致：
// `<outputDir>/<taskId>-<index+1><ext>`（**1 基**，不是 0 基）。
func ArtifactPath(outputDir, taskID string, index int, mime string) string {
	dir := strings.Trim(strings.ReplaceAll(outputDir, "\\", "/"), "/")
	if dir == "" {
		dir = "assets/generated"
	}
	return fmt.Sprintf("%s/%s-%d%s", dir, taskID, index+1, ExtensionForMime(mime))
}

// ExtensionForMime 是产物后缀的唯一映射（与桌面 `extensionForMime` 同表）。
func ExtensionForMime(mime string) string {
	switch strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0])) {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "video/mp4":
		return ".mp4"
	case "video/webm":
		return ".webm"
	case "video/quicktime":
		return ".mov"
	case "audio/mpeg", "audio/mp3":
		return ".mp3"
	case "audio/wav", "audio/x-wav":
		return ".wav"
	case "audio/ogg":
		return ".ogg"
	case "audio/mp4", "audio/m4a":
		return ".m4a"
	default:
		return ".bin"
	}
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

// RegisterBlob 把产物字节写入不可变 blob（sha256 内容寻址），返回 blob 标识。
//
// 写失败只告警并返回空标识，不改变产物入库结果（调用方按 BlobID 空值跳过投影）。
func RegisterBlob(ctx context.Context, db *gorm.DB, ownerID uint64, data []byte, mime string) string {
	if len(data) == 0 || int64(len(data)) > MaxArtifactBytes {
		return ""
	}
	blob, err := blobs.NewService(db).Put(ctx, ownerID, bytes.NewReader(data), int64(len(data)), mime, "canvas-task")
	if err != nil {
		logger.L().Warn("画布产物写入不可变 blob 失败", zap.String("mime", mime), zap.Error(err))
		return ""
	}
	return blob.Sha256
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
		return Result{}, &artifactStoreError{err: err}
	}
	return Result{Path: rel, MimeType: mime, MediaType: MediaTypeOf(mime), BlobID: blob.Sha256}, nil
}

// artifactHTTPError 是产物下载的非 2xx 响应，携带状态码供重试分类。
type artifactHTTPError struct {
	status int
	msg    string
}

func (e *artifactHTTPError) Error() string { return e.msg }

// artifactStoreError 是产物写入存储的失败（可能是瞬时抖动），与确定性参数错误区分。
type artifactStoreError struct{ err error }

func (e *artifactStoreError) Error() string { return "写入产物失败: " + e.err.Error() }
func (e *artifactStoreError) Unwrap() error { return e.err }

// IsTransientArtifactError 判断产物入库错误是否值得短重试：网络抖动、上游 5xx/限流、存储瞬时失败。
// 安全策略拒绝、长度未知、超上限、项目已删除等确定性错误不重试。
func IsTransientArtifactError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errProjectGone) || errors.Is(err, ErrTooLarge) {
		return false
	}
	var httpErr *artifactHTTPError
	if errors.As(err, &httpErr) {
		return httpErr.status >= 500 || httpErr.status == http.StatusRequestTimeout || httpErr.status == http.StatusTooManyRequests
	}
	var storeErr *artifactStoreError
	if errors.As(err, &storeErr) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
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
	if _, err := svc.PutPath(ctx, projectID, clean, "file", blob.Sha256, userID, 0); err != nil {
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
	return materializeURLAt(ctx, db, userID, projectID, taskID, outputDir, index, mime, link, func() error {
		return ensureCanvasTaskAllowed(ctx, db, projectID, taskID)
	})
}

// materializeURLAt 是链接产物入库的共用实现；下载前校验一次项目/任务状态。
func materializeURLAt(
	ctx context.Context, db *gorm.DB, userID uint64,
	projectID, taskID, outputDir string, index int, mime, link string, allowed func() error,
) (Result, error) {
	link = strings.TrimSpace(link)
	// 平台能力 URL（`/v1/media/<token>`）在本地/内网部署下指向回环或私网，
	// 直接下载必然被公网策略拒绝；验签还原成上游直链再下载（mediaurl 是唯一签名/验签点）。
	if upstream, ok := unwrapPlatformMediaURL(link); ok {
		link = upstream
	}
	// 上游把内联图片塞进 url 字段（data: URL）时没有可下载的地址，直接解码入库。
	if strings.HasPrefix(strings.ToLower(link), "data:") {
		if allowed != nil {
			if err := allowed(); err != nil {
				return Result{}, err
			}
		}
		data, dataMime, err := decodeDataURL(link)
		if err != nil {
			return Result{}, err
		}
		if strings.TrimSpace(mime) == "" || mime == "application/octet-stream" {
			mime = dataMime
		}
		if int64(len(data)) > MaxArtifactBytes {
			return Result{}, ErrTooLarge
		}
		return materializeBytesAt(ctx, db, userID, projectID, taskID, outputDir, index, mime, data)
	}
	if err := ssrf.ValidatePublicURLResolved(ctx, link); err != nil {
		// 只记主机与原因：query/路径可能带签名凭据，不能进日志与 lastError。
		logger.L().Warn("画布产物地址被安全策略拒绝",
			zap.String("host", hostOf(link)),
			zap.String("reason", err.Error()),
			zap.String("task_id", taskID))
		return Result{}, fmt.Errorf("产物地址被安全策略拒绝（%s）", hostOf(link))
	}
	// 下载前校验项目/任务状态：链接校验可能耗时，期间项目可能已被删除。
	if allowed != nil {
		if err := allowed(); err != nil {
			return Result{}, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return Result{}, err
	}
	resp, err := ssrf.SafeClientWithRedirects(artifactFetchTimeout, maxArtifactRedirects).Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return Result{}, &artifactHTTPError{status: resp.StatusCode, msg: fmt.Sprintf("下载产物失败：HTTP %d", resp.StatusCode)}
	}
	if resp.ContentLength <= 0 {
		return Result{}, errors.New("产物长度未知，无法入库")
	}
	if resp.ContentLength > MaxArtifactBytes {
		return Result{}, ErrTooLarge
	}
	if strings.TrimSpace(mime) == "" || mime == "application/octet-stream" {
		mime = strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxArtifactBytes))
	if err != nil {
		return Result{}, fmt.Errorf("读取产物失败: %w", err)
	}
	return materializeBytesAt(ctx, db, userID, projectID, taskID, outputDir, index, mime, raw)
}

// maxArtifactRedirects 与桌面 guarded-fetch 的 MAX_DOWNLOAD_REDIRECTS 一致。
const maxArtifactRedirects = 3

// unwrapPlatformMediaURL 把平台自己的能力 URL 还原成上游直链；不是能力 URL 或验签失败返回 false。
func unwrapPlatformMediaURL(link string) (string, bool) {
	idx := strings.Index(link, mediaurl.PathPrefix)
	if idx < 0 {
		return "", false
	}
	token := link[idx+len(mediaurl.PathPrefix):]
	if cut := strings.IndexAny(token, "?#"); cut >= 0 {
		token = token[:cut]
	}
	if token == "" {
		return "", false
	}
	upstream, err := mediaurl.Verify(token)
	if err != nil {
		return "", false
	}
	return upstream, true
}

// decodeDataURL 解析 `data:[<mime>][;base64],<payload>`。
func decodeDataURL(link string) ([]byte, string, error) {
	rest := link[len("data:"):]
	meta, payload, found := strings.Cut(rest, ",")
	if !found {
		return nil, "", errors.New("canvasmedia: data URL 缺少数据段")
	}
	mime := strings.TrimSpace(strings.Split(meta, ";")[0])
	if strings.Contains(strings.ToLower(meta), ";base64") {
		raw, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			// 上游常给无填充 base64：退到 Raw 编码再试一次。
			raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(payload, "="))
			if err != nil {
				return nil, "", fmt.Errorf("canvasmedia: data URL base64 解码失败: %w", err)
			}
		}
		return raw, mime, nil
	}
	raw, err := url.PathUnescape(payload)
	if err != nil {
		return nil, "", fmt.Errorf("canvasmedia: data URL 解码失败: %w", err)
	}
	return []byte(raw), mime, nil
}

// hostOf 只取主机名（用于日志与报错）：不带路径、query 与内嵌凭据。
func hostOf(link string) string {
	if parsed, err := url.Parse(link); err == nil && parsed.Hostname() != "" {
		return parsed.Hostname()
	}
	return "未知主机"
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
