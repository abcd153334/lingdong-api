package controller

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/audit"
	"lingdong-api/internal/service/contractderive"
	"lingdong-api/internal/service/iconref"
	"lingdong-api/internal/service/lifecycle"
	"lingdong-api/internal/service/modelcfg"
	"lingdong-api/internal/service/pricing"
	"lingdong-api/internal/service/systemconfig"
)

// rebuildContract 在商业事实/绑定变化后立即重编译契约。
//
// 失败只记录日志、不影响主操作：管理台仍能保存价格，下一次绑定或覆盖保存会再试。
func rebuildContract(modelID string) {
	if modelID == "" {
		return
	}
	_, issues, err := contractderive.Rebuild(db.DB, modelID, 0)
	if err != nil {
		logger.L().Warn("重建模型契约失败", zap.String("model", modelID), zap.Error(err))
		return
	}
	for _, issue := range issues {
		logger.L().Warn("模型契约推导问题",
			zap.String("model", modelID), zap.String("code", issue.Code), zap.String("message", issue.Message))
	}
}

// CreateAdminModel 处理 POST /api/admin/models。
func CreateAdminModel(c *gin.Context) {
	var req adminModelReq
	if err := c.ShouldBindJSON(&req); err != nil {
		// 带上原文：spec_prices 的严格解码会指出"哪个键/哪个字段不合法"
		// （价格写成小数、沿用已废弃的 _quota 键名），只回"参数错误"等于让运营盲试。
		response.FailDef(c, errs.InvalidParam.WithMessage("请求体不合法："+err.Error()))
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" {
		response.FailDef(c, errs.InvalidParam.WithMessage("模型 ID 不能为空"))
		return
	}
	// 展示名的兜底已下沉到 modelcfg.Build（nil/空 → ID），这里不再重复设置：
	// 两处兜底必然分叉，而创建与更新必须共用同一条路径。
	in, err := modelInputOf(req)
	if err != nil {
		response.FailDef(c, errs.InvalidParam.WithMessage(err.Error()))
		return
	}
	// 写库只走 modelcfg.CreateTx：vendor 存在性、墓碑物理清理、8 条价格 lane
	// 的换算与符号校验、落库列清单都在它里面。这里再写一遍就是第二真相源
	// —— 历史缺陷（负价不拦、1h 列名写错、只改价把能力写没）全是这么来的。
	// 创建时附带的那一条绑定：走与单条绑定完全相同的校验（CreateTx 内部调
	// NormalizeBindings，严格口径）。任一不合法整个事务回滚 —— 不允许留下
	// 「模型建好了但绑定没建成」的半截状态（那会让模型在目录里不可路由）。
	var initial []modelcfg.Binding
	if b := req.InitialBinding; b != nil {
		initial = []modelcfg.Binding{{
			ChannelID: b.ChannelID, AdapterID: strings.TrimSpace(b.AdapterID),
			UpstreamModel: strings.TrimSpace(b.UpstreamModel),
			Weight:        b.Weight, Priority: b.Priority,
			Enabled: b.Enabled == nil || *b.Enabled,
		}}
	}
	var (
		created   *model.Model
		bindNotes []modelcfg.BindingNote
	)
	if err := db.DB.Transaction(func(tx *gorm.DB) error {
		var e error
		created, bindNotes, e = modelcfg.CreateTxWithNotes(tx, in, initial)
		return e
	}); err != nil {
		respondModelErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), "model.create", "model", created.ID, gin.H{"vendor": created.Vendor})
	rebuildContract(created.ID)
	// 新模型的出厂文档由重算补齐（Reconcile 会给新建的组补一份事实模板并直接发布）：
	// 单独再调一次「按模型补文案」，判据与组级不同，迟早出现「补了又被组的规则盖掉」的拉锯。
	reconcileDocs("model.create", created.ID)
	snap, _ := pricing.Get()
	// 绑定数用与列表同一个口径（`bindingCounts` = 启用绑定 ∩ 启用渠道）：
	// 新建时带了 `initial_binding` 却回 0，前端刚建的模型立刻显示"未绑定"。
	warnings := specPriceWarnings(created)
	for _, n := range bindNotes {
		warnings = append(warnings, n.Message)
	}
	response.OK(c, gin.H{
		"item":     toAdminModelItem(created, vendorOf(snap, created.Vendor), bindingStatOf(created.ID), iconref.BrowserBase, contractVersionOf(created.ID)),
		"warnings": warnings,
	})
}

// specPriceWarnings 返回按规格计价模型的**非阻断**价格告警（保存成功后随响应回前端）。
//
// 为什么在这里重算而不是让 modelcfg.Build 透传：Build 的返回签名被 presets、
// agent 提案两条路径复用，为了一条提示改签名，波及面远大于收益；
// ValidateSpecPrices 是纯函数，重算一次的成本可以忽略。
//
// 为什么必须回前端：这些告警描述的是「配置合法但会长期少收/多收」的事实
// （兜底价不在档位区间、素材价缺失、单位疑似填错）。只写日志等于没发生 ——
// 运营不会去看服务端日志，月底对账才会发现差额。
func specPriceWarnings(m *model.Model) []string {
	out := make([]string, 0, 4)
	if m == nil || m.BillingMode != model.BillingModeSpec {
		return out
	}
	_, warnings, err := modelcfg.ValidateSpecPrices(m.Modality, m.SpecPrices)
	if err != nil {
		return out
	}
	return append(out, warnings...)
}

// UpdateAdminModel 处理 PUT /api/admin/models/{id}（改价后必须失效定价缓存）。
func UpdateAdminModel(c *gin.Context) {
	id := c.Param("id")
	m, ok := requireModel(c, id)
	if !ok {
		return
	}
	var req adminModelReq
	if err := c.ShouldBindJSON(&req); err != nil {
		// 与创建同一口径：带上原文，价目结构错误要能指出字段。
		response.FailDef(c, errs.InvalidParam.WithMessage("请求体不合法："+err.Error()))
		return
	}
	req.ID = id
	in, err := modelInputOf(req)
	if err != nil {
		response.FailDef(c, errs.InvalidParam.WithMessage(err.Error()))
		return
	}
	// 与创建同一条路径（UpdateTx 内含 FillMissing + Build + 全列写 + version+1）。
	// 人工路径不启用 CAS（expectVersion=0），但**仍然 version+1**：
	// 否则 AI 提案拿着过期 version 也能通过乐观锁，把运营刚做的修改静默覆盖。
	var next *model.Model
	if err := db.DB.Transaction(func(tx *gorm.DB) error {
		var e error
		next, e = modelcfg.UpdateTx(tx, in, req.Version)
		if e != nil {
			return e
		}
		// 价目只做**自洽**校验（档位键可落库、单价非负、默认价能解释），
		// 不再校验「上游能不能出这个档」：那是厂商官方文档的事实，
		// 代码替它判定只会在上游扩容时误杀可用组合（且型号换上游后旧上限更荒谬）。
		return nil
	}); err != nil {
		respondModelErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), "model.update", "model", id, gin.H{"vendor": next.Vendor, "billing_mode": next.BillingMode})
	rebuildContract(id)
	// P2-20：改价必须留 before/after。原实现只记了 vendor/quota_type，价格争议发生时
	// 无法回答「上一版是多少」，等于没有审计价值（ActionModelRatioUpdate 早已定义却从未使用）。
	if before, after := modelPriceAudit(m), modelPriceAudit(next); !samePriceAudit(before, after) {
		audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionModelRatioUpdate, "model", id,
			gin.H{"before": before, "after": after})
	}
	reconcileDocs("model.update", id)
	response.OK(c, gin.H{"item": toAdminModelItem(next, vendorOf2(next.Vendor), bindingStatOf(id), iconref.BrowserBase, contractVersionOf(id)), "warnings": specPriceWarnings(next)})
}

// ToggleAdminModel 处理 PATCH /api/admin/models/{id}（仅切换启用态）。
func ToggleAdminModel(c *gin.Context) {
	m, ok := requireModel(c, c.Param("id"))
	if !ok {
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Enabled == nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	// 走 modelcfg：唯一区别是它会把 version 一起 +1，
	// 否则 AI 提案的乐观锁看不见「运营刚把模型下架」，apply 时静默覆盖。
	if err := modelcfg.SetEnabledTx(db.DB, m.ID, *req.Enabled); err != nil {
		respondModelErr(c, err)
		return
	}
	pricing.InvalidatePricingCache()
	// 单条启停属状态变更：设计 §4.9.8 模型域状态动作即 model.batch_status（无独立 toggle 动作）
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionModelBatchStatus, "model", m.ID, gin.H{"enabled": *req.Enabled})
	reconcileDocs("model.toggle", m.ID)
	response.OK(c, gin.H{"enabled": *req.Enabled})
}

// DeleteAdminModel 处理 DELETE /api/admin/models/{id}（单事务级联删除）。
//
// 不再要求先停用/解绑：同一事务内锁定模型、清理 modality_defaults 中的显式默认引用、
// 软删模型并硬删绑定/契约/能力配置。历史 tasks/usages/call_io 以模型 ID 字符串留存，不清理。
func DeleteAdminModel(c *gin.Context) {
	id := c.Param("id")
	m, ok := requireModel(c, id)
	if !ok {
		return
	}
	var (
		unbound     int64
		defaultsRaw json.RawMessage
		cleared     []string
	)
	if err := db.DB.Transaction(func(tx *gorm.DB) error {
		var locked model.Model
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", m.ID).First(&locked).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return modelcfg.ErrNotFound
			}
			return err
		}
		if err := tx.Model(&model.ModelBinding{}).Where("model_id = ?", m.ID).Count(&unbound).Error; err != nil {
			return err
		}
		raw, removed, err := systemconfig.RemoveModelFromModalityDefaultsTx(tx, m.ID)
		if err != nil {
			return err
		}
		defaultsRaw, cleared = raw, removed
		return modelcfg.DeleteTx(tx, m.ID)
	}); err != nil {
		if errors.Is(err, modelcfg.ErrNotFound) {
			response.FailDef(c, errs.ModelNotFound)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	if len(defaultsRaw) > 0 {
		systemconfig.PublishModalityDefaults(defaultsRaw)
	}
	lifecycle.AfterChange()
	if cleared == nil {
		cleared = []string{}
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), "model.delete", "model", m.ID, gin.H{
		"vendor":           m.Vendor,
		"modality":         m.Modality,
		"unbound":          unbound,
		"cleared_defaults": cleared,
	})
	response.OK(c, gin.H{"deleted": m.ID, "unbound": unbound, "cleared_defaults": cleared})
}

// reconcileDocs 是模型/绑定侧的统一后置入口（与渠道侧同一个管线）。
//
// 只剩「定价快照失效」：那份缓存 10s，不失效的话同一份配置在两个读路径上
// 会给出不同答案。**文档不再跟着模型变** —— 族是静态白名单，新增或下架一个模型
// 不会多出也不会少掉任何一页；「适用模型」在每次投影时按在售集合现算。
func reconcileDocs(...any) { lifecycle.AfterChange() }

// modelInputOf 把请求体搬成 modelcfg.Input。
//
// 刻意"只搬运、不做判断"：价格换算、符号校验、半免费一致性、计费方式与模态
// 的互斥、is_free 派生都在 modelcfg.Build —— 这也是 AI 编排走的那条路径。
// 这里一旦开始做判断，就又变成"人工一套、AI 一套"。
func modelInputOf(req adminModelReq) (modelcfg.Input, error) {
	in := modelcfg.Input{
		ID:              strings.TrimSpace(req.ID),
		DisplayName:     req.DisplayName,
		Description:     req.Description,
		Icon:            req.Icon,
		Vendor:          req.Vendor,
		Modality:        req.Modality,
		Enabled:         req.Enabled,
		ContextWindow:   req.ContextWindow,
		MaxOutputTokens: req.MaxOutputTokens,
	}
	if req.BillingMode != nil {
		in.BillingMode = strings.TrimSpace(*req.BillingMode)
		in.BillingModeSet = true
	}
	if req.Tags != nil {
		in.TagsSet = true
		in.Tags = *req.Tags
	}
	in.Prices = model.Prices{
		Input: req.InputPrice, Output: req.OutputPrice,
		Cache: req.CachePrice, CacheCreate: req.CacheCreatePrice,
		CacheCreate1h: req.CacheCreatePrice1h,
		Image:         req.ImagePrice, Audio: req.AudioPrice,
		AudioOutput: req.AudioOutputPrice,
		Call:        req.CallPrice,
	}
	in.ClearPrices = req.ClearPrices
	// 去掉空串（前端「没勾任何通道」会下发空数组或空串，空串不该被当成非法通道名）。
	if len(in.ClearPrices) > 0 {
		names := make([]string, 0, len(in.ClearPrices))
		for _, n := range in.ClearPrices {
			if n = strings.TrimSpace(n); n != "" {
				names = append(names, n)
			}
		}
		in.ClearPrices = names
	}
	if req.SpecPrices != nil {
		in.SpecPrices = *req.SpecPrices
		in.SpecPricesSet = true
	}
	return in, nil
}

// respondModelErr 把 modelcfg 的错误翻成对外的错误码。
//
// 字段级错误必须带原文透出：运营看到"输出价不能为负数"才知道改哪，
// 只回 invalid_param 等于让他自己猜。
func respondModelErr(c *gin.Context, err error) {
	var fe *modelcfg.FieldError
	switch {
	case errors.As(err, &fe):
		// 图标错误单独给码：选择器要据此提示"重新选/重新上传"，与"价格填错了"是
		// 两种完全不同的处置动作。
		if fe.Field == "icon" {
			response.FailDef(c, errs.IconInvalid)
			return
		}
		response.FailDef(c, errs.InvalidParam.WithMessage(fe.Message))
	case errors.Is(err, modelcfg.ErrModelExists):
		response.FailDef(c, errs.ModelExists)
	case errors.Is(err, modelcfg.ErrNotFound):
		response.FailDef(c, errs.ModelNotFound)
	case errors.Is(err, modelcfg.ErrVersionConflict):
		response.FailDef(c, errs.ModelConflict)
	case errors.Is(err, modelcfg.ErrPriceMissing):
		response.FailDef(c, errs.InvalidParam.WithMessage("模型尚未配置完整价格，请先在编辑页填写价格并保存"))
	case errors.Is(err, modelcfg.ErrNoUsableBinding):
		// 启用一致性是**配置**问题而不是服务端故障：必须 400 并把「怎么做」说出来，
		// 否则运营只会看到"启用失败"，然后在模型页反复点。
		response.FailDef(c, errs.InvalidParam.WithMessage(modelcfg.ErrNoUsableBinding.Error()))
	case errors.Is(err, modelcfg.ErrNoEnabledBinding):
		// 创建时带了一条 enabled=false 的初始绑定会走到这里。哨兵自带的文案带包名前缀，
		// 直接下发对运营是噪音，所以用固定中文（信息量不变）。
		response.FailDef(c, errs.InvalidParam.WithMessage("至少要有一条启用的绑定，否则模型不会进入目录"))
	default:
		response.FailDef(c, errs.Internal)
	}
}

// normalizeSpecPrices 归一化并按规格价目校验（唯一实现：modelcfg → billing）。
//
// 保留本函数只为「不落库、只校验」的复用方（测试/预览）；落库路径由
// modelcfg.Build 内部再校验一次，两边共用同一个 ValidateSpecPrices。
func normalizeSpecPrices(modality string, sp model.SpecPrices) (model.SpecPrices, error) {
	normalized, _, err := modelcfg.ValidateSpecPrices(modality, sp)
	if err != nil {
		return sp, err
	}
	return normalized, nil
}

// validSpecPrices 保留为「只判合法、不关心归一化结果」的入口（测试与复用方使用）。
func validSpecPrices(modality string, sp model.SpecPrices) error {
	_, err := normalizeSpecPrices(modality, sp)
	return err
}

// modelPriceAudit 提取与计费直接相关的字段（改价审计的 before/after 快照）。
func modelPriceAudit(m *model.Model) gin.H {
	if m == nil {
		return gin.H{}
	}
	return gin.H{
		"billing_mode": m.BillingMode,
		"enabled":      m.Enabled,
		"prices":       m.Prices,
		"spec_prices":  m.SpecPrices,
	}
}

// samePriceAudit 判断两份价格快照是否等价（等价就不写「改价」审计，避免刷无意义的行）。
func samePriceAudit(a, b gin.H) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return string(ja) == string(jb)
}
