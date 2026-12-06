package controller

import (
	"errors"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/textx"
	"lingdong-api/internal/service/audit"
	"lingdong-api/internal/service/modelcfg"
	"lingdong-api/internal/service/pricing"
)

// failBindingErr 把绑定校验的领域错误映射成对外错误码。
//
// 不能一律 500，也不能一律 400：
//   - FieldError（上游名必填 / 渠道已停用 / 在售不能零可用）是运营当场能改的
//     配置问题，原文回给管理台才有意义；
//   - ErrBindingNotFound 是「并发解除」或「前端拿了旧列表」，要 404 让前端重取，
//     提示"配置错误"会让运营去改一个其实没问题的表单。
func failBindingErr(c *gin.Context, err error) {
	var fe *modelcfg.FieldError
	switch {
	case errors.As(err, &fe):
		response.FailDef(c, errs.InvalidParam.WithMessage(textx.TruncateRunes(fe.Message, 200)))
	case errors.Is(err, modelcfg.ErrVersionConflict):
		response.FailDef(c, errs.ModelConflict)
	case errors.Is(err, modelcfg.ErrBindingNotFound):
		response.FailDef(c, errs.NotFound)
	case errors.Is(err, modelcfg.ErrNotFound):
		response.FailDef(c, errs.ModelNotFound)
	default:
		response.FailDef(c, errs.Internal)
	}
}

// GetModelBindings 处理 GET /api/admin/models/{id}/bindings：绑定面板的数据面。
//
// 返回三个键：
//   - model：面板需要的模型事实（id / enabled / modality / endpoints / version）；
//   - bindings：当前绑定集合（与写入口读的是同一个 modelcfg.Bindings）；
//   - fit：按 adapter_id 聚合的承接能力（面板据此过滤可新增渠道、算覆盖）。
//
// 不返回渠道快照 / usable / candidates / hidden：那些要么在 ChannelItem 里已有
// （且本页已 page:0 全量拉过），要么是前端可算的集合差。多下发一份就多一处要跟
// 渠道表对齐的第二真相源。
func GetModelBindings(c *gin.Context) {
	m, ok := requireModel(c, c.Param("id"))
	if !ok {
		return
	}
	bindings, err := modelcfg.Bindings(db.DB, m.ID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	// 对所有渠道涉及的适配器算承接能力（去重，按 adapter_id 聚合）。
	var adapterIDs []string
	if err := db.DB.Model(&model.Channel{}).
		Where("deleted_at IS NULL").
		Distinct("adapter_id").Order("adapter_id").Pluck("adapter_id", &adapterIDs).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	endpoints := contractEndpointsOf(m.ID)
	fit := make(map[string]bindingFit, len(adapterIDs))
	for _, aid := range adapterIDs {
		f := bindingFit{
			ModalityOK:       modelcfg.AdapterSatisfiesModality(db.DB, aid, m.Modality),
			MissingEndpoints: []string{},
		}
		for _, ep := range endpoints {
			if !modelcfg.AdapterCoversEndpoint(db.DB, aid, ep) {
				f.MissingEndpoints = append(f.MissingEndpoints, ep)
			}
		}
		fit[aid] = f
	}
	response.OK(c, gin.H{
		"model": gin.H{
			"id": m.ID, "enabled": m.Enabled, "modality": m.Modality,
			"endpoints": endpoints, "version": m.Version,
		},
		"bindings": bindings,
		"fit":      fit,
	})
}

// ApplyModelBindings 处理 PUT /api/admin/models/{id}/bindings：整组保存（唯一写入口）。
//
// 语义是"未提交即删除"：请求里的 bindings 就是最终集合。校验（NormalizeReplace 的
// 七条判据）与差量落库都在 modelcfg.ApplyBindingsTx 内，controller 只做编排。
func ApplyModelBindings(c *gin.Context) {
	m, ok := requireModel(c, c.Param("id"))
	if !ok {
		return
	}
	var req applyBindingsReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	items := make([]modelcfg.Binding, 0, len(req.Bindings))
	for _, b := range req.Bindings {
		items = append(items, b.toModelBinding())
	}
	var (
		out   []modelcfg.Binding
		notes []modelcfg.BindingNote
		diff  = bindingsDiffOf{}
	)
	if err := db.DB.Transaction(func(tx *gorm.DB) error {
		// 先读库内当前集合，供审计 diff 用（added/removed/updated）。
		before, err := modelcfg.Bindings(tx, m.ID)
		if err != nil {
			return err
		}
		var e error
		out, notes, e = modelcfg.ApplyBindingsTx(tx, m, req.Version, items)
		if e != nil {
			return e
		}
		diff = computeBindingsDiff(before, out)
		return nil
	}); err != nil {
		failBindingErr(c, err)
		return
	}
	pricing.InvalidatePricingCache()
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionModelBindingsUpdate, "model",
		m.ID, gin.H{
			"added": diff.added, "removed": diff.removed, "updated": diff.updated,
			"version": req.Version + 1,
		})
	// 绑定决定「模型是否在售」与契约端点，文档归属必须跟着重算。
	rebuildContract(m.ID)
	reconcileDocs("model.binding", m.ID)
	// version 必须回传：面板保存成功后继续改、再保存时要用新版本做 CAS，
	// 缺了它前端还拿旧版本 → 一次必然的假 409（D2）。
	response.OK(c, gin.H{"version": req.Version + 1, "bindings": out, "notes": notes})
}

// computeBindingsDiff 比较保存前后的绑定集合（按 channel_id）。
func computeBindingsDiff(before, after []modelcfg.Binding) bindingsDiffOf {
	beforeSet := make(map[uint64]modelcfg.Binding, len(before))
	for _, b := range before {
		beforeSet[b.ChannelID] = b
	}
	afterSet := make(map[uint64]modelcfg.Binding, len(after))
	for _, b := range after {
		afterSet[b.ChannelID] = b
	}
	var d bindingsDiffOf
	for ch, b := range afterSet {
		if old, ok := beforeSet[ch]; !ok {
			d.added = append(d.added, ch)
		} else if old != b {
			d.updated = append(d.updated, ch)
		}
	}
	for ch := range beforeSet {
		if _, ok := afterSet[ch]; !ok {
			d.removed = append(d.removed, ch)
		}
	}
	return d
}

// countBindings 返回模型**可路由**的绑定数（保存绑定后回给抽屉做提示）。
//
// 直接复用 modelcfg.CountUsableBindings：这是「模型能不能被路由」的唯一判据，
// 在这里另写一份 SQL 迟早会与启用闸门算出不同答案（列表说 1、启用说 0）。
func countBindings(modelID string) int64 {
	n, err := modelcfg.CountUsableBindings(db.DB, modelID)
	if err != nil {
		return 0
	}
	return n
}

// bindingStatOf 返回单个模型的绑定计数（与列表同一个 bindingStatsTx）。
//
// 创建/更新模型后要回显"这个模型现在有几条绑定"，口径必须与列表一致；
// 查库失败时返回零值 —— 回显数字错了不该让一次已经成功的写入变成 500。
func bindingStatOf(id string) modelcfg.BindingStat {
	st, err := modelcfg.BindingStats(db.DB, []string{id})
	if err != nil {
		return modelcfg.BindingStat{}
	}
	return st[id]
}
