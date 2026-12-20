package canvasapi

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/upload"
)

// mediaLibraryContent GET|HEAD /media-library/:id/content
//
// 素材字节的唯一出口：鉴权 + 归属校验后读长期存储，Range/206 透传（复用 `parseRange`
// 与 `contentRange`）。**绝不下发 `/sf/` 直链或云存储地址**：直链无鉴权、永不过期。
//
// 长期文件不存在/已到期一律 410（与 `serveAsset` 一致）：前端据此显示「素材已过期」占位。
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
	// 私有素材：浏览器可缓存但必须回源校验（到期即失效）。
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
