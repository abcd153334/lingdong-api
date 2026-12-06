package controller

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	specdsl "lingdong-api/internal/relay/spec"
	"lingdong-api/internal/service/audit"
	"lingdong-api/internal/service/contractderive"
	"lingdong-api/internal/service/iconref"
	"lingdong-api/internal/service/spec"
)

// adapterSpecReq 是规格的创建/编辑请求体。
//
// spec 允许省略 slug/label/vendor（由表单字段补齐）；显式写了却与表单不一致会报错，
// 不做静默覆盖——否则运营改了表单却发现列表显示旧值，只能靠猜。
type adapterSpecReq struct {
	Slug   string `json:"slug"`
	Label  string `json:"label"`
	Vendor string `json:"vendor"`
	// Icon 是图标 token（"" | builtin:<key> | upload:<ulid>）。
	// nil = 不修改（更新）/ 空图标（新建）；显式 "" = 清空。
	Icon *string `json:"icon"`
	// Status 缺省（null）= 新建按启用、更新按不改。
	Status *int `json:"status"`
	// Version 仅更新时用于乐观锁；null/0 = 不校验。
	Version *int            `json:"version"`
	Spec    json.RawMessage `json:"spec"`
}

func (r adapterSpecReq) toInput() spec.Input {
	in := spec.Input{Slug: r.Slug, Label: r.Label, Vendor: r.Vendor, Icon: r.Icon, Spec: r.Spec}
	if r.Status != nil {
		in.Status = *r.Status
	}
	if r.Version != nil {
		in.Version = *r.Version
	}
	return in
}

// specLimitsView 是规格编辑器的限额提示（与 relay/spec 的常量同源，不手抄数字）。
type specLimitsView struct {
	MaxEndpoints   int    `json:"max_endpoints"`
	MaxConstKeys   int    `json:"max_const_keys"`
	MaxCopyKeys    int    `json:"max_copy_keys"`
	MaxArrays      int    `json:"max_arrays"`
	MaxArrayItems  int    `json:"max_array_items"`
	MaxStaticQuery int    `json:"max_static_query"`
	MaxPathLen     int    `json:"max_path_len"`
	MaxSpecBytes   int    `json:"max_spec_bytes"`
	MaxSlugLen     int    `json:"max_slug_len"`
	MaxLabelRunes  int    `json:"max_label_runes"`
	PollKeySuffix  string `json:"poll_key_suffix"`
}

func specLimits() specLimitsView {
	return specLimitsView{
		MaxEndpoints:   specdsl.MaxEndpoints,
		MaxConstKeys:   specdsl.MaxConstKeys,
		MaxCopyKeys:    specdsl.MaxCopyKeys,
		MaxArrays:      specdsl.MaxArrays,
		MaxArrayItems:  specdsl.MaxArrayItems,
		MaxStaticQuery: specdsl.MaxStaticQuery,
		MaxPathLen:     specdsl.MaxPathLen,
		MaxSpecBytes:   specdsl.MaxSpecBytes,
		MaxSlugLen:     specdsl.MaxSlugLen,
		MaxLabelRunes:  specdsl.MaxLabelRunes,
		PollKeySuffix:  specdsl.PollKeySuffix,
	}
}

// ListAdminAdapterSpecs 处理 GET /api/admin/adapter-specs。
//
// 同时下发 `endpoints`（可用端点键与模态）与 `limits`：
// 规格编辑器必须"只能选平台认得的端点"，让前端硬编码端点清单必然会漂移——
// 后端新增端点后前端下拉里没有，运营以为不支持。
func ListAdminAdapterSpecs(c *gin.Context) {
	items, err := spec.List(c.Request.Context())
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"items": items, "endpoints": apidocSpecEndpointViews(), "limits": specLimits()})
}

// GetAdminAdapterSpec 处理 GET /api/admin/adapter-specs/{id}（含 DSL 原文）。
func GetAdminAdapterSpec(c *gin.Context) {
	id, ok := specID(c)
	if !ok {
		return
	}
	item, err := spec.Get(c.Request.Context(), id)
	if err != nil {
		respondSpecErr(c, err)
		return
	}
	response.OK(c, gin.H{"item": item, "endpoints": apidocSpecEndpointViews(), "limits": specLimits()})
}

// CreateAdminAdapterSpec 处理 POST /api/admin/adapter-specs。
func CreateAdminAdapterSpec(c *gin.Context) {
	var req adapterSpecReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	in := req.toInput()
	// owner 只从登录态取，不接受请求体：否则任何管理员都能把归属改成别人。
	in.OwnerID = c.GetUint64("user_id")
	item, err := spec.Create(c.Request.Context(), in)
	if err != nil {
		respondSpecErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAdapterSpecCreate, "adapter_spec",
		strconv.FormatUint(item.ID, 10), gin.H{"slug": item.Slug, "endpoints": item.Endpoints})
	rebuildModelsBySpec(item.Slug)
	afterChange(c.Request.Context(), "adapter_spec.create")
	response.OK(c, gin.H{"item": item})
}

// UpdateAdminAdapterSpec 处理 PUT /api/admin/adapter-specs/{id}。
func UpdateAdminAdapterSpec(c *gin.Context) {
	id, ok := specID(c)
	if !ok {
		return
	}
	var req adapterSpecReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	// 更新前读一次状态，用于保留「启停独立留痕」的既有语义。
	// 读取失败不阻断更新（Update 自己会返回 NotFound 等真实错误）。
	before, _ := spec.Get(c.Request.Context(), id)
	item, err := spec.Update(c.Request.Context(), id, req.toInput())
	if err != nil {
		respondSpecErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAdapterSpecUpdate, "adapter_spec",
		strconv.FormatUint(id, 10), gin.H{"slug": item.Slug, "label": item.Label, "status": item.Status, "version": item.Version})
	if before != nil && before.Status != item.Status {
		audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAdapterSpecStatus, "adapter_spec",
			strconv.FormatUint(id, 10), gin.H{"status": item.Status, "from": before.Status})
	}
	// 规格内容决定「这个模型对外有哪些扩展字段」，改完必须重算模型契约与文档投影。
	rebuildModelsBySpec(item.Slug)
	afterChange(c.Request.Context(), "adapter_spec.update")
	response.OK(c, gin.H{"item": item})
}

// SetAdapterSpecStatus 处理 PATCH /api/admin/adapter-specs/{id}/status。
//
// 保留独立 PATCH 给"只想启停"的调用方，审计动作与 packages 的启停同规矩。
// 管理弹窗为了不让状态切换与代码/图标保存产生版本竞争，会把 status 放在
// 同一个 PUT 里提交；UpdateAdminAdapterSpec 在状态真正变化时补记同一条
// ActionAdapterSpecStatus，因此两条写路径的审计语义一致。
func SetAdapterSpecStatus(c *gin.Context) {
	id, ok := specID(c)
	if !ok {
		return
	}
	var req struct {
		Status *int `json:"status"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Status == nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if err := spec.SetStatus(c.Request.Context(), id, *req.Status); err != nil {
		respondSpecErr(c, err)
		return
	}
	if item, gerr := spec.Get(c.Request.Context(), id); gerr == nil && item != nil {
		rebuildModelsBySpec(item.Slug)
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAdapterSpecStatus, "adapter_spec",
		strconv.FormatUint(id, 10), gin.H{"status": *req.Status})
	afterChange(c.Request.Context(), "adapter_spec.status")
	response.OK(c, nil)
}

// GetAdapterSpecImpact 处理 GET /api/admin/adapter-specs/{id}/impact。
//
// 返回「删这份规格会影响谁」：引用渠道、绑定模型、模型声明的端点。
// 删除确认框必须先读它 —— 后端仍会二次拒绝（ErrInUse），前端只是提前告知。
func GetAdapterSpecImpact(c *gin.Context) {
	id, ok := specID(c)
	if !ok {
		return
	}
	imp, err := spec.ImpactOf(c.Request.Context(), id, iconref.BrowserBase)
	if err != nil {
		respondSpecErr(c, err)
		return
	}
	response.OK(c, gin.H{"impact": imp})
}

// DeleteAdminAdapterSpec 处理 DELETE /api/admin/adapter-specs/{id}（仍被渠道引用时拒绝）。
func DeleteAdminAdapterSpec(c *gin.Context) {
	id, ok := specID(c)
	if !ok {
		return
	}
	item, _ := spec.Get(c.Request.Context(), id)
	if err := spec.Delete(c.Request.Context(), id); err != nil {
		respondSpecErr(c, err)
		return
	}
	if item != nil {
		rebuildModelsBySpec(item.Slug)
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionAdapterSpecDelete, "adapter_spec",
		strconv.FormatUint(id, 10), nil)
	afterChange(c.Request.Context(), "adapter_spec.delete")
	response.OK(c, nil)
}

// rebuildModelsBySpec 重算使用该规格的渠道所绑定模型的契约。
//
// reference_audio 等扩展字段来自规格 request_fields；规格变了而契约不重建，
// 运行期会根据旧契约拒绝/接受错误的字段。
func rebuildModelsBySpec(slug string) {
	if strings.TrimSpace(slug) == "" {
		return
	}
	ids, err := contractderive.ModelsBySpec(db.DB, slug)
	if err != nil {
		return
	}
	contractderive.RebuildModels(db.DB, ids, "adapter_spec")
}

func specID(c *gin.Context) (uint64, bool) {
	id, err := strconv.ParseUint(strings.TrimSpace(c.Param("id")), 10, 64)
	if err != nil || id == 0 {
		response.FailDef(c, errs.InvalidParam)
		return 0, false
	}
	return id, true
}

// respondSpecErr 把服务层错误映射成对外错误码。
//
// 字段级校验失败必须带回字段名与原因：规格是手写/由 AI 生成的 JSON，
// 只说"参数不合法"等于让运营从 200 行 JSON 里猜哪一行错了。
func respondSpecErr(c *gin.Context, err error) {
	switch {
	case errors.Is(err, spec.ErrNotFound):
		response.FailDef(c, errs.NotFound)
	case errors.Is(err, spec.ErrSlugTaken):
		response.FailDef(c, errs.AdapterSpecExists)
	case errors.Is(err, spec.ErrInUse):
		response.FailDef(c, errs.AdapterSpecInUse)
	case errors.Is(err, spec.ErrConflict):
		response.FailDef(c, errs.AdapterSpecConflict)
	case errors.Is(err, spec.ErrSlugImmutable):
		response.FailDef(c, errs.AdapterSpecInvalid.WithMessage(err.Error()))
	default:
		// 字段名必须一起返回：规格是手写/由 AI 生成的 JSON，只说"参数不合法"
		// 等于让运营从两百行 JSON 里猜哪一行错了。
		if field, msg := specdsl.AsFieldError(err); msg != "" {
			if field != "" {
				msg = field + "：" + msg
			}
			response.FailDef(c, errs.AdapterSpecInvalid.WithMessage(msg))
			return
		}
		response.FailDefMsg(c, errs.AdapterSpecInvalid, err.Error())
	}
}

// apidocSpecEndpointViews 供详情页复用（列表与详情下发的端点视图必须一致）。
func apidocSpecEndpointViews() []gin.H {
	eps := apidoc.SpecEndpoints()
	views := make([]gin.H, 0, len(eps))
	for _, ep := range eps {
		views = append(views, gin.H{
			"key":      ep.Key,
			"kind":     string(ep.Kind),
			"modality": ep.Modality,
			"async":    ep.Async,
		})
	}
	return views
}
