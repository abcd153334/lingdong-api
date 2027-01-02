package controller

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/apps/default/model"
	"lingdong-api/apps/default/service"
	"lingdong-api/internal/apicontract"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/httpx"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/siteurl"
	"lingdong-api/internal/pkg/storageerr"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/upload"
)

// WorksMeta 处理 GET /api/apps/:slug/works/meta。
func WorksMeta(c *gin.Context) {
	if _, ok := publicAppOf(c); !ok {
		return
	}
	respondCached(c, service.MetaOf(), apicontract.MustPublicPolicy("apps.works_meta").MaxAge)
}

// WorksList 处理 GET /api/apps/:slug/works（仅已通过审核）。
func WorksList(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	q := service.WorkListQuery{
		Category: strings.TrimSpace(c.Query("category")),
		Q:        strings.TrimSpace(c.Query("q")),
	}
	if raw := strings.TrimSpace(c.Query("page")); raw != "" {
		page, err := strconv.Atoi(raw)
		if err != nil || page < 1 {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		q.Page = page
	}
	if raw := strings.TrimSpace(c.Query("page_size")); raw != "" {
		size, err := strconv.Atoi(raw)
		if err != nil || size < 1 {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		q.PageSize = size
	}
	page, err := service.ListPublic(c.Request.Context(), db.DB, a.ID, a.Slug, q, siteurl.BrowserBase(c))
	if err != nil {
		failWork(c, err)
		return
	}
	respondCached(c, page, apicontract.MustPublicPolicy("apps.works_list").MaxAge)
}

// WorksDetail 处理 GET /api/apps/:slug/works/:wid（未通过审核按不存在）。
func WorksDetail(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	detail, err := service.DetailPublic(c.Request.Context(), db.DB, a.ID, a.Slug, c.Param("wid"), siteurl.BrowserBase(c))
	if err != nil {
		failWork(c, err)
		return
	}
	respondCached(c, detail, apicontract.MustPublicPolicy("apps.works_detail").MaxAge)
}

// WorksCoverAsset 处理 GET/HEAD /api/apps/:slug/works/:wid/assets/cover。
func WorksCoverAsset(c *gin.Context) {
	servePublicWorkAsset(c, "apps.works_asset_cover", model.WorkAssetCover)
}

// WorksVideoAsset 处理 GET/HEAD /api/apps/:slug/works/:wid/assets/video（支持 Range）。
func WorksVideoAsset(c *gin.Context) {
	servePublicWorkAsset(c, "apps.works_asset_video", model.WorkAssetVideo)
}

func servePublicWorkAsset(c *gin.Context, policyKey, kind string) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	asset, err := service.PublicAsset(c.Request.Context(), db.DB, a.ID, c.Param("wid"), kind)
	if err != nil {
		failWork(c, err)
		return
	}
	cacheControl := fmt.Sprintf("public, max-age=%d", apicontract.MustPublicPolicy(policyKey).MaxAge)
	if kind == model.WorkAssetCover {
		rawVariant := c.Query("variant")
		variant, present, valid := upload.ParsePreviewVariant(rawVariant)
		if !valid {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		if present && c.Query("download") != "1" && asset.SizeBytes <= 32<<20 &&
			strings.HasPrefix(strings.ToLower(asset.ContentType), "image/") &&
			!strings.Contains(strings.ToLower(asset.ContentType), "svg") {
			serveWorkCoverVariant(c, asset, cacheControl, variant)
			return
		}
	}
	serveWorkAssetFile(c, asset, cacheControl)
}

// serveWorkAssetFile 是作品封面/视频的**唯一**输出实现（公开面与管理端预览共用）。
//
// cacheControl 由调用方给定：公开面允许 CDN 缓存，管理端预览（含未过审内容）
// 必须是 private，不能进任何共享缓存。
//
// 响应头必须在对象读取成功后再写：旧实现在读对象前就设置了 ETag/Cache-Control，
// 对象缺失时的 503 会连同 `public, max-age=3600` 一起落盘缓存。
func serveWorkAssetFile(c *gin.Context, asset *model.WorkAsset, cacheControl string) {
	ref := storage.Ref{Backend: asset.StorageBackend, Bucket: asset.StorageBucket, Key: asset.StorageKey}
	etag := `"` + asset.SHA256 + `"`
	if httpx.ETagMatch(c.GetHeader("If-None-Match"), etag) {
		setWorkAssetCacheHeaders(c, etag, cacheControl)
		c.Status(http.StatusNotModified)
		c.Writer.WriteHeaderNow()
		return
	}
	contentType := asset.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	if c.Request.Method == http.MethodHead {
		// HEAD 也必须验证对象真实存在：只回 200 会让监控/CDN 认为资产可用，GET 却 404/503。
		if _, err := storage.HeadRef(c.Request.Context(), ref); err != nil {
			failWorkAsset(c, ref, err)
			return
		}
		setWorkAssetCacheHeaders(c, etag, cacheControl)
		c.Header("Content-Type", contentType)
		c.Header("Content-Length", strconv.FormatInt(asset.SizeBytes, 10))
		c.Status(http.StatusOK)
		return
	}

	start, length, partial := parseRange(c.GetHeader("Range"), asset.SizeBytes)
	if partial {
		rc, err := storage.OpenRangeRef(c.Request.Context(), ref, start, length)
		if err == nil {
			defer rc.Close()
			setWorkAssetCacheHeaders(c, etag, cacheControl)
			c.Header("Content-Type", contentType)
			c.Header("Content-Length", strconv.FormatInt(length, 10))
			c.Header("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, asset.SizeBytes))
			c.Status(http.StatusPartialContent)
			copyAsset(c, rc)
			return
		}
		// 只有「后端不支持区间」才退回整文件；对象缺失/鉴权/网络失败必须如实返回，
		// 否则会额外发起一次全量读取并把 404 伪装成 503。
		if !errors.Is(err, storage.ErrRangeUnsupported) {
			failWorkAsset(c, ref, err)
			return
		}
	}

	rc, size, err := storage.OpenRef(c.Request.Context(), ref)
	if err != nil {
		failWorkAsset(c, ref, err)
		return
	}
	defer rc.Close()
	if size <= 0 {
		size = asset.SizeBytes
	}
	setWorkAssetCacheHeaders(c, etag, cacheControl)
	c.Header("Content-Type", contentType)
	c.Header("Content-Length", strconv.FormatInt(size, 10))
	c.Status(http.StatusOK)
	copyAsset(c, rc)
}

// setWorkAssetCacheHeaders 只在确认对象可读（或 304 命中）后调用。
func setWorkAssetCacheHeaders(c *gin.Context, etag, cacheControl string) {
	c.Header("ETag", etag)
	c.Header("Cache-Control", cacheControl)
	// 所有成功分支都要声明可区间读：缺它时播放器会把资源当成不可 seek。
	c.Header("Accept-Ranges", "bytes")
}

// failWorkAsset 记录真实原因并把存储错误映射为准确状态码，错误响应禁止缓存。
func failWorkAsset(c *gin.Context, ref storage.Ref, err error) {
	log := logger.WithRequestID(c.GetString("request_id"))
	if errors.Is(err, storage.ErrObjectNotFound) {
		log.Warn("作品资产对象不存在",
			zap.String("backend", ref.Backend), zap.String("bucket", ref.Bucket), zap.String("key", ref.Key))
	} else {
		log.Error("作品资产读取失败",
			zap.String("backend", ref.Backend), zap.String("bucket", ref.Bucket),
			zap.String("key", ref.Key), zap.Error(err))
	}
	def, ok := storageerr.Def(err)
	if !ok {
		def = errs.Internal
	}
	c.Header("Cache-Control", "no-store")
	response.FailDef(c, def)
}

// copyAsset 把对象字节流写给客户端。
//
// 中断必须留日志：只 `_, _ = io.Copy` 时，上游/客户端任一环断开都表现为
// 「响应头正常、body 空或半截」，前端只看到视频加载失败，现场无从排查。
func copyAsset(c *gin.Context, rc io.Reader) (int64, error) {
	written, err := io.Copy(c.Writer, rc)
	if err != nil {
		logger.WithRequestID(c.GetString("request_id")).Warn("作品资产流式输出中断", zap.Error(err))
	}
	return written, err
}

// WorksDownload 处理 GET/HEAD /api/apps/:slug/works/:wid/download（项目包）。
// 支持 ETag/If-Range/Range 断点续传；仅无 Range 的完整 200 下载成功写完全部字节后累计 clone_count。
func WorksDownload(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	work, asset, err := service.DownloadProject(
		c.Request.Context(), db.DB, a.ID, c.Param("wid"), false,
	)
	if err != nil {
		failWork(c, err)
		return
	}
	ref := storage.Ref{Backend: asset.StorageBackend, Bucket: asset.StorageBucket, Key: asset.StorageKey}
	etag := `"` + asset.SHA256 + `"`
	disposition := attachmentDisposition(work.Title, work.ID+".zip")
	setDownloadHeaders := func() {
		c.Header("Content-Type", "application/zip")
		c.Header("Content-Disposition", disposition)
		c.Header("Cache-Control", "no-store")
		c.Header("Accept-Ranges", "bytes")
		c.Header("ETag", etag)
	}
	if c.Request.Method == http.MethodHead {
		if _, err := storage.HeadRef(c.Request.Context(), ref); err != nil {
			failWorkAsset(c, ref, err)
			return
		}
		setDownloadHeaders()
		c.Header("Content-Length", strconv.FormatInt(asset.SizeBytes, 10))
		c.Status(http.StatusOK)
		return
	}

	rangeHeader := strings.TrimSpace(c.GetHeader("Range"))
	if rangeHeader != "" {
		if ifRange := strings.TrimSpace(c.GetHeader("If-Range")); ifRange != "" && ifRange != etag {
			rangeHeader = ""
		}
	}
	if rangeHeader != "" {
		start, length, ok := parseRange(rangeHeader, asset.SizeBytes)
		if !ok {
			c.Header("Content-Range", fmt.Sprintf("bytes */%d", asset.SizeBytes))
			c.Header("Cache-Control", "no-store")
			c.Status(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		rc, err := storage.OpenRangeRef(c.Request.Context(), ref, start, length)
		if err == nil {
			defer rc.Close()
			setDownloadHeaders()
			c.Header("Content-Length", strconv.FormatInt(length, 10))
			c.Header("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, asset.SizeBytes))
			c.Status(http.StatusPartialContent)
			_, _ = copyAsset(c, rc)
			return
		}
		// 只有后端不支持 Range 才回落完整 200；对象缺失等错误如实映射。
		if !errors.Is(err, storage.ErrRangeUnsupported) {
			failWorkAsset(c, ref, err)
			return
		}
	}

	rc, size, err := storage.OpenRef(c.Request.Context(), ref)
	if err != nil {
		failWorkAsset(c, ref, err)
		return
	}
	defer rc.Close()
	if size <= 0 {
		size = asset.SizeBytes
	}
	setDownloadHeaders()
	c.Header("Content-Length", strconv.FormatInt(asset.SizeBytes, 10))
	c.Status(http.StatusOK)
	written, copyErr := copyAsset(c, rc)
	if copyErr == nil && written == asset.SizeBytes {
		if err := service.IncrementCloneCountTx(db.DB.WithContext(c.Request.Context()), a.ID, work.ID); err != nil {
			logger.WithRequestID(c.GetString("request_id")).Warn("作品下载计数失败", zap.Error(err))
		}
	}
}

// attachmentDisposition 同时给 ASCII 回退与 RFC 5987 中文名。
func attachmentDisposition(title, fallback string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 32 || r > 126 || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, fallback)
	if ascii == "" {
		ascii = "work.zip"
	}
	encoded := strings.ReplaceAll(url.QueryEscape(title), "+", "%20")
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, encoded)
}

// failWork 把 works 域错误映射为平台信封。
//
// 映射本体在 `service.WorkErrDef`（画布「从工作区发布」端点共用同一份）；
// 这里只负责「未映射错误必须留日志」这条兜底。
func failWork(c *gin.Context, err error) {
	if errors.Is(err, context.Canceled) {
		// 客户端主动断开/取消不是服务端错误：不再写响应，也不落 ERROR 日志。
		c.Abort()
		return
	}
	if def := service.WorkErrDef(err); def != errs.Internal {
		response.FailDef(c, def)
		return
	}
	// 未映射错误（存储写入失败、DB 错误等）必须留日志：只回 500 会让现场无从排查。
	logger.WithRequestID(c.GetString("request_id")).Error("作品域未映射错误", zap.Error(err))
	response.FailDef(c, errs.Internal)
}

// serveWorkCoverVariant 作品封面预览变体：沿用公开策略缓存时长（URL 无版本，不设 immutable）；
// 304 在读对象/编码前判定；源过大/解码失败/不放大 passthrough 原字节并带协商头。
func serveWorkCoverVariant(c *gin.Context, asset *model.WorkAsset, cacheControl, variant string) {
	ref := storage.Ref{Backend: asset.StorageBackend, Bucket: asset.StorageBucket, Key: asset.StorageKey}
	etag := upload.PreviewETag(asset.SHA256, variant)
	upload.WritePreviewHeaders(c.Writer.Header(), variant)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("ETag", etag)
	c.Header("Cache-Control", cacheControl)
	if match := c.GetHeader("If-None-Match"); httpx.ETagMatch(match, etag) {
		c.Status(http.StatusNotModified)
		return
	}
	rc, _, err := storage.OpenRef(c.Request.Context(), ref)
	if err != nil {
		failWorkAsset(c, ref, err)
		return
	}
	defer rc.Close()
	raw, readErr := io.ReadAll(io.LimitReader(rc, 32<<20))
	if readErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	out, outMIME, passthrough, _ := upload.RenderPreviewVariant(raw, asset.ContentType, variant)
	c.Header("Content-Disposition", "inline")
	if passthrough || len(out) == 0 {
		c.Header("Content-Type", asset.ContentType)
		c.Header("Content-Length", strconv.Itoa(len(raw)))
		c.Status(http.StatusOK)
		if c.Request.Method != http.MethodHead {
			_, _ = c.Writer.Write(raw)
		}
		return
	}
	c.Header("Content-Type", outMIME)
	c.Header("Content-Length", strconv.Itoa(len(out)))
	c.Status(http.StatusOK)
	if c.Request.Method != http.MethodHead {
		_, _ = c.Writer.Write(out)
	}
}
