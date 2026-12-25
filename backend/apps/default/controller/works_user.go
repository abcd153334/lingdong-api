package controller

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/apps/default/model"
	"lingdong-api/apps/default/service"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/siteurl"
)

// WorksMine 处理 GET /api/apps/:slug/works/mine（需要登录会话）。
func WorksMine(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	list, err := service.ListMine(c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), a.Slug, siteurl.BrowserBase(c))
	if err != nil {
		failWork(c, err)
		return
	}
	response.OK(c, list)
}

// WorksCreate 处理 POST /api/apps/:slug/works（建草稿）。
func WorksCreate(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	var in service.CreateDraftInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	view, err := service.CreateDraft(c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), in)
	if err != nil {
		failWork(c, err)
		return
	}
	response.OK(c, view)
}

// WorksPutCover 处理 PUT /api/apps/:slug/works/:wid/assets/cover。
func WorksPutCover(c *gin.Context) { putWorkAsset(c, model.WorkAssetCover, service.MaxCoverBytes) }

// WorksPutVideo 处理 PUT /api/apps/:slug/works/:wid/assets/video。
func WorksPutVideo(c *gin.Context) { putWorkAsset(c, model.WorkAssetVideo, service.MaxVideoBytes) }

// WorksPutProject 处理 PUT /api/apps/:slug/works/:wid/assets/project。
func WorksPutProject(c *gin.Context) {
	putWorkAsset(c, model.WorkAssetProject, service.MaxProjectBytes)
}

func putWorkAsset(c *gin.Context, kind string, limit int64) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	size := c.Request.ContentLength
	if size <= 0 {
		response.FailDef(c, errs.InvalidParam.WithMessage("上传必须携带 Content-Length"))
		return
	}
	if size > limit {
		response.FailDef(c, errs.FileTooLarge)
		return
	}
	ext := strings.TrimSpace(c.GetHeader("X-File-Ext"))
	filename := strings.TrimSpace(c.GetHeader("X-File-Name"))
	body := http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	view, err := service.PutAsset(
		c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), c.Param("wid"),
		kind, ext, body, size, filename, strings.TrimSpace(c.GetHeader("Content-Type")),
	)
	if err != nil {
		failWork(c, err)
		return
	}
	response.OK(c, view)
}

// WorksSubmit 处理 POST /api/apps/:slug/works/:wid/submit。
func WorksSubmit(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	if err := service.Submit(c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), c.Param("wid")); err != nil {
		failWork(c, err)
		return
	}
	response.OK(c, gin.H{"submitted": true})
}

// WorksDelete 处理 DELETE /api/apps/:slug/works/:wid（仅草稿/驳回）。
func WorksDelete(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	if err := service.DeleteMine(c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), c.Param("wid")); err != nil {
		failWork(c, err)
		return
	}
	response.OK(c, gin.H{"deleted": true})
}

// WorksCreateUploadSession 处理 POST /api/apps/:slug/works/:wid/assets/:kind/upload-sessions。
func WorksCreateUploadSession(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	var in service.CreateUploadSessionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	view, err := service.CreateUploadSession(c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), c.Param("wid"), c.Param("kind"), in)
	if err != nil {
		failWork(c, err)
		return
	}
	response.OK(c, view)
}

// WorksGetUploadSession 处理 GET /api/apps/:slug/works/:wid/assets/:kind/upload-sessions/:sid。
func WorksGetUploadSession(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	view, err := service.GetUploadSession(c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), c.Param("wid"), c.Param("kind"), c.Param("sid"))
	if err != nil {
		failWork(c, err)
		return
	}
	response.OK(c, view)
}

// WorksPutUploadChunk 处理 PUT /api/apps/:slug/works/:wid/assets/:kind/upload-sessions/:sid/chunks/:index。
func WorksPutUploadChunk(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	index, err := strconv.Atoi(c.Param("index"))
	if err != nil || index < 0 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	body := http.MaxBytesReader(c.Writer, c.Request.Body, service.WorkUploadChunkSize+1)
	view, err := service.PutUploadChunk(c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), c.Param("wid"), c.Param("kind"), c.Param("sid"), index, body)
	if err != nil {
		failWork(c, err)
		return
	}
	response.OK(c, view)
}

// WorksCompleteUploadSession 处理 POST /api/apps/:slug/works/:wid/assets/:kind/upload-sessions/:sid/complete。
func WorksCompleteUploadSession(c *gin.Context) {
	a, ok := publicAppOf(c)
	if !ok {
		return
	}
	view, err := service.CompleteUploadSession(c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), c.Param("wid"), c.Param("kind"), c.Param("sid"))
	if err != nil {
		failWork(c, err)
		return
	}
	response.OK(c, view)
}
