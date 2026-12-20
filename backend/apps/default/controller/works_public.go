package controller

import (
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
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/siteurl"
	"lingdong-api/internal/service/storage"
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
	serveWorkAssetFile(c, asset, cacheControl)
}

// serveWorkAssetFile 是作品封面/视频的**唯一**输出实现（公开面与管理端预览共用）。
//
// cacheControl 由调用方给定：公开面允许 CDN 缓存，管理端预览（含未过审内容）
// 必须是 private，不能进任何共享缓存。
func serveWorkAssetFile(c *gin.Context, asset *model.WorkAsset, cacheControl string) {
	ref := storage.Ref{Backend: asset.StorageBackend, Bucket: asset.StorageBucket, Key: asset.StorageKey}
	etag := `"` + asset.SHA256 + `"`
	if match := strings.TrimSpace(c.GetHeader("If-None-Match")); match != "" && match == etag {
		c.Status(http.StatusNotModified)
		return
	}
	c.Header("ETag", etag)
	c.Header("Cache-Control", cacheControl)
	// 所有分支都要声明可区间读：缺它时播放器会把资源当成不可 seek，
	// 表现为「能播但拖不动」或直接放弃加载（mp4 的 moov 在尾部时更明显）。
	c.Header("Accept-Ranges", "bytes")
	contentType := asset.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	start, length, partial := parseRange(c.GetHeader("Range"), asset.SizeBytes)
	if partial {
		if rc, err := storage.OpenRangeRef(c.Request.Context(), ref, start, length); err == nil {
			defer rc.Close()
			c.Header("Content-Type", contentType)
			c.Header("Content-Length", strconv.FormatInt(length, 10))
			c.Header("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, asset.SizeBytes))
			c.Status(http.StatusPartialContent)
			copyAsset(c, rc)
			return
		}
	}

	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", contentType)
		c.Header("Content-Length", strconv.FormatInt(asset.SizeBytes, 10))
		c.Status(http.StatusOK)
		return
	}
	rc, size, err := storage.OpenRef(c.Request.Context(), ref)
	if err != nil {
		response.FailDef(c, errs.StorageUnavailable)
		return
	}
	defer rc.Close()
	c.Header("Content-Type", contentType)
	c.Header("Content-Length", strconv.FormatInt(size, 10))
	c.Status(http.StatusOK)
	copyAsset(c, rc)
}

// copyAsset 把对象字节流写给客户端。
//
// 中断必须留日志：只 `_, _ = io.Copy` 时，上游/客户端任一环断开都表现为
// 「响应头正常、body 空或半截」，前端只看到视频加载失败，现场无从排查。
func copyAsset(c *gin.Context, rc io.Reader) {
	if _, err := io.Copy(c.Writer, rc); err != nil {
		logger.WithRequestID(c.GetString("request_id")).Warn("作品资产流式输出中断", zap.Error(err))
	}
}

// WorksDownload 处理 GET/HEAD /api/apps/:slug/works/:wid/download（项目包）。
func WorksDownload(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	work, asset, err := service.DownloadProject(
		c.Request.Context(), db.DB, a.ID, c.Param("wid"), c.Request.Method != http.MethodHead,
	)
	if err != nil {
		failWork(c, err)
		return
	}
	ref := storage.Ref{Backend: asset.StorageBackend, Bucket: asset.StorageBucket, Key: asset.StorageKey}
	c.Header("Content-Type", "application/zip")
	c.Header("Content-Length", strconv.FormatInt(asset.SizeBytes, 10))
	c.Header("Content-Disposition", attachmentDisposition(work.Title, work.ID+".zip"))
	c.Header("Cache-Control", "no-store")
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		return
	}
	rc, _, err := storage.OpenRef(c.Request.Context(), ref)
	if err != nil {
		response.FailDef(c, errs.StorageUnavailable)
		return
	}
	defer rc.Close()
	c.Status(http.StatusOK)
	copyAsset(c, rc)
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
	if def := service.WorkErrDef(err); def != errs.Internal {
		response.FailDef(c, def)
		return
	}
	// 未映射错误（存储写入失败、DB 错误等）必须留日志：只回 500 会让现场无从排查。
	logger.WithRequestID(c.GetString("request_id")).Error("作品域未映射错误", zap.Error(err))
	response.FailDef(c, errs.Internal)
}
