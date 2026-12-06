package controller

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/iconref"
	"lingdong-api/internal/service/pricing"
)

// Pricing 处理 GET /api/pricing（公开）：返回**用户端**定价目录（模型 + 供应商）。
//
// 模型集合以 model_contracts 为准；价格/供应商/默认模型仍由定价快照投影。
// 响应体是 pricing.PublicSnapshot（白名单投影），不包含 capabilities / endpoints
// 这类与契约重复的字段。
func Pricing(c *gin.Context) {
	snap, err := pricing.Public(iconref.BrowserBase)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	catalog, err := contract.Public(db.DB)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	allowed := make(map[string]struct{}, len(catalog.Contract.Models))
	for _, m := range catalog.Contract.Models {
		allowed[m.Model] = struct{}{}
	}

	models := make([]pricing.PublicModel, 0, len(snap.Models))
	usedVendors := make(map[string]struct{}, len(snap.Vendors))
	for _, m := range snap.Models {
		if _, ok := allowed[m.ID]; !ok {
			continue
		}
		models = append(models, m)
		usedVendors[m.Vendor] = struct{}{}
	}
	snap.Models = models

	vendors := make([]pricing.PublicVendor, 0, len(snap.Vendors))
	for _, v := range snap.Vendors {
		if _, ok := usedVendors[v.ID]; !ok {
			continue
		}
		vendors = append(vendors, v)
	}
	snap.Vendors = vendors

	defaults := make(map[string]string, len(snap.Defaults))
	for modality, id := range snap.Defaults {
		if id == "" {
			defaults[modality] = id
			continue
		}
		if _, ok := allowed[id]; ok {
			defaults[modality] = id
		}
	}
	snap.Defaults = defaults

	response.OK(c, snap)
}
