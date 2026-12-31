// Package artifactdelivery 是产物下载与交付的唯一管线。
//
// 职责边界：
//   - 解析上游来源（http(s)、协议相对地址、平台能力 URL、data URL）；
//   - 流式下载到临时文件并按实际字节计数/计算 sha256，不把 Content-Length 当准入条件；
//   - 统一校验 MIME 与媒体模态，拒绝错误页/跨模态内容；
//   - 输出明确错误分类，由任务层决定重试或失败；
//   - 通过 Sink 写入平台 files 或项目 blobs。
package artifactdelivery

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"lingdong-api/internal/pkg/mediaurl"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/pkg/ssrf"
	"lingdong-api/internal/service/storage"
)

// Kind 是期望的产物媒体大类；空值表示任意合法媒体（仍拒绝错误页）。
type Kind string

const (
	KindAny   Kind = ""
	KindImage Kind = "image"
	KindVideo Kind = "video"
	KindAudio Kind = "audio"
	KindText  Kind = "text"
)

const (
	defaultTimeout      = 10 * time.Minute
	defaultMaxBytes     = 512 << 20
	defaultMaxRedirects = 3
)

// 测试可替换的网络策略/客户端（生产默认走 ssrf 公网校验与有限重定向客户端）。
var (
	validateURL = ssrf.ValidatePublicURLResolved
	clientFor   = ssrf.SafeClientWithRedirects
)

// ErrorKind 是交付失败的稳定分类，任务层据此决定重试/失败/告警。
type ErrorKind string

const (
	SourceTransient  ErrorKind = "source_transient"
	SourcePermanent  ErrorKind = "source_permanent"
	StorageTransient ErrorKind = "storage_transient"
	StorageConfig    ErrorKind = "storage_config"
	StoragePermanent ErrorKind = "storage_permanent"
	ProjectGone      ErrorKind = "project_gone"
	Cancelled        ErrorKind = "cancelled"
)

// DeliveryError 携带分类、阶段与有限原因标签（不带上游 URL/query）。
type DeliveryError struct {
	Kind   ErrorKind
	Op     string
	Reason string
	Status int
	Err    error
}

func (e *DeliveryError) Error() string {
	if e == nil {
		return ""
	}
	msg := e.Op
	if e.Reason != "" {
		msg += ": " + e.Reason
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

func (e *DeliveryError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// KindOf 返回错误分类；未知错误按可重试的网络/存储抖动处理，避免误判成永久失败。
func KindOf(err error) ErrorKind {
	if err == nil {
		return ""
	}
	var de *DeliveryError
	if errors.As(err, &de) {
		return de.Kind
	}
	if errors.Is(err, context.Canceled) {
		return Cancelled
	}
	return SourceTransient
}

// ReasonOf 返回有限原因标签。
func ReasonOf(err error) string {
	var de *DeliveryError
	if errors.As(err, &de) && de.Reason != "" {
		return de.Reason
	}
	if err == nil {
		return ""
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	return "error"
}

// IsRetryable 判断是否应保持任务可重试。
func IsRetryable(err error) bool {
	switch KindOf(err) {
	case SourceTransient, StorageTransient, StorageConfig:
		return true
	default:
		return false
	}
}

// IsPermanentSource 判断是否属于上游源永久失败。
func IsPermanentSource(err error) bool {
	return KindOf(err) == SourcePermanent
}

// IsPermanent 判断是否不应再重试。
func IsPermanent(err error) bool {
	switch KindOf(err) {
	case SourcePermanent, StoragePermanent, ProjectGone, Cancelled:
		return true
	default:
		return false
	}
}

func deliveryErr(kind ErrorKind, op, reason string, status int, err error) error {
	return &DeliveryError{Kind: kind, Op: op, Reason: reason, Status: status, Err: err}
}

// RecordFailure 记录统一交付失败指标（标签值全部有限，不含上游地址）。
func RecordFailure(stage string, err error) {
	if stage == "" {
		stage = "deliver"
	}
	metrics.Inc(metrics.NameArtifactDeliveryFailures,
		"stage", stage,
		"kind", string(KindOf(err)),
		"reason", ReasonOf(err))
}

// ClassifyStorageError 把存储层错误映射为交付分类。
func ClassifyStorageError(err error) error {
	if err == nil {
		return nil
	}
	var de *DeliveryError
	if errors.As(err, &de) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return deliveryErr(Cancelled, "storage", "cancelled", 0, err)
	}
	switch {
	case errors.Is(err, storage.ErrNotConfigured),
		errors.Is(err, storage.ErrBackendGone),
		errors.Is(err, storage.ErrBackendMissing),
		errors.Is(err, storage.ErrBucketMissing):
		return deliveryErr(StorageConfig, "storage", "not_configured", 0, err)
	case errors.Is(err, storage.ErrNeedLength),
		errors.Is(err, storage.ErrInvalidKey):
		return deliveryErr(StoragePermanent, "storage", "invalid_request", 0, err)
	case storage.IsTimeout(err):
		return deliveryErr(StorageTransient, "storage", "timeout", 0, err)
	case errors.Is(err, storage.ErrUnavailable):
		return deliveryErr(StorageTransient, "storage", "unavailable", 0, err)
	}
	return deliveryErr(StorageTransient, "storage", "error", 0, err)
}

// Downloaded 是已落临时文件的下载结果；调用方必须在用完后 Cleanup。
type Downloaded struct {
	TempPath string
	Size     int64
	Sha256   string
	Mime     string
}

// Cleanup 删除临时文件。
func (d Downloaded) Cleanup() {
	if strings.TrimSpace(d.TempPath) != "" {
		_ = os.Remove(d.TempPath)
	}
}

// Options 是统一下载参数。
type Options struct {
	Source       string
	Kind         Kind
	MimeHint     string
	MaxBytes     int64
	Timeout      time.Duration
	MaxRedirects int
	// Allowed 在真正发起下载前与下载完成后各调用一次，用于项目/任务状态守卫。
	Allowed func() error
}

// Download 解析来源并流式下载到临时文件。
func Download(ctx context.Context, opts Options) (Downloaded, error) {
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = defaultMaxBytes
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	if opts.MaxRedirects <= 0 {
		opts.MaxRedirects = defaultMaxRedirects
	}
	src := strings.TrimSpace(opts.Source)
	if src == "" {
		return Downloaded{}, deliveryErr(SourcePermanent, "download", "empty_source", 0, nil)
	}
	if strings.HasPrefix(strings.ToLower(src), "data:") {
		if opts.Allowed != nil {
			if err := opts.Allowed(); err != nil {
				return Downloaded{}, classifyAllowed(err)
			}
		}
		raw, dataMime, err := DecodeDataURL(src)
		if err != nil {
			return Downloaded{}, deliveryErr(SourcePermanent, "download", "bad_data_url", 0, err)
		}
		if int64(len(raw)) > opts.MaxBytes {
			return Downloaded{}, deliveryErr(SourcePermanent, "download", "too_large", 0, nil)
		}
		d, err := writeTemp(raw, dataMime, opts)
		if err != nil {
			return Downloaded{}, err
		}
		if opts.Allowed != nil {
			if err := opts.Allowed(); err != nil {
				d.Cleanup()
				return Downloaded{}, classifyAllowed(err)
			}
		}
		return d, nil
	}
	if strings.HasPrefix(src, "//") {
		src = "https:" + src
	}
	if upstream, ok := UnwrapPlatformMediaURL(src); ok {
		src = upstream
	}
	parsed, err := url.Parse(src)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return Downloaded{}, deliveryErr(SourcePermanent, "download", "bad_source", 0, err)
	}
	if err := validateURL(ctx, src); err != nil {
		return Downloaded{}, deliveryErr(SourcePermanent, "download", "blocked_host", 0,
			fmt.Errorf("产物地址被安全策略拒绝（%s）", hostOf(src)))
	}
	if opts.Allowed != nil {
		if err := opts.Allowed(); err != nil {
			return Downloaded{}, classifyAllowed(err)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return Downloaded{}, deliveryErr(SourcePermanent, "download", "bad_request", 0, err)
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := clientFor(opts.Timeout, opts.MaxRedirects).Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Downloaded{}, deliveryErr(Cancelled, "download", "cancelled", 0, err)
		}
		if isPolicyError(err) {
			return Downloaded{}, deliveryErr(SourcePermanent, "download", "blocked_redirect", 0, err)
		}
		return Downloaded{}, deliveryErr(SourceTransient, "download", "network", 0, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		kind := SourcePermanent
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout ||
			resp.StatusCode == http.StatusTooEarly || resp.StatusCode == http.StatusTooManyRequests {
			kind = SourceTransient
		}
		return Downloaded{}, deliveryErr(kind, "download", fmt.Sprintf("http_%d", resp.StatusCode), resp.StatusCode, nil)
	}
	if resp.ContentLength > opts.MaxBytes {
		return Downloaded{}, deliveryErr(SourcePermanent, "download", "too_large", resp.StatusCode, nil)
	}

	var body io.Reader = resp.Body
	encoding := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	compressed := false
	switch encoding {
	case "", "identity":
	case "gzip":
		compressed = true
		gr, gerr := gzip.NewReader(resp.Body)
		if gerr != nil {
			return Downloaded{}, deliveryErr(SourceTransient, "download", "gzip", resp.StatusCode, gerr)
		}
		defer gr.Close()
		body = gr
	default:
		return Downloaded{}, deliveryErr(SourcePermanent, "download", "unsupported_encoding", resp.StatusCode, nil)
	}

	tmp, err := os.CreateTemp("", "ld-artifact-*")
	if err != nil {
		return Downloaded{}, deliveryErr(StorageTransient, "download", "temp_file", 0, err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	hasher := sha256.New()
	prefix := &prefixWriter{limit: 512}
	written, copyErr := io.Copy(io.MultiWriter(tmp, hasher, prefix), io.LimitReader(body, opts.MaxBytes+1))
	if copyErr != nil {
		cleanup()
		if errors.Is(copyErr, context.Canceled) || errors.Is(copyErr, context.DeadlineExceeded) {
			return Downloaded{}, deliveryErr(Cancelled, "download", "cancelled", 0, copyErr)
		}
		return Downloaded{}, deliveryErr(SourceTransient, "download", "read_body", 0, copyErr)
	}
	if written > opts.MaxBytes {
		cleanup()
		return Downloaded{}, deliveryErr(SourcePermanent, "download", "too_large", 0, nil)
	}
	if written == 0 {
		cleanup()
		return Downloaded{}, deliveryErr(SourcePermanent, "download", "empty", 0, nil)
	}
	if !compressed && resp.ContentLength > 0 && written != resp.ContentLength {
		cleanup()
		return Downloaded{}, deliveryErr(SourceTransient, "download", "incomplete", 0, nil)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return Downloaded{}, deliveryErr(StorageTransient, "download", "temp_file", 0, err)
	}
	mime, mErr := resolveMime(resp.Header.Get("Content-Type"), opts.MimeHint, prefix.Bytes())
	if mErr == nil {
		mErr = ValidateKind(mime, opts.Kind)
	}
	if mErr != nil {
		_ = os.Remove(tmpName)
		return Downloaded{}, mErr
	}
	if opts.Allowed != nil {
		if err := opts.Allowed(); err != nil {
			_ = os.Remove(tmpName)
			return Downloaded{}, classifyAllowed(err)
		}
	}
	return Downloaded{
		TempPath: tmpName,
		Size:     written,
		Sha256:   hex.EncodeToString(hasher.Sum(nil)),
		Mime:     mime,
	}, nil
}

func classifyAllowed(err error) error {
	var de *DeliveryError
	if errors.As(err, &de) {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return deliveryErr(Cancelled, "guard", "cancelled", 0, err)
	}
	return deliveryErr(ProjectGone, "guard", "project_gone", 0, err)
}

func isPolicyError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "ssrf") || strings.Contains(s, "重定向") ||
		strings.Contains(s, "私网") || strings.Contains(s, "禁止") || strings.Contains(s, "拒绝")
}

func writeTemp(raw []byte, mimeHint string, opts Options) (Downloaded, error) {
	tmp, err := os.CreateTemp("", "ld-artifact-*")
	if err != nil {
		return Downloaded{}, deliveryErr(StorageTransient, "download", "temp_file", 0, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return Downloaded{}, deliveryErr(StorageTransient, "download", "temp_file", 0, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return Downloaded{}, deliveryErr(StorageTransient, "download", "temp_file", 0, err)
	}
	head := raw
	if len(head) > 512 {
		head = head[:512]
	}
	mime, err := resolveMime(mimeHint, opts.MimeHint, head)
	if err == nil {
		err = ValidateKind(mime, opts.Kind)
	}
	if err != nil {
		_ = os.Remove(tmpName)
		return Downloaded{}, err
	}
	sum := sha256.Sum256(raw)
	return Downloaded{TempPath: tmpName, Size: int64(len(raw)), Sha256: hex.EncodeToString(sum[:]), Mime: mime}, nil
}

type prefixWriter struct {
	buf   bytes.Buffer
	limit int
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	if p.buf.Len() < p.limit {
		remain := p.limit - p.buf.Len()
		if len(b) > remain {
			p.buf.Write(b[:remain])
		} else {
			p.buf.Write(b)
		}
	}
	return len(b), nil
}

func (p *prefixWriter) Bytes() []byte { return p.buf.Bytes() }

// UnwrapPlatformMediaURL 把平台能力 URL（/v1/media/<token>）还原为上游直链。
func UnwrapPlatformMediaURL(link string) (string, bool) {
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

// DecodeDataURL 解析 `data:[<mime>][;base64],<payload>`。
func DecodeDataURL(link string) ([]byte, string, error) {
	rest := link[len("data:"):]
	meta, payload, found := strings.Cut(rest, ",")
	if !found {
		return nil, "", errors.New("artifactdelivery: data URL 缺少数据段")
	}
	mime := strings.TrimSpace(strings.Split(meta, ";")[0])
	if strings.Contains(strings.ToLower(meta), ";base64") {
		raw, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(payload, "="))
			if err != nil {
				return nil, "", fmt.Errorf("artifactdelivery: data URL base64 解码失败: %w", err)
			}
		}
		return raw, mime, nil
	}
	raw, err := url.PathUnescape(payload)
	if err != nil {
		return nil, "", fmt.Errorf("artifactdelivery: data URL 解码失败: %w", err)
	}
	return []byte(raw), mime, nil
}

func hostOf(link string) string {
	if parsed, err := url.Parse(link); err == nil && parsed.Hostname() != "" {
		return parsed.Hostname()
	}
	return "未知主机"
}

func baseMime(raw string) string {
	return strings.ToLower(strings.TrimSpace(strings.Split(raw, ";")[0]))
}

func isErrorPageMime(mime string) bool {
	switch baseMime(mime) {
	case "text/html", "application/xhtml+xml", "application/json", "text/xml",
		"application/xml", "application/javascript", "text/javascript":
		return true
	default:
		return false
	}
}

func kindOfMime(mime string) Kind {
	base := baseMime(mime)
	switch {
	case strings.HasPrefix(base, "image/"):
		return KindImage
	case strings.HasPrefix(base, "video/"):
		return KindVideo
	case strings.HasPrefix(base, "audio/"):
		return KindAudio
	case strings.HasPrefix(base, "text/"):
		return KindText
	default:
		return ""
	}
}

func resolveMime(declared, hint string, head []byte) (string, error) {
	declared = baseMime(declared)
	hint = baseMime(hint)
	if isErrorPageMime(declared) {
		return "", deliveryErr(SourcePermanent, "download", "error_page", 0, nil)
	}
	mime := declared
	if mime == "" || mime == "application/octet-stream" {
		sniff := baseMime(http.DetectContentType(head))
		if sniff != "" && sniff != "application/octet-stream" {
			mime = sniff
		}
	}
	if isErrorPageMime(mime) {
		return "", deliveryErr(SourcePermanent, "download", "error_page", 0, nil)
	}
	if mime == "" || mime == "application/octet-stream" {
		if hint != "" && hint != "application/octet-stream" {
			mime = hint
		} else {
			mime = "application/octet-stream"
		}
	}
	return mime, nil
}

// ValidateKind 校验 MIME 是否符合期望媒体大类；错误页与跨模态一律拒绝。
func ValidateKind(mime string, want Kind) error {
	if isErrorPageMime(mime) {
		return deliveryErr(SourcePermanent, "validate", "error_page", 0, nil)
	}
	if want == KindAny || want == "" {
		return nil
	}
	actual := kindOfMime(mime)
	if actual == "" {
		// CDN 常把未知媒体标成 octet-stream：无更明确类型时放行，避免误杀合法二进制。
		if baseMime(mime) == "application/octet-stream" {
			return nil
		}
		return deliveryErr(SourcePermanent, "validate", "unknown_mime", 0, nil)
	}
	if actual != want {
		return deliveryErr(SourcePermanent, "validate", "mime_mismatch", 0, nil)
	}
	return nil
}

// MimeOf 返回 MIME 的基础类型（不含参数）。
func MimeOf(raw string) string { return baseMime(raw) }

// ArtifactPath 与桌面 materializer 逐字一致：`<outputDir>/<taskId>-<index+1><ext>`。
func ArtifactPath(outputDir, taskID string, index int, mime string) string {
	dir := strings.Trim(strings.ReplaceAll(outputDir, "\\", "/"), "/")
	if dir == "" {
		dir = "assets/generated"
	}
	return fmt.Sprintf("%s/%s-%d%s", dir, taskID, index+1, ExtensionForMime(mime))
}

// ExtensionForMime 是产物后缀的唯一映射（与桌面 extensionForMime 同表）。
func ExtensionForMime(mime string) string {
	switch baseMime(mime) {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/avif":
		return ".avif"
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
	case "audio/flac":
		return ".flac"
	case "text/plain":
		return ".txt"
	default:
		return ".bin"
	}
}

// ArtifactNameWithExt 由产物链接推导文件名，缺扩展名时按 MIME 补后缀。
func ArtifactNameWithExt(link string, taskID uint64, mime string) string {
	name := fmt.Sprintf("task-%d", taskID)
	if u, err := url.Parse(link); err == nil {
		if base := path.Base(u.Path); base != "" && base != "/" && base != "." {
			name = base
		}
	}
	if len(name) > 255 {
		name = name[:255]
	}
	if path.Ext(name) != "" {
		return name
	}
	if ext := ExtensionForMime(mime); ext != "" && ext != ".bin" {
		base := name
		if len(base)+len(ext) > 255 {
			base = base[:255-len(ext)]
		}
		return base + ext
	}
	return name
}

// PlatformFileKey 返回平台 files 产物对象 key：一律 artifacts/{uid}/{tid}/{idx}。
func PlatformFileKey(userID, taskID uint64, index int) string {
	return fmt.Sprintf("artifacts/%d/%d/%d", userID, taskID, index)
}
