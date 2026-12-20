package controller

import (
	"errors"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/apps/default/service"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/siteurl"
	"lingdong-api/internal/service/audit"
)

// AdminContentPluginList 处理 GET /api/admin/apps/:id/content-packages（组分页）。
func AdminContentPluginList(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	q := service.PluginListQuery{Kind: c.Query("kind"), Q: c.Query("q")}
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
	if raw := c.Query("status"); raw != "" {
		status, err := strconv.Atoi(raw)
		if err != nil || status < 0 || status > 3 {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		q.Status = status
	}
	result, err := service.ListContentPlugins(c.Request.Context(), db.DB, a.ID, a.Slug, q, siteurl.Base(c))
	if err != nil {
		failContentPlugin(c, err)
		return
	}
	response.OK(c, result)
}

// AdminContentPluginCreate 处理 POST /api/admin/apps/:id/content-packages（新建插件）。
func AdminContentPluginCreate(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	var in service.PluginVersionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	view, err := service.CreateContentPlugin(
		c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), a.Slug, in, siteurl.Base(c),
	)
	if err != nil {
		failContentPlugin(c, err)
		return
	}
	recordContentPluginAudit(c, a.ID, "create", view, view.LatestVersion)
	response.OK(c, view)
}

// AdminContentPluginCreateVersion 处理 POST /api/admin/apps/:id/content-packages/groups/:kind/:slug/versions。
func AdminContentPluginCreateVersion(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	var in service.PluginVersionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	view, err := service.CreateContentPluginVersion(
		c.Request.Context(), db.DB, a.ID, c.GetUint64("user_id"), a.Slug,
		c.Param("kind"), c.Param("slug"), in, siteurl.Base(c),
	)
	if err != nil {
		failContentPlugin(c, err)
		return
	}
	recordContentPluginAudit(c, a.ID, "create", view, view.LatestVersion)
	response.OK(c, view)
}

// AdminContentPluginUpdateGroup 处理 PUT /api/admin/apps/:id/content-packages/groups/:kind/:slug。
func AdminContentPluginUpdateGroup(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	var in service.PluginUpdateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	view, err := service.UpdateContentPlugin(
		c.Request.Context(), db.DB, a.ID, a.Slug, c.Param("kind"), c.Param("slug"), in, siteurl.Base(c),
	)
	if err != nil {
		failContentPlugin(c, err)
		return
	}
	recordContentPluginAudit(c, a.ID, "update_plugin", view, "")
	response.OK(c, view)
}

// AdminContentPluginDeleteGroup 处理 DELETE /api/admin/apps/:id/content-packages/groups/:kind/:slug。
func AdminContentPluginDeleteGroup(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	kind, slug := c.Param("kind"), c.Param("slug")
	count, err := service.DeleteContentPlugin(c.Request.Context(), db.DB, a.ID, kind, slug)
	if err != nil {
		failContentPlugin(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppContentPluginUpdate, "app",
		strconv.FormatUint(a.ID, 10), gin.H{
			"resource":      "content_package",
			"op":            "delete_plugin",
			"kind":          kind,
			"slug":          slug,
			"version_count": count,
		})
	response.OK(c, gin.H{"deleted": true, "version_count": count})
}

// AdminContentPluginVersionStatus 处理 PATCH /api/admin/apps/:id/content-packages/versions/:pid/status。
func AdminContentPluginVersionStatus(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	var in struct {
		Status int `json:"status"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	view, err := service.SetContentPluginVersionStatus(
		c.Request.Context(), db.DB, a.ID, a.Slug, c.Param("pid"), in.Status, siteurl.Base(c),
	)
	if err != nil {
		failContentPlugin(c, err)
		return
	}
	op := "withdraw"
	if in.Status == 2 {
		op = "publish"
	}
	recordContentPluginAudit(c, a.ID, op, view, versionOf(view, c.Param("pid")))
	response.OK(c, view)
}

// AdminContentPluginVersionDelete 处理 DELETE /api/admin/apps/:id/content-packages/versions/:pid。
func AdminContentPluginVersionDelete(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	kind, slug, version, err := service.DeleteContentPluginVersion(c.Request.Context(), db.DB, a.ID, c.Param("pid"))
	if err != nil {
		failContentPlugin(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppContentPluginUpdate, "app",
		strconv.FormatUint(a.ID, 10), gin.H{
			"resource":   "content_package",
			"op":         "delete_version",
			"kind":       kind,
			"slug":       slug,
			"version":    version,
			"version_id": c.Param("pid"),
		})
	response.OK(c, gin.H{"deleted": true})
}

func versionOf(view *service.PluginGroupView, id string) string {
	if view == nil {
		return ""
	}
	for _, version := range view.Versions {
		if version.ID == id {
			return version.Version
		}
	}
	return ""
}

func recordContentPluginAudit(c *gin.Context, appID uint64, op string, view *service.PluginGroupView, version string) {
	if view == nil {
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppContentPluginUpdate, "app",
		strconv.FormatUint(appID, 10), gin.H{
			"resource": "content_package",
			"op":       op,
			"kind":     view.Kind,
			"slug":     view.Slug,
			"version":  version,
		})
}

func failContentPlugin(c *gin.Context, err error) {
	var ve *service.ValidationError
	if errors.As(err, &ve) {
		// data.field 让管理台能把错误落到具体字段（version / asset_id / icon_media_id …）。
		response.FailDefData(c, errs.InvalidParam.WithMessage(ve.Error()), gin.H{"field": ve.Field})
		return
	}
	if errors.Is(err, service.ErrContentPluginNotFound) {
		response.FailDef(c, errs.NotFound)
		return
	}
	response.FailDef(c, errs.Internal)
}
