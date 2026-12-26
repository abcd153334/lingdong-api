package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/apps/default/service"
	"lingdong-api/internal/apicontract"
	"lingdong-api/internal/db"
	coremodel "lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/httpx"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/siteurl"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/storage"
)

const moduleSlug = "default"

// AppPluginCatalog 处理 GET|HEAD /api/apps/:slug/plugin-catalog。
//
// 公开插件市场目录：只含已发布版本的插件组，免凭证、带缓存。
func AppPluginCatalog(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	view, err := service.PublicContentPluginsOf(c.Request.Context(), db.DB, a, siteurl.Base(c))
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	respondCached(c, view, apicontract.MustPublicPolicy("apps.plugin_catalog").MaxAge)
}

// AppAssetPublic 处理 GET|HEAD /api/apps/:slug/assets/:assetID。
//
// 应用插件资产（插件包 / 插件图标）分发；按内容 sha256 发 ETag，支持 Range/206。
func AppAssetPublic(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	rec, err := service.LookupMedia(c.Request.Context(), db.DB, a.ID, c.Param("assetID"))
	if err != nil {
		if errors.Is(err, service.ErrMediaNotFound) {
			c.Status(http.StatusNotFound)
			return
		}
		c.Status(http.StatusServiceUnavailable)
		return
	}
	etag := `"` + rec.SHA256
	if len(rec.SHA256) >= 32 {
		etag = `"` + rec.SHA256[:32] + `"`
	}
	c.Header("ETag", etag)
	c.Header("Cache-Control", "public, max-age=31536000, immutable")
	if httpx.ETagMatch(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		c.Writer.WriteHeaderNow()
		return
	}

	ref := service.RefOf(rec)
	if u, ok := storage.PublicURL(ref); ok {
		c.Redirect(http.StatusFound, u)
		return
	}
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Type", rec.MIME)
		c.Header("Content-Length", strconv.FormatInt(rec.Size, 10))
		c.Status(http.StatusOK)
		return
	}

	start, length, partial := parseRange(c.GetHeader("Range"), rec.Size)
	if partial {
		rc, err := storage.OpenRangeRef(c.Request.Context(), ref, start, length)
		if err == nil {
			defer rc.Close()
			c.Header("Content-Type", rec.MIME)
			c.Header("Content-Length", strconv.FormatInt(length, 10))
			c.Header("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, start+length-1, rec.Size))
			c.Status(http.StatusPartialContent)
			_, _ = io.Copy(c.Writer, rc)
			return
		}
		// 后端不支持区间时降级为全量读取。
	}

	rc, size, err := storage.OpenRef(c.Request.Context(), ref)
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	defer rc.Close()
	c.Header("Content-Type", rec.MIME)
	c.Header("Content-Length", strconv.FormatInt(size, 10))
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, rc)
}

func publicAppOf(c *gin.Context) (*coremodel.App, bool) {
	slug := strings.TrimSpace(c.Param("slug"))
	if slug != moduleSlug {
		response.FailDef(c, errs.AppNotFound)
		return nil, false
	}
	a, err := appsvc.AppBySlug(c.Request.Context(), slug)
	if err != nil {
		if errors.Is(err, appsvc.ErrNotFound) {
			response.FailDef(c, errs.AppNotFound)
			return nil, false
		}
		response.FailDef(c, errs.Internal)
		return nil, false
	}
	return a, true
}

// respondCached 与核心公开面同口径：弱 ETag + Cache-Control。
func respondCached(c *gin.Context, payload any, maxAge int) {
	raw, err := response.Encode(payload)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	sum := sha256.Sum256(raw)
	etag := `W/"` + hex.EncodeToString(sum[:16]) + `"`
	c.Header("ETag", etag)
	c.Header("Cache-Control", fmt.Sprintf("public, max-age=%d", maxAge))
	if httpx.ETagMatch(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		c.Writer.WriteHeaderNow()
		return
	}
	if c.Request.Method == http.MethodHead {
		c.Header("Content-Length", strconv.Itoa(len(raw)))
		c.Status(http.StatusOK)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}

func parseRange(raw string, size int64) (start, length int64, ok bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "bytes=") || size <= 0 {
		return 0, 0, false
	}
	spec := strings.TrimPrefix(raw, "bytes=")
	if strings.Contains(spec, ",") {
		return 0, 0, false
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	if parts[0] == "" {
		// bytes=-N：最后 N 字节
		n, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || n <= 0 {
			return 0, 0, false
		}
		if n > size {
			n = size
		}
		return size - n, n, true
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, 0, false
	}
	end := size - 1
	if parts[1] != "" {
		v, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || v < start {
			return 0, 0, false
		}
		if v < end {
			end = v
		}
	}
	return start, end - start + 1, true
}
