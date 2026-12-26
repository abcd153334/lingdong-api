package controller

// 应用级首页广告（终端可见）。按 app_id 隔离，软删入回收站；与公告/品牌分开。

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/pagination"
	"lingdong-api/internal/pkg/response"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/audit"
)

type adminAppAdReq struct {
	Slot        string `json:"slot"`
	Title       string `json:"title"`
	ImageIcon   string `json:"image_icon"`
	ImageWidth  int    `json:"image_width"`
	ImageHeight int    `json:"image_height"`
	LinkType    string `json:"link_type"`
	LinkURL     string `json:"link_url"`
	OpenMode    string `json:"open_mode"`
	Platforms   string `json:"platforms"`
	SortOrder   int    `json:"sort_order"`
	Enabled     bool   `json:"enabled"`
}

type adminAppAdItem struct {
	ID          uint64 `json:"id"`
	Slot        string `json:"slot"`
	Title       string `json:"title"`
	ImageIcon   string `json:"image_icon"`
	ImageURL    string `json:"image_url"`
	ImageWidth  int    `json:"image_width"`
	ImageHeight int    `json:"image_height"`
	LinkType    string `json:"link_type"`
	LinkURL     string `json:"link_url"`
	OpenMode    string `json:"open_mode"`
	Platforms   string `json:"platforms"`
	SortOrder   int    `json:"sort_order"`
	Enabled     bool   `json:"enabled"`
	CreatedAt   string `json:"created_at"`
	DeletedAt   string `json:"deleted_at,omitempty"`
}

func adminAdItemOf(r model.AppAd) adminAppAdItem {
	item := adminAppAdItem{
		ID: r.ID, Slot: r.Slot, Title: r.Title,
		ImageIcon: r.ImageIcon, ImageURL: adminIconPath(r.ImageIcon),
		ImageWidth: r.ImageWidth, ImageHeight: r.ImageHeight,
		LinkType: r.LinkType, LinkURL: r.LinkURL, OpenMode: r.OpenMode,
		Platforms: r.Platforms, SortOrder: r.SortOrder, Enabled: r.Enabled,
		CreatedAt: r.CreatedAt.UTC().Format(time.RFC3339),
	}
	if r.DeletedAt.Valid {
		item.DeletedAt = r.DeletedAt.Time.UTC().Format(time.RFC3339)
	}
	return item
}

func adminAdInputOf(req adminAppAdReq) appsvc.AdInput {
	return appsvc.AdInput{
		Slot: req.Slot, Title: req.Title, ImageIcon: req.ImageIcon,
		ImageWidth: req.ImageWidth, ImageHeight: req.ImageHeight,
		LinkType: req.LinkType, LinkURL: req.LinkURL, OpenMode: req.OpenMode,
		Platforms: req.Platforms, SortOrder: req.SortOrder,
	}
}

// AdminAppAdList 处理 GET /api/admin/apps/:id/ads。
func AdminAppAdList(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	slot := c.Query("slot")
	if slot != "" && !model.AppAdSlots[slot] {
		response.FailDef(c, errs.InvalidParam.WithMessage("广告位不合法"))
		return
	}
	p, err := pagination.Parse(c)
	if err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	rows, total, err := appsvc.ListAds(c.Request.Context(), db.DB, a.ID, slot, p.Offset(), p.Limit())
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	items := make([]adminAppAdItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, adminAdItemOf(r))
	}
	response.OK(c, pagination.New(items, total, p))
}

// AdminAppAdCreate 处理 POST /api/admin/apps/:id/ads。
func AdminAppAdCreate(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	var req adminAppAdReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	in, msg := appsvc.NormalizeAd(adminAdInputOf(req))
	if msg != "" {
		response.FailDef(c, errs.InvalidParam.WithMessage(msg))
		return
	}
	row, err := appsvc.CreateAd(c.Request.Context(), db.DB, a.ID, in, req.Enabled)
	if err != nil {
		failAppErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppAdCreate, "app_ad",
		strconv.FormatUint(row.ID, 10), map[string]any{
			"app_id": a.ID, "slot": row.Slot, "title": row.Title,
			"platforms": row.Platforms, "enabled": row.Enabled,
		})
	response.OK(c, adminAdItemOf(*row))
}

// AdminAppAdUpdate 处理 PUT /api/admin/apps/:id/ads/:aid（不修改 enabled）。
func AdminAppAdUpdate(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	aid, ok := uintParam(c, "aid")
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var req adminAppAdReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	in, msg := appsvc.NormalizeAd(adminAdInputOf(req))
	if msg != "" {
		response.FailDef(c, errs.InvalidParam.WithMessage(msg))
		return
	}
	if err := appsvc.UpdateAd(c.Request.Context(), db.DB, a.ID, aid, in); err != nil {
		failAppErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppAdUpdate, "app_ad",
		strconv.FormatUint(aid, 10), map[string]any{
			"app_id": a.ID, "slot": in.Slot, "title": in.Title, "platforms": in.Platforms,
		})
	response.OK(c, nil)
}

type adminAppAdStatusReq struct {
	Enabled *bool `json:"enabled"`
}

// AdminAppAdStatus 处理 PATCH /api/admin/apps/:id/ads/:aid/status。
func AdminAppAdStatus(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	aid, ok := uintParam(c, "aid")
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var req adminAppAdStatusReq
	if err := c.ShouldBindJSON(&req); err != nil || req.Enabled == nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if err := appsvc.SetAdEnabled(c.Request.Context(), db.DB, a.ID, aid, *req.Enabled); err != nil {
		failAppErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppAdUpdate, "app_ad",
		strconv.FormatUint(aid, 10), map[string]any{"app_id": a.ID, "enabled": *req.Enabled})
	response.OK(c, nil)
}

// AdminAppAdDelete 处理 DELETE /api/admin/apps/:id/ads/:aid（移入回收站，先记录完整行审计）。
func AdminAppAdDelete(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	aid, ok := uintParam(c, "aid")
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var row model.AppAd
	if err := db.DB.WithContext(c.Request.Context()).
		Where("id = ? AND app_id = ?", aid, a.ID).Limit(1).Find(&row).Error; err != nil || row.ID == 0 {
		response.FailDef(c, errs.AppAdNotFound)
		return
	}
	detail := map[string]any{
		"app_id": a.ID, "slot": row.Slot, "title": row.Title, "image_icon": row.ImageIcon,
		"image_width": row.ImageWidth, "image_height": row.ImageHeight,
		"link_type": row.LinkType, "link_url": row.LinkURL, "open_mode": row.OpenMode,
		"platforms": row.Platforms, "sort_order": row.SortOrder, "enabled": row.Enabled,
	}
	if err := appsvc.DeleteAd(c.Request.Context(), db.DB, a.ID, aid); err != nil {
		failAppErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppAdDelete, "app_ad",
		strconv.FormatUint(aid, 10), detail)
	response.OK(c, nil)
}

// AdminAppAdTrashList 处理 GET /api/admin/apps/:id/ads/trash（回收站列表）。
func AdminAppAdTrashList(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	p, err := pagination.Parse(c)
	if err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	rows, total, err := appsvc.ListDeletedAds(c.Request.Context(), db.DB, a.ID, p.Offset(), p.Limit())
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	items := make([]adminAppAdItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, adminAdItemOf(r))
	}
	response.OK(c, pagination.New(items, total, p))
}

// AdminAppAdRestore 处理 POST /api/admin/apps/:id/ads/:aid/restore（从回收站恢复）。
func AdminAppAdRestore(c *gin.Context) {
	a, ok := appOf(c)
	if !ok {
		return
	}
	aid, ok := uintParam(c, "aid")
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	row, err := appsvc.RestoreAd(c.Request.Context(), db.DB, a.ID, aid)
	if err != nil {
		failAppErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAppAdRestore, "app_ad",
		strconv.FormatUint(aid, 10), map[string]any{
			"app_id": a.ID, "slot": row.Slot, "title": row.Title,
			"platforms": row.Platforms, "enabled": row.Enabled,
		})
	response.OK(c, adminAdItemOf(*row))
}
