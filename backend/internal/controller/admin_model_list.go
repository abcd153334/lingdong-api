package controller

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/assets/brandicon"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/pagination"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/iconref"
	"lingdong-api/internal/service/modelcfg"
	"lingdong-api/internal/service/pricing"
	"lingdong-api/internal/service/schema"
	"lingdong-api/internal/service/stats"
)

// adminTagsOf 组装管理台标签（**不过滤过期项**）。
func adminTagsOf(m *model.Model) []adminModelTagView {
	raw := model.DecodeTags(m.Tags)
	out := make([]adminModelTagView, 0, len(raw))
	now := time.Now()
	loc := stats.Location()
	for _, t := range raw {
		out = append(out, adminModelTagView{
			Label:     t.Label,
			Color:     t.Color,
			ColorHex:  model.TagViewOf(t).ColorHex,
			Until:     t.Until,
			UntilDate: model.TagUntilDate(t.Until, loc),
			Expired:   model.TagExpired(t.Until, now),
		})
	}
	return out
}

// adminModelAllLimit 是「不传 page（全量）」时的行数上限。
//
// 保留一个上限而不是真的全表：模型下拉是它的使用者，几百个模型足够；
// 而没有上限时一次误用就能把整张表拉进内存（含全部 JSON 列）。
const adminModelAllLimit = 5000

// ListAdminModels 处理 GET /api/admin/models（关键词/供应商过滤，非分页）。
func ListAdminModels(c *gin.Context) {
	// 同上：计数与取数各自构建条件链，避免 GORM statement 状态复用。
	// channel_id / enabled 是「模型服务」右栏的两个维度：
	//   - channel_id：只看这个渠道上的模型（存在一条绑定即算，**不看绑定启停** ——
	//     启停是列表内的筛选条件，不是可见性条件，否则停用一条绑定模型会凭空消失）；
	//   - enabled：模型自身的启停。
	chID, ok := optionalUintQuery(c, "channel_id")
	if !ok {
		response.FailDef(c, errs.InvalidParam.WithMessage("channel_id 必须是正整数"))
		return
	}
	var enabledFilter *bool
	if raw := strings.TrimSpace(c.Query("enabled")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			response.FailDef(c, errs.InvalidParam.WithMessage("enabled 只能是 true 或 false"))
			return
		}
		enabledFilter = &v
	}
	// 两个筛选：binding_state（可路由 / 有绑定但不可路由 / 未绑定）。
	// facet 语义：summary 在**除该维度外**的当前筛选上计算，否则点一下 chip 数字就变成另一种含义。
	bindingState := strings.TrimSpace(c.Query("binding_state"))
	if bindingState != "" && bindingState != "usable" && bindingState != "bound_disabled" && bindingState != "unbound" {
		response.FailDef(c, errs.InvalidParam.WithMessage("binding_state 只能是 usable / bound_disabled / unbound"))
		return
	}
	// 模态筛选：直接复用 schema.ModalitySet()（后端唯一模态集合）。
	// 不借用 api_key.go 的 API KEY 白名单变量 —— 那是另一功能的语义，跨功能耦合。
	modality := strings.TrimSpace(c.Query("modality"))
	if modality != "" && !schema.ModalitySet()[modality] {
		response.FailDefMsg(c, errs.InvalidParam, "modality 不是合法的模型模态")
		return
	}
	// bindingStateOf 返回「该筛选」对应的 SQL 条件（可路由 = 启用绑定 ∩ 启用渠道）。
	bindingStateOf := func(state string) func(*gorm.DB) *gorm.DB {
		switch state {
		case "usable":
			return func(qy *gorm.DB) *gorm.DB {
				return qy.Where(`EXISTS (SELECT 1 FROM model_bindings b JOIN channels c ON c.id = b.channel_id
					WHERE b.model_id = models.id AND `+model.UsableBindingClause+`)`, model.UsableBindingStatus())
			}
		case "bound_disabled":
			return func(qy *gorm.DB) *gorm.DB {
				return qy.Where(`EXISTS (SELECT 1 FROM model_bindings b WHERE b.model_id = models.id AND b.deleted_at IS NULL)
					AND NOT EXISTS (SELECT 1 FROM model_bindings b JOIN channels c ON c.id = b.channel_id
					WHERE b.model_id = models.id AND `+model.UsableBindingClause+`)`, model.UsableBindingStatus())
			}
		case "unbound":
			return func(qy *gorm.DB) *gorm.DB {
				return qy.Where(`NOT EXISTS (SELECT 1 FROM model_bindings b WHERE b.model_id = models.id AND b.deleted_at IS NULL)`)
			}
		}
		return func(qy *gorm.DB) *gorm.DB { return qy }
	}
	base := func() *gorm.DB {
		qy := db.DB.Model(&model.Model{})
		if kw := strings.TrimSpace(c.Query("keyword")); kw != "" {
			qy = qy.Where("id ILIKE ? OR display_name ILIKE ?", "%"+kw+"%", "%"+kw+"%")
		}
		if v := c.Query("vendor"); v != "" {
			qy = qy.Where("vendor = ?", v)
		}
		if modality != "" {
			qy = qy.Where("modality = ?", modality)
		}
		if chID > 0 {
			qy = qy.Where("EXISTS (SELECT 1 FROM model_bindings b WHERE b.model_id = models.id"+
				" AND b.channel_id = ? AND b.deleted_at IS NULL)", chID)
		}
		if enabledFilter != nil {
			qy = qy.Where("enabled = ?", *enabledFilter)
		}
		return qy
	}
	// scope 在 base 之上追加 binding_state 筛选（summary 用 base，取数用 scope）。
	scope := base()
	if bindingState != "" {
		scope = bindingStateOf(bindingState)(scope)
	}
	// B3：分页 + 排序同时下推（page 缺省/0 = 全量，配置页的模型下拉依赖该行为）。
	//
	// 非法 page 必须 400：曾经用 `Atoi` 忽略错误，于是 page=abc 与 page 缺省
	// 都是 0 —— 一次笔误就把分页查询变成"最多 5000 行的全表扫描"，
	// 前端还按 page=1 显示，两边都不报错。
	p, all, err := pagination.ParseOptional(c)
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, err.Error())
		return
	}
	order, err := adminModelOrder(p.Field, p.Desc)
	if err != nil {
		response.FailDefMsg(c, errs.InvalidParam, "不支持的排序字段")
		return
	}

	var total int64
	limit := adminModelAllLimit
	if !all {
		if err := scope.Count(&total).Error; err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
		limit = p.Limit()
	}

	var models []model.Model
	sel := scope.Order(order).Limit(limit)
	if !all {
		sel = sel.Offset(p.Offset())
	}
	if err := sel.Find(&models).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if all {
		total = int64(len(models))
	}

	// summary 在 base（不含 binding_state 维度）上算：
	// no_route = 无可用渠道。点 chip 后数字不跳（facet 语义）。
	var summary gin.H
	{
		var noRoute int64
		if err := base().
			Where(`NOT EXISTS (SELECT 1 FROM model_bindings b JOIN channels c ON c.id = b.channel_id
				WHERE b.model_id = models.id AND `+model.UsableBindingClause+`)`, model.UsableBindingStatus()).
			Count(&noRoute).Error; err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
		summary = gin.H{"no_route": noRoute}
	}

	vendors, err := vendorList()
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	vendorByID := map[string]pricing.VendorItem{}
	for _, v := range vendors {
		vendorByID[v.ID] = v
	}

	ids := make([]string, 0, len(models))
	for i := range models {
		ids = append(ids, models[i].ID)
	}
	stats, err := modelcfg.BindingStats(db.DB, ids)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	// 管理台是浏览器渲染面：图标统一用同源相对地址，不跟随站点配置的对外域名。
	// 只取一次常量而非每处硬编码，是为了让这一面只有一个口径。
	siteBase := iconref.BrowserBase
	// 指定渠道时一次查出这批模型在该渠道上的绑定 —— 右栏每行要显示上游名/权重/启停。
	// 逐行查会变成 N+1（20 行 = 20 次往返）。
	onChannel := map[string]adminModelBindingView{}
	if chID > 0 && len(ids) > 0 {
		var rows []model.ModelBinding
		if err := db.DB.Where("channel_id = ? AND model_id IN ?", chID, ids).Find(&rows).Error; err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
		for _, b := range rows {
			onChannel[b.ModelID] = adminModelBindingView{
				AdapterID: b.AdapterID, UpstreamModel: b.UpstreamModel,
				Weight: b.Weight, Priority: b.Priority, Enabled: b.Enabled,
			}
		}
	}
	contractVersions := contractVersionsOf(ids)
	items := make([]adminModelItem, 0, len(models))
	for i := range models {
		it := toAdminModelItem(&models[i], vendorByID[models[i].Vendor], stats[models[i].ID], siteBase, contractVersions[models[i].ID])
		if bv, ok := onChannel[models[i].ID]; ok {
			bound := bv
			it.Binding = &bound
		}
		items = append(items, it)
	}
	// 全部模型的**分页列表**才需要渠道图标：page=0 的全量模式（模型下拉，最多 5000 行）
	// 不查、不下发，避免一次无意义的大查询。渠道视图继续只下发单条 Binding。
	if chID == 0 && !all && len(ids) > 0 {
		bound, err := modelcfg.BoundChannels(db.DB, ids)
		if err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
		for i := range items {
			list := bound[items[i].ID]
			if len(list) == 0 {
				continue
			}
			views := make([]adminModelChannelView, 0, len(list))
			for _, bc := range list {
				views = append(views, adminModelChannelView{ID: bc.ChannelID, Usable: bc.Usable})
			}
			items[i].BoundChannels = views
		}
	}
	// 下游目录与 /v1/models 用同一份契约快照；失败时保持 false，
	// 已保存契约的模型会显示“已配置·未加入”，不会误报为“未配置”。
	if _, byID, err := contractCatalog(); err == nil {
		for i := range items {
			if element, ok := byID[items[i].ID]; ok {
				items[i].InCatalog = true
				items[i].ImageEdit = element.Capabilities.Image != nil && element.Capabilities.Image.Edit
			}
		}
	}
	resp := gin.H{
		"items": items, "vendors": vendorViews(vendors, siteBase), "total": total,
		"summary": summary,
		// 色板由后端下发：前端自己维护一份 12 色 = 第二张色表，改色时两边必然漂移。
		"tag_palette": model.TagPalette,
	}
	if !all {
		resp["page"] = p.Page
		resp["page_size"] = p.PageSize
	}
	response.OK(c, resp)
}

// adminModelSortable 是模型列表的服务端排序白名单（值直接进 ORDER BY，必须映射）。
var adminModelSortable = map[string]string{
	"id":           "id",
	"display_name": "display_name",
	"vendor":       "vendor",
	"billing_mode": "billing_mode",
	"enabled":      "enabled",
	"created_at":   "created_at",
}

// adminModelOrder 翻译已由分页包校验过的排序字段（sort=field:asc|desc）。
func adminModelOrder(field string, desc bool) (string, error) {
	field = strings.TrimSpace(field)
	if field == "" {
		return "id ASC", nil
	}
	col, ok := adminModelSortable[field]
	if !ok {
		return "", fmt.Errorf("unsupported sort: %s", field)
	}
	if desc {
		return col + " DESC", nil
	}
	return col + " ASC", nil
}

// toAdminModelItem 组装管理台模型行。
//
// deliverable 由调用方**批量**算好传进来（列表页逐模型算就是 N+1）；单模型路径
// 传 dialectsOfModel 的结果即可。stale 直接从价目派生，不查库。
func toAdminModelItem(m *model.Model, v pricing.VendorItem, stat modelcfg.BindingStat, base string, contractVersion uint64) adminModelItem {
	icon := brandicon.Effective(m.Icon, v.Icon)
	return adminModelItem{
		ID: m.ID, DisplayName: m.DisplayName, Description: m.Description, Vendor: m.Vendor,
		VendorName: v.Name, VendorColor: v.Color,
		Icon: icon, IconOwn: m.Icon, IconURL: iconref.URL(base, icon),
		Modality: m.Modality, BillingMode: m.BillingMode,
		Enabled: m.Enabled, IsDefault: m.IsDefault, IsFree: m.IsFree, PriceReady: modelcfg.PricingReady(m),
		Prices: m.Prices, SpecPrices: m.SpecPrices,
		Tags:          adminTagsOf(m),
		ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutputTokens,
		Version:         m.Version,
		ContractVersion: contractVersion,
		Bindings:        stat.Usable,
		BindingsTotal:   stat.Total,
		PresetGroup:     m.PresetGroup,
	}
}

// contractVersionsOf 批量读取模型的契约版本（无行 = 0），避免列表 N+1。
func contractVersionsOf(ids []string) map[string]uint64 {
	out := make(map[string]uint64, len(ids))
	if db.DB == nil || len(ids) == 0 {
		return out
	}
	var rows []model.ModelContract
	if err := db.DB.Select("model_id", "version").Where("model_id IN ?", ids).Find(&rows).Error; err != nil {
		return out
	}
	for _, row := range rows {
		out[row.ModelID] = row.Version
	}
	return out
}

// contractVersionOf 读取单个模型的契约版本（无行 = 0）。
func contractVersionOf(modelID string) uint64 {
	if db.DB == nil {
		return 0
	}
	row, err := contract.Get(db.DB, modelID)
	if err != nil {
		return 0
	}
	return row.Version
}
