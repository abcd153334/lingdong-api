package controller

import (
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/audit"
	"lingdong-api/internal/service/iconref"
	"lingdong-api/internal/service/pricing"
	"lingdong-api/internal/service/upstream"
)

// vendorPalette 是新建供应商分组的取色盘（对齐原型 admin-models.html）。
var vendorPalette = []string{
	"#6366F1", "#3B82F6", "#8B5CF6", "#F97316",
	"#EC4899", "#06B6D4", "#10B981", "#F59E0B",
}

// ListAdminVendors 处理 GET /api/admin/vendors。
func ListAdminVendors(c *gin.Context) {
	vendors, err := vendorList()
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	// palette 随列表下发：取色盘是**后端的业务常量**（新建时未传 color 就从这里随机取），
	// 前端再抄一份徽标色就出现两个真相源 —— 抄错一位的表现是"色盘选中了 A、落库成了 B"。
	// 必须非 nil（对外数组铁律）。
	response.OK(c, gin.H{"items": vendorViews(vendors, iconref.BrowserBase), "palette": vendorPalette})
}

// CreateAdminVendor 处理 POST /api/admin/vendors（自定义分组）。
//
// icon / color 可选：不传时 icon=""（首字占位）、color 从取色盘随机。
func CreateAdminVendor(c *gin.Context) {
	var req struct {
		Name  string  `json:"name"`
		Icon  *string `json:"icon"`
		Color *string `json:"color"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len([]rune(req.Name)) > 12 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	color := vendorPalette[randInt(len(vendorPalette))]
	if req.Color != nil {
		v, err := normalizeHexColor(*req.Color)
		if err != nil {
			response.FailDef(c, errs.InvalidParam.WithMessage("品牌色需为 #RRGGBB 格式"))
			return
		}
		color = v
	}
	icon := ""
	if req.Icon != nil {
		v, ok := validateIcon(c, *req.Icon)
		if !ok {
			return
		}
		icon = v
	}
	var n int64
	if err := db.DB.Model(&model.Vendor{}).Where("name = ?", req.Name).Count(&n).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if n > 0 {
		response.FailDef(c, errs.VendorExists)
		return
	}
	v := model.Vendor{
		ID:      "vg_" + randHex(4),
		Name:    req.Name,
		Color:   color,
		Icon:    icon,
		Builtin: false,
		Sort:    100,
	}
	if err := db.DB.Create(&v).Error; err != nil {
		// 并发建同名分组：预检查（上面的 COUNT）在并发下必然漏，唯一索引才是最终判据。
		if pgerr.IsUnique(err) {
			response.FailDef(c, errs.VendorExists)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	pricing.InvalidatePricingCache()
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), "vendor.create", "vendor", v.ID, gin.H{"name": v.Name, "color": v.Color})
	response.OK(c, gin.H{"item": vendorView(vendorItemOf(v, 0), iconref.BrowserBase)})
}

// UpdateAdminVendor 处理 PUT /api/admin/vendors/{id}。
//
// 三项都可改，包括**内置分组**（名称/图标/品牌色）：
//   - 改名安全：models.vendor 引用的是 vendors.id，不是名字；
//   - 图标/颜色出厂只是初始值，不允许改就只能发版；
//   - 只有**删除**仍受保护（见 DeleteAdminVendor）：内置分组被删后 seed 不会重建
//     （软删行仍占主键），而 pricing.build 读不到它 → 该组下所有模型的供应商名与
//     图标全变空，且 UI 上无法修复。
func UpdateAdminVendor(c *gin.Context) {
	v, ok := requireVendor2(c, c.Param("id"))
	if !ok {
		return
	}
	var req struct {
		Name  *string `json:"name"`
		Icon  *string `json:"icon"`
		Color *string `json:"color"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if req.Name == nil && req.Icon == nil && req.Color == nil {
		// 空请求体不该被当成"成功"，否则前端会以为保存生效。
		response.FailDef(c, errs.InvalidParam)
		return
	}

	updates := map[string]any{}
	auditLog := gin.H{}

	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || len([]rune(name)) > 12 {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		var n int64
		if err := db.DB.Model(&model.Vendor{}).Where("name = ? AND id <> ?", name, v.ID).Count(&n).Error; err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
		if n > 0 {
			response.FailDef(c, errs.VendorExists)
			return
		}
		updates["name"] = name
		auditLog["old"] = v.Name
		auditLog["new"] = name
	}
	if req.Icon != nil {
		icon, ok := validateIcon(c, *req.Icon)
		if !ok {
			return
		}
		updates["icon"] = icon
		auditLog["icon"] = icon
	}
	if req.Color != nil {
		color, err := normalizeHexColor(*req.Color)
		if err != nil {
			response.FailDef(c, errs.InvalidParam.WithMessage("品牌色需为 #RRGGBB 格式"))
			return
		}
		updates["color"] = color
		auditLog["color"] = color
	}

	if err := db.DB.Model(&model.Vendor{}).Where("id = ?", v.ID).Updates(updates).Error; err != nil {
		if pgerr.IsUnique(err) {
			response.FailDef(c, errs.VendorExists)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	// 管理层列表读的是定价快照（10s TTL），不失效就会"改完还是旧的"。
	pricing.InvalidatePricingCache()
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionVendorUpdate, "vendor", v.ID, auditLog)
	// 回包必须是**更新后**的行。`v` 是更新前读出来的，`Updates` 不会回填它 ——
	// 直接回 `*v` 的表现是「保存成功但图标/名称没变」，前端若拿回包刷新草稿
	// 还会把旧值写回去。model_count 也重新数：回 0 会让左栏「N 个模型」瞬间归零。
	var fresh model.Vendor
	if err := db.DB.Where("id = ?", v.ID).First(&fresh).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	var modelCount int64
	if err := db.DB.Model(&model.Model{}).Where("vendor = ?", fresh.ID).Count(&modelCount).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"item": vendorView(vendorItemOf(fresh, modelCount), iconref.BrowserBase)})
}

// DeleteAdminVendor 处理 DELETE /api/admin/vendors/{id}（内置/在用保护）。
func DeleteAdminVendor(c *gin.Context) {
	v, ok := requireVendor2(c, c.Param("id"))
	if !ok {
		return
	}
	if v.Builtin {
		response.FailDef(c, errs.VendorProtect)
		return
	}
	var n int64
	if err := db.DB.Model(&model.Model{}).Where("vendor = ?", v.ID).Count(&n).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if n > 0 {
		response.FailDef(c, errs.VendorInUse)
		return
	}
	if err := db.DB.Where("id = ?", v.ID).Delete(&model.Vendor{}).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	pricing.InvalidatePricingCache()
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), "vendor.delete", "vendor", v.ID, gin.H{"name": v.Name})
	response.OK(c, nil)
}

// searchUpstream 是 handler 的可替换依赖：controller 测试不连公网。
var searchUpstream = upstream.Search

// SearchUpstream 处理 GET /api/admin/upstream/search?keyword=&vendor=。
//
// 只读参考价查询：不写库、不审计（与"改价"是两个动作，改价仍走 PUT /models/:id）。
// keyword 必填：空关键词返回全库前 20 条对运营没有任何意义，还会把 7MB 的拉取浪费在
// 一次"什么都没查"的请求上。
func SearchUpstream(c *gin.Context) {
	keyword := strings.TrimSpace(c.Query("keyword"))
	if keyword == "" {
		response.FailDefMsg(c, errs.InvalidParam, "请先输入要查询的模型名称")
		return
	}
	if utf8.RuneCountInString(keyword) > 64 {
		response.FailDefMsg(c, errs.InvalidParam, "模型名称过长")
		return
	}
	res, err := searchUpstream(c.Request.Context(), keyword, strings.TrimSpace(c.Query("vendor")))
	if err != nil {
		// 失败文案必须能指导下一步：泛化的"服务暂时不可用"对"上游价目拉不到"毫无帮助。
		logger.L().Warn("上游参考价查询失败", zap.String("keyword", keyword), zap.Error(err))
		response.FailDefMsg(c, errs.ServiceUnavailable, "参考价暂时拉不到，请稍后重试")
		return
	}
	// 管理面数据，别让代理/Nginx 缓存住"上一次的价"。
	c.Header("Cache-Control", "private, no-store")
	response.OK(c, res)
}

// requireVendor 校验供应商 ID 存在，不存在返回 400。
func requireVendor(c *gin.Context, id string) (model.Vendor, bool) {
	var v model.Vendor
	if err := db.DB.Where("id = ?", id).First(&v).Error; err != nil {
		response.FailDef(c, errs.InvalidParam)
		return v, false
	}
	return v, true
}

func requireVendor2(c *gin.Context, id string) (*model.Vendor, bool) {
	var v model.Vendor
	if err := db.DB.Where("id = ?", id).First(&v).Error; err != nil {
		response.FailDef(c, errs.NotFound)
		return nil, false
	}
	return &v, true
}

// vendorView 给单个供应商行补上图标地址。
//
// 值拷贝：pricing.VendorItem 来自 10s TTL 的共享快照（见该字段的说明），
// 直接改切片元素就是把本次请求的域名写进了全站共享状态。
func vendorView(v pricing.VendorItem, base string) pricing.VendorItem {
	v.IconURL = iconref.URL(base, v.Icon)
	return v
}

// vendorViews 是 vendorView 的切片版本（新建切片，不改入参）。
func vendorViews(in []pricing.VendorItem, base string) []pricing.VendorItem {
	out := make([]pricing.VendorItem, 0, len(in))
	for _, v := range in {
		out = append(out, vendorView(v, base))
	}
	return out
}

func vendorList() ([]pricing.VendorItem, error) {
	snap, err := pricing.Get()
	if err != nil {
		return nil, err
	}
	return snap.Vendors, nil
}

func vendorOf(snap *pricing.Snapshot, id string) pricing.VendorItem {
	if snap == nil {
		return pricing.VendorItem{ID: id}
	}
	for _, v := range snap.Vendors {
		if v.ID == id {
			return v
		}
	}
	return pricing.VendorItem{ID: id}
}

func vendorOf2(id string) pricing.VendorItem {
	var v model.Vendor
	if err := db.DB.Where("id = ?", id).First(&v).Error; err != nil {
		return pricing.VendorItem{ID: id}
	}
	return vendorItemOf(v, 0)
}

func vendorItemOf(v model.Vendor, count int64) pricing.VendorItem {
	return pricing.VendorItem{
		ID: v.ID, Name: v.Name, Color: v.Color, Icon: v.Icon,
		Priority: v.Priority, Sort: v.Sort, Builtin: v.Builtin, ModelCount: count,
	}
}

// normalizeHexColor 保留为委托：实现已收敛到 model.NormalizeHexColor。
//
// 供应商品牌色与模型标签色必须共用同一份 hex 归一 —— 两套实现必然在某个边界上
// 分叉（一个接受不带 `#`、另一个不接受），而它们都会进入前端同一个相等判断。
func normalizeHexColor(s string) (string, error) {
	return model.NormalizeHexColor(s)
}
