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
	"lingdong-api/internal/relay/adapters"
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
	endpoints := contractEndpointsOf(m.ID)
	// 所有启用渠道 + 当前已有绑定的渠道（含停用渠道上的存量绑定）。
	// 绑定面板只需要给“看得到的行”算 fit，不需要把全站渠道都算一遍。
	ids := make([]uint64, 0, len(bindings)+8)
	for _, b := range bindings {
		ids = append(ids, b.ChannelID)
	}
	var enabledChannels []model.Channel
	if err := db.DB.Select("id", "name", "adapter_id", "status").
		Where("deleted_at IS NULL AND status = ?", model.ChannelStatusEnabled).
		Find(&enabledChannels).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	for _, ch := range enabledChannels {
		ids = append(ids, ch.ID)
	}
	var channels []model.Channel
	if len(ids) > 0 {
		if err := db.DB.Select("id", "name", "adapter_id", "status").
			Where("id IN ? AND deleted_at IS NULL", ids).Find(&channels).Error; err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
	}
	// 适配器能力缓存：同一适配器在多条渠道上只算一次。
	type adapterFit struct {
		modalityOK bool
		missing    []string
	}
	cache := map[string]adapterFit{}
	fitOf := func(adapterID string) adapterFit {
		if f, ok := cache[adapterID]; ok {
			return f
		}
		f := adapterFit{
			modalityOK: modelcfg.AdapterSatisfiesModality(db.DB, adapterID, m.Modality),
			missing:    []string{},
		}
		for _, ep := range endpoints {
			if !modelcfg.AdapterCoversEndpoint(db.DB, adapterID, ep) {
				f.missing = append(f.missing, ep)
			}
		}
		cache[adapterID] = f
		return f
	}
	fit := make(map[uint64]bindingFit, len(channels))
	for _, ch := range channels {
		native := fitOf(ch.AdapterID)
		openai := fitOf("openai")
		defaultAdapter, _, _ := modelcfg.ResolveBindingAdapter(db.DB, ch.AdapterID, "", m.Modality)
		def := fitOf(defaultAdapter)
		options := make([]bindingAdapterOption, 0, 2)
		if ch.AdapterID != "openai" {
			options = append(options, bindingAdapterOption{
				ID: ch.AdapterID, Label: adapterLabelOf(ch.AdapterID), ModalityOK: native.modalityOK,
				MissingEndpoints: native.missing,
			})
		}
		options = append(options, bindingAdapterOption{
			ID: "openai", Label: "OpenAI 兼容", ModalityOK: openai.modalityOK,
			MissingEndpoints: openai.missing,
		})
		fit[ch.ID] = bindingFit{
			DefaultAdapterID: defaultAdapter,
			AdapterOptions:   options,
			ModalityOK:       native.modalityOK || openai.modalityOK,
			NativeOK:         native.modalityOK,
			OpenAIOK:         openai.modalityOK,
			MissingEndpoints: def.missing,
		}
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

func adapterLabelOf(adapterID string) string {
	if m, ok := adapters.MetaOf(adapterID); ok && m.Label != "" {
		return m.Label
	}
	return adapterID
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
	autoDisabled := len(out) == 0 && m.Enabled
	pricing.InvalidatePricingCache()
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionModelBindingsUpdate, "model",
		m.ID, gin.H{
			"added": diff.added, "removed": diff.removed, "updated": diff.updated,
			"version": req.Version + 1, "auto_disabled": autoDisabled,
		})
	// 绑定决定「模型是否在售」与契约端点，文档归属必须跟着重算。
	rebuildContract(m.ID)
	reconcileDocs("model.binding", m.ID)
	// version 必须回传：面板保存成功后继续改、再保存时要用新版本做 CAS，
	// 缺了它前端还拿旧版本 → 一次必然的假 409（D2）。
	response.OK(c, gin.H{"version": req.Version + 1, "bindings": out, "notes": notes, "auto_disabled": autoDisabled})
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
