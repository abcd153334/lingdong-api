package controller

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/apps/default/service"
	"lingdong-api/internal/db"
	coremodel "lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/uploadcfg"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/audit"
)

// AdminContentAssetUpload 处理 POST /api/admin/apps/:id/content-assets。
//
// 字段名固定 file；`?usage=package` 上传内容包（zip，20MB 上限），
// `?usage=icon` 上传插件图标（图片，2MB 上限）。usage 必须走 query：
// body 上限要在解析 multipart 前确定。
func AdminContentAssetUpload(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	usage := strings.TrimSpace(c.Query("usage"))
	switch usage {
	case "package", "icon":
	default:
		response.FailDef(c, errs.InvalidParam)
		return
	}
	limit := int64(service.MaxPackageBytes)
	if usage == "icon" {
		limit = service.MaxIconBytes
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit+uploadcfg.UploadOverhead)
	fh, err := c.FormFile("file")
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			response.FailDefMsg(c, errs.FileTooLarge, tooLargeMessage(usage))
			return
		}
		response.FailDef(c, errs.FileMissing)
		return
	}
	if fh.Size > limit {
		response.FailDefMsg(c, errs.FileTooLarge, tooLargeMessage(usage))
		return
	}
	f, err := fh.Open()
	if err != nil {
		response.FailDef(c, errs.FileMissing)
		return
	}
	defer f.Close()

	in := service.MediaInput{
		AppID: a.ID, CreatedBy: c.GetUint64("user_id"), OriginalName: fh.Filename,
		Size: fh.Size, Reader: f,
	}
	var rec *dm.Media
	var detected service.PackageDetected
	switch usage {
	case "package":
		rec, detected, err = service.SavePackageMedia(c.Request.Context(), db.DB, in)
	case "icon":
		rec, err = service.SaveIconMedia(c.Request.Context(), db.DB, in)
	}
	if err != nil {
		response.FailDef(c, mediaErrOf(err, usage))
		return
	}
	detail := gin.H{"asset_id": rec.ID, "mime": rec.MIME, "size": rec.Size}
	if usage == "package" {
		detail["usage"] = "package"
		detail["sha256"] = rec.SHA256
		detail["detected"] = gin.H{"kind": detected.Kind, "slug": detected.Slug, "version": detected.Version}
	}
	if usage == "icon" {
		detail["usage"] = "icon"
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppContentAssetUpload, "app",
		strconv.FormatUint(a.ID, 10), detail)
	payload := gin.H{
		"asset":    "asset:" + rec.ID,
		"media_id": rec.ID,
		"url":      "/api/apps/" + a.Slug + "/assets/" + rec.ID,
		"mime":     rec.MIME,
		"size":     rec.Size,
	}
	if usage == "package" {
		payload["sha256"] = rec.SHA256
		payload["file_name"] = rec.OriginalName
		dependencies := detected.Dependencies
		if dependencies == nil {
			dependencies = []service.CanvasPluginDependency{}
		}
		payload["detected"] = gin.H{
			"kind": detected.Kind, "slug": detected.Slug, "version": detected.Version,
			"display_name": detected.DisplayName, "description": detected.Description, "author": detected.Author,
			"dependencies": dependencies,
		}
	}
	response.OK(c, payload)
}

func tooLargeMessage(usage string) string {
	if usage == "icon" {
		return "插件图标不能超过 2MB"
	}
	return "插件包不能超过 20MB"
}

func mediaErrOf(err error, usage string) errs.Def {
	if usage == "package" {
		switch {
		case errors.Is(err, service.ErrMediaEmpty):
			return errs.FileEmpty.WithMessage("请选择一个 zip 插件包")
		case errors.Is(err, service.ErrPackageTooLarge):
			return errs.FileTooLarge.WithMessage("插件包不能超过 20MB")
		case errors.Is(err, service.ErrPackageType):
			return errs.FileTypeUnsupported.WithMessage("只支持 zip 插件包")
		case errors.Is(err, service.ErrPackageUnsupported):
			return errs.FileTypeUnsupported.WithMessage(err.Error())
		case errors.Is(err, service.ErrStorageNotReady):
			return errs.StorageNotConfigured
		case errors.Is(err, service.ErrStorageUnhealthy):
			return errs.StorageUnavailable
		}
		return errs.Internal
	}
	switch {
	case errors.Is(err, service.ErrMediaEmpty):
		return errs.FileEmpty.WithMessage("请选择一个图片文件")
	case errors.Is(err, service.ErrIconTooLarge):
		return errs.FileTooLarge.WithMessage("插件图标不能超过 2MB")
	case errors.Is(err, service.ErrIconType):
		return errs.FileTypeUnsupported.WithMessage("插件图标只支持 PNG / JPEG / WEBP / GIF")
	case errors.Is(err, service.ErrStorageNotReady):
		return errs.StorageNotConfigured
	case errors.Is(err, service.ErrStorageUnhealthy):
		return errs.StorageUnavailable
	}
	return errs.Internal
}

func appOf(c *gin.Context) (*coremodel.App, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		response.FailDef(c, errs.InvalidParam)
		return nil, false
	}
	a, err := appsvc.Get(c.Request.Context(), db.DB, id)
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
