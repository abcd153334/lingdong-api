package controller

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"lingdong-api/apps/default/service"
	"lingdong-api/internal/db"
	coremodel "lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/uploadcfg"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/audit"
	"lingdong-api/internal/service/iconref"
)

// AdminSiteGet 处理 GET /api/admin/apps/:id/site。
func AdminSiteGet(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	view, err := service.AdminOf(c.Request.Context(), db.DB, a, iconref.BrowserBase)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, view)
}

// AdminSiteSave 处理 PUT /api/admin/apps/:id/site。
func AdminSiteSave(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	var in service.SettingsInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if err := service.Save(c.Request.Context(), db.DB, a.ID, in); err != nil {
		var ve *service.ValidationError
		if errors.As(err, &ve) {
			response.FailDef(c, errs.InvalidParam.WithMessage(ve.Error()))
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppSiteUpdate, "app",
		strconv.FormatUint(a.ID, 10), gin.H{"enabled": in.Enabled})
	view, err := service.AdminOf(c.Request.Context(), db.DB, a, iconref.BrowserBase)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, view)
}

// AdminSiteAssetUpload 处理 POST /api/admin/apps/:id/site/assets。
//
// 字段名固定 file；上限 64MB + 表单开销，读取期用 MaxBytesReader 截断。
func AdminSiteAssetUpload(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, service.MaxMediaBytes+uploadcfg.UploadOverhead)
	fh, err := c.FormFile("file")
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			response.FailDefMsg(c, errs.FileTooLarge, "官网媒资不能超过 64MB")
			return
		}
		response.FailDef(c, errs.FileMissing)
		return
	}
	f, err := fh.Open()
	if err != nil {
		response.FailDef(c, errs.FileMissing)
		return
	}
	defer f.Close()

	rec, err := service.SaveMedia(c.Request.Context(), db.DB, service.MediaInput{
		AppID: a.ID, CreatedBy: c.GetUint64("user_id"), OriginalName: fh.Filename,
		Size: fh.Size, Reader: f,
	})
	if err != nil {
		response.FailDef(c, mediaErrOf(err))
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppSiteAssetUpload, "app",
		strconv.FormatUint(a.ID, 10), gin.H{"asset_id": rec.ID, "mime": rec.MIME, "size": rec.Size})
	response.OK(c, gin.H{
		"asset": "asset:" + rec.ID,
		"url":   "/api/apps/" + a.Slug + "/assets/" + rec.ID,
		"mime":  rec.MIME,
		"size":  rec.Size,
	})
}

func mediaErrOf(err error) errs.Def {
	switch {
	case errors.Is(err, service.ErrMediaEmpty):
		return errs.FileEmpty.WithMessage("请选择一个图片或视频文件")
	case errors.Is(err, service.ErrMediaTooLarge):
		return errs.FileTooLarge.WithMessage("官网媒资不能超过 64MB")
	case errors.Is(err, service.ErrMediaType):
		return errs.FileTypeUnsupported.WithMessage("官网媒资只支持 PNG / JPEG / WEBP / GIF / MP4 / WEBM")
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
