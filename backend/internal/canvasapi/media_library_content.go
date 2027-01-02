package canvasapi

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/httpx"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/upload"
)

// mediaLibraryContent GET|HEAD /media-library/:id/content
//
// 素材字节的唯一出口：鉴权 + 归属校验后读长期存储，Range/206 透传（复用 `parseRange`
// 与 `contentRange`）。**绝不下发 `/sf/` 直链或云存储地址**：直链无鉴权、永不过期。
//
// 长期文件不存在/历史已过期一律 410（与 `serveAsset` 一致）：前端据此显示「素材已过期」占位。
// 素材库新上传的长期文件为永久保存（哨兵 expires_at），只有历史已过期存量会命中该分支。
func mediaLibraryContent(c *gin.Context) {
	uid := c.GetUint64("user_id")
	ctx := c.Request.Context()
	var row model.CanvasMediaItem
	if err := db.DB.WithContext(ctx).Where("id = ? AND user_id = ?", c.Param("id"), uid).
		Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.FailDef(c, errs.NotFound)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}

	rawVariant := c.Query("variant")
	variant, variantPresent, variantValid := upload.ParsePreviewVariant(rawVariant)
	if !variantValid {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if variantPresent && c.Query("download") != "1" {
		/* 先开长期文件元数据再决定：仅图片才派生；视频/文档等忽略 variant 保持原流。 */
		d0, openErr := upload.OpenLongTermDirect(ctx, row.LongTermFileID, 0, 0, false)
		if openErr != nil {
			handleMediaOpenError(c, openErr)
			return
		}
		sourceMIME := d0.File.ContentType
		sourceIdentity := d0.File.ID + ":" + strconv.FormatInt(d0.File.CreatedAt.UnixNano(), 10)
		if strings.HasPrefix(strings.ToLower(sourceMIME), "image/") && !strings.Contains(strings.ToLower(sourceMIME), "svg") && d0.Size <= 32<<20 {
			serveMediaLibraryVariant(c, d0, sourceIdentity, sourceMIME, variant)
			return
		}
		_ = d0.Body.Close()
	}

	start, length, ranged := parseRange(c.GetHeader("Range"))
	d, openErr := upload.OpenLongTermDirect(ctx, row.LongTermFileID, start, length, ranged)
	if openErr != nil {
		if errors.Is(openErr, upload.ErrExpired) || errors.Is(openErr, upload.ErrNotFound) {
			// 410 而不是 404：与 serveAsset 一致。
			response.FailDef(c, errs.CanvasAssetExpired)
			return
		}
		response.FailDef(c, uploadErrDef(openErr))
		return
	}
	defer d.Body.Close()

	if ranged && d.Total > 0 && start >= d.Total {
		c.Header("Content-Range", "bytes */"+strconv.FormatInt(d.Total, 10))
		response.FailDef(c, errs.RangeNotSatisfiable)
		return
	}

	contentType := d.File.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	c.Header("X-Content-Type-Options", "nosniff")
	// 私有素材：浏览器可缓存但必须回源校验（缺失/历史过期仍会失效；素材库新文件永久保存）。
	c.Header("Cache-Control", "private, max-age=0, must-revalidate")
	c.Header("Accept-Ranges", "bytes")
	c.Header("Content-Type", contentType)
	// 跨域静态站下载时浏览器会忽略 <a download>；统一用 Content-Disposition 触发下载。
	fileName := row.Name
	if fileName == "" {
		fileName = "download"
	}
	if cd := mime.FormatMediaType("attachment", map[string]string{"filename": fileName}); cd != "" {
		c.Header("Content-Disposition", cd)
	}
	if c.Request.Method == http.MethodHead {
		if d.Size > 0 {
			c.Header("Content-Length", strconv.FormatInt(d.Size, 10))
		}
		c.Status(http.StatusOK)
		return
	}
	if ranged && d.Total > 0 {
		c.Status(http.StatusPartialContent)
		c.Header("Content-Range", contentRange(start, d.Size, d.Total))
	} else {
		c.Status(http.StatusOK)
	}
	if d.Size > 0 {
		c.Header("Content-Length", strconv.FormatInt(d.Size, 10))
	}
	_, _ = io.Copy(c.Writer, d.Body)
}

func handleMediaOpenError(c *gin.Context, openErr error) {
	if errors.Is(openErr, upload.ErrExpired) || errors.Is(openErr, upload.ErrNotFound) {
		response.FailDef(c, errs.CanvasAssetExpired)
		return
	}
	response.FailDef(c, uploadErrDef(openErr))
}

// serveMediaLibraryVariant 素材库图片预览变体：私有资源保持 private/must-revalidate；
// 304 在读取/编码前判定；源过大/解码失败/不放大 passthrough 原字节但保留协商头。
func serveMediaLibraryVariant(c *gin.Context, d *upload.LongTermDirect, sourceIdentity, sourceMIME, variant string) {
	defer d.Body.Close()
	etag := upload.PreviewETag(sourceIdentity, variant)
	upload.WritePreviewHeaders(c.Writer.Header(), variant)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "private, max-age=0, must-revalidate")
	c.Header("ETag", etag)
	if match := c.GetHeader("If-None-Match"); httpx.ETagMatch(match, etag) {
		c.Status(http.StatusNotModified)
		return
	}
	raw, readErr := io.ReadAll(io.LimitReader(d.Body, 32<<20))
	if readErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	out, outMIME, passthrough, _ := upload.RenderPreviewVariant(raw, sourceMIME, variant)
	c.Header("Content-Disposition", "inline")
	if passthrough || len(out) == 0 {
		c.Header("Content-Type", sourceMIME)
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
