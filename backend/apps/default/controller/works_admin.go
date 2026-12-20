package controller

import (
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/apps/default/model"
	"lingdong-api/apps/default/service"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/siteurl"
	"lingdong-api/internal/service/audit"
)

// AdminWorkList 处理 GET /api/admin/apps/:id/works。
func AdminWorkList(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	q := service.WorkListQuery{
		Q:      strings.TrimSpace(c.Query("q")),
		Status: strings.TrimSpace(c.Query("status")),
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
	page, err := service.AdminList(c.Request.Context(), db.DB, a.ID, q, siteurl.BrowserBase(c))
	if err != nil {
		failWork(c, err)
		return
	}
	response.OK(c, page)
}

// AdminWorkDetail 处理 GET /api/admin/apps/:id/works/:wid。
func AdminWorkDetail(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	view, err := service.AdminDetail(c.Request.Context(), db.DB, a.ID, c.Param("wid"), siteurl.BrowserBase(c))
	if err != nil {
		failWork(c, err)
		return
	}
	response.OK(c, view)
}

// AdminWorkCoverAsset 处理 GET/HEAD /api/admin/apps/:id/works/:wid/assets/cover。
func AdminWorkCoverAsset(c *gin.Context) { serveAdminWorkAsset(c, model.WorkAssetCover) }

// AdminWorkVideoAsset 处理 GET/HEAD /api/admin/apps/:id/works/:wid/assets/video。
func AdminWorkVideoAsset(c *gin.Context) { serveAdminWorkAsset(c, model.WorkAssetVideo) }

// serveAdminWorkAsset 输出审核预览资产（任意状态）。
//
// 缓存必须是 private：内容可能尚未过审/已下架，不能被 CDN 或共享代理缓存后
// 发给未授权请求；ETag 仍生效，浏览器可带 If-None-Match 走 304。
func serveAdminWorkAsset(c *gin.Context, kind string) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	asset, err := service.AdminAsset(c.Request.Context(), db.DB, a.ID, c.Param("wid"), kind)
	if err != nil {
		failWork(c, err)
		return
	}
	serveWorkAssetFile(c, asset, "private, max-age=0, must-revalidate")
}

// AdminWorkStatus 处理 PATCH /api/admin/apps/:id/works/:wid/status。
type adminWorkStatusInput struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func AdminWorkStatus(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	var in adminWorkStatusInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if err := service.ReviewWork(
		c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), c.Param("wid"), in.Status, in.Reason,
	); err != nil {
		failWork(c, err)
		return
	}
	action := audit.ActionWorksReview
	if strings.TrimSpace(in.Status) == "offline" {
		action = audit.ActionWorksOffline
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), action, "app",
		strconv.FormatUint(a.ID, 10), gin.H{
			"resource": "work",
			"work_id":  c.Param("wid"),
			"status":   strings.TrimSpace(in.Status),
			"reason":   strings.TrimSpace(in.Reason),
		})
	response.OK(c, gin.H{"updated": true})
}

// AdminWorkDelete 处理 DELETE /api/admin/apps/:id/works/:wid（硬删）。
func AdminWorkDelete(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	if err := service.AdminDelete(c.Request.Context(), db.DB, a.ID, c.Param("wid")); err != nil {
		failWork(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionWorksDelete, "app",
		strconv.FormatUint(a.ID, 10), gin.H{
			"resource": "work",
			"work_id":  c.Param("wid"),
		})
	response.OK(c, gin.H{"deleted": true})
}
