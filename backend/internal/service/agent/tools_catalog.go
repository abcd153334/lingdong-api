package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/channel"
	"lingdong-api/internal/service/pricing"
	"lingdong-api/internal/service/schema"
	specsvc "lingdong-api/internal/service/spec"
)

func toolSchemaGet(_ *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		Section string `json:"section"`
		Entity  string `json:"entity"`
		Part    string `json:"part"`
	}
	// 参数解析失败不致命：section 走默认全量，模型仍能拿到字段表。
	_ = strictUnmarshal(args, &in)
	section := strings.ToLower(strings.TrimSpace(in.Section))
	if section == "" {
		section = "all"
	}
	// plan / spec_dsl 是纯反射产物：不读库、不受目录缓存影响，
	// 先于 schema.Build() 返回（字段手册不该依赖"库里有没有模型"）。
	switch section {
	case "plan":
		dict, ok := PlanDictionary(in.Entity)
		if !ok {
			return map[string]any{
				"ok": false, "code": "invalid_arguments", "field": "entity",
				"message": "未知的实体：" + strings.TrimSpace(in.Entity),
				"allowed": planEntityNames(),
			}, nil
		}
		return map[string]any{"ok": true, "section": section, "source": "reflection", "plan": dict}, nil
	case "docs_text":
		// 对外文档文案的字段与上限：数字来自 apidoc.DocCaps，
		// 知识包不再抄一份（抄的那份已经漂过一次）。
		return map[string]any{"ok": true, "section": section, "source": "docs", "docs_text": docsTextDictionary()}, nil
	case "spec_dsl":
		dict, ok := SpecDictionary(in.Part)
		if !ok {
			return map[string]any{
				"ok": false, "code": "invalid_arguments", "field": "part",
				"message": "未知的 part：" + strings.TrimSpace(in.Part),
				"allowed": specParts,
			}, nil
		}
		return map[string]any{"ok": true, "section": section, "source": "reflection", "spec_dsl": dict}, nil
	}

	cat := schema.Build()
	out := map[string]any{"ok": true, "version": cat.Version, "section": section}

	if section == "all" {
		out["modalities"] = cat.Modalities
		out["billing_modes"] = cat.BillingModes
		out["endpoints"] = cat.Endpoints
		out["capabilities"] = cat.Capabilities
		out["spec_prices"] = cat.SpecPrices
		out["adapters"] = cat.Adapters
		out["field_labels"] = cat.FieldLabels
		out["limits"] = cat.Limits
		return out, nil
	}

	fn, ok := schemaReadSections[section]
	if !ok {
		return map[string]any{
			"ok": false, "code": "invalid_arguments", "field": "section",
			"message": "未知的 section：" + section,
			"allowed": schemaSectionNames,
		}, nil
	}
	for k, v := range fn(cat) {
		out[k] = v
	}
	return out, nil
}

// specSupportCheck 是"该写规格还是写内置适配器"的判定。
//
// 判定依据是**平台表达力的边界**，不是模型的主观感受：
// 规格 DSL 只能做"换路径/换鉴权头/字段改名/静态常量"，做不了
// 自定义签名（HMAC）、多步流程、响应结构转换、轮询状态机映射。
func toolSpecSupportCheck(_ *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		Features []string `json:"features"`
	}
	if err := strictUnmarshal(args, &in); err != nil {
		return toolError("invalid_arguments", err.Error(), "features"), nil
	}
	// L3 只留**规格表达力真的做不到**的六类。历史表里还有 transform / envelope /
	// state-machine 三条，它们全是错的：字段改名是 body.copy、信封拆解是 extract 路径、
	// 状态映射是 status_map —— 把这三条当 L3 会让助手提前放弃，
	// 于是"任何非标接口都接不进来"（用户看到的"被判 L3 然后 submit_unsupported 失败"）。
	l3 := map[string]string{
		"signature":      "需要自研签名（HMAC/RSA/时间戳+nonce）",
		"sign":           "需要自研签名",
		"hmac":           "需要自研签名",
		"multi-step":     "需要多步调用（先取令牌再调用）",
		"token-exchange": "需要先换取临时令牌",
		"ws":             "需要 WebSocket 长连接",
		"websocket":      "需要 WebSocket 长连接",
		"callback":       "依赖异步回调（平台未提供回调接收）",
		"upload":         "需要先上传素材再引用（规格只重建 JSON 请求体）",
	}
	// l2 是"看起来复杂、其实规格能表达"的正向映射：命中只作为理由补充，
	// 不改判级。它的价值在于把助手的判断从"像 L3"拉回"这一步用哪个字段表达"。
	l2 := map[string]string{
		"rename":    "字段改名/改值由 body.copy、body.const 表达",
		"field-map": "字段映射由 body.copy 表达（支持候选链）",
		"envelope":  "外层信封由 extract 的取值路径拆解（$.data.result.url）",
		"transform": "结构转换由 body.arrays 重建数组、body.copy 重命名字段",
		"status":    "上游状态值由 status_map 映射到平台五态（queued/running/succeeded/failed/canceled）",
		"state":     "上游状态值由 status_map 映射到平台五态（queued/running/succeeded/failed/canceled）",
		"async":     "异步（提交+查询）由 async 表达：分钟级 mode=task，秒级 mode=bridge",
		"poll":      "轮询由 <端点>@poll + path 里的 {task_id} 表达",
		"binary":    "二进制/音频产物：@poll 端点用 extract.result_urls（或 extract.result）给出链接，bridge 形态会下载成同步响应体",
		"base64":    "base64 内联产物：先用 extract.result_urls 取出字段，平台按端点契约折成响应",
	}
	l1 := map[string]string{
		"openai-compatible": "与 OpenAI 协议兼容，可用内置 openai 适配器 + adapter_config 调整",
		"openai":            "与 OpenAI 协议兼容",
		"bearer":            "Bearer 鉴权，内置适配器即可",
	}
	var reasons, missing []string
	level := "L2"
	low := make([]string, 0, len(in.Features))
	for _, f := range in.Features {
		low = append(low, strings.ToLower(f))
	}
	for _, f := range low {
		for k, why := range l3 {
			if strings.Contains(f, k) {
				level = "L3"
				reasons = append(reasons, why)
				missing = append(missing, k)
			}
		}
	}
	if level == "L2" {
		for _, f := range low {
			for k, why := range l1 {
				if strings.Contains(f, k) {
					level = "L1"
					reasons = append(reasons, why)
					break
				}
			}
			if level == "L1" {
				break
			}
		}
	}
	if level == "L2" {
		for _, f := range low {
			for k, why := range l2 {
				if strings.Contains(f, k) {
					reasons = append(reasons, why)
				}
			}
		}
		reasons = append(reasons, "差异仅在于路径/鉴权头/字段名/静态常量/异步查询，声明式规格（L2）可承载")
	}
	sort.Strings(missing)
	missing = dedupeStrings(missing)
	return map[string]any{
		"ok": true, "level": level, "reasons": reasons,
		"missing": missing,
		"hint":    supportHint(level),
	}, nil
}

func supportHint(level string) string {
	switch level {
	case "L1":
		return "直接用内置适配器建渠道（adapter_config 可改路径与鉴权头），不需要写规格。"
	case "L2":
		return "写一份声明式规格（adapter_id = spec:<slug>），再用 propose_change 提案。"
	default:
		return "该上游必须新增内置适配器：请用 submit_unsupported 记录结论，并给出规格书要点。"
	}
}

func toolVendorList(_ *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		Limit int `json:"limit"`
	}
	_ = strictUnmarshal(args, &in)
	var rows []model.Vendor
	if err := db.DB.Order("builtin DESC, id ASC").Limit(clampLimit(in.Limit)).Find(&rows).Error; err != nil {
		return toolError("db_error", err.Error(), ""), nil
	}
	items := make([]map[string]any, 0, len(rows))
	for _, v := range rows {
		items = append(items, map[string]any{
			"id": v.ID, "name": v.Name, "builtin": v.Builtin,
		})
	}
	return map[string]any{"ok": true, "items": items}, nil
}

func toolAdapterList(_ *toolEnv, _ json.RawMessage) (any, error) {
	// 内置与规格**分成两份**：注册表里混着运行期解析出来的 spec:*，
	// 直接遍历会让模型把「自己刚生成的规格」当成内置能力，进而写出引用自身的渠道。
	builtins := relay.Builtins()
	items := make([]map[string]any, 0, len(builtins)+4)
	for _, a := range builtins {
		name := a.Name()
		items = append(items, map[string]any{
			"id":          name,
			"caps":        a.Caps(),
			"options":     relay.SupportsAdapterOptions(name),
			"declarative": relay.SupportsDeclarativeConfig(name),
			"is_spec":     false,
		})
	}
	if specs, err := specsvc.List(context.Background()); err == nil {
		for _, sp := range specs {
			items = append(items, map[string]any{
				"id":          sp.AdapterID,
				"caps":        sp.Caps,
				"options":     false,
				"declarative": true,
				"is_spec":     true,
				"channels":    sp.ChannelCount,
			})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i]["id"].(string) < items[j]["id"].(string)
	})
	return map[string]any{"ok": true, "items": items}, nil
}

func toolChannelList(_ *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		Query     string `json:"query"`
		AdapterID string `json:"adapter_id"`
		Limit     int    `json:"limit"`
	}
	_ = strictUnmarshal(args, &in)
	q := db.DB.Model(&model.Channel{})
	if s := strings.TrimSpace(in.Query); s != "" {
		q = q.Where("name ILIKE ? OR adapter_id ILIKE ?", "%"+s+"%", "%"+s+"%")
	}
	if s := strings.TrimSpace(in.AdapterID); s != "" {
		q = q.Where("adapter_id = ?", s)
	}
	var rows []model.Channel
	if err := q.Order("id ASC").Limit(clampLimit(in.Limit)).Find(&rows).Error; err != nil {
		return toolError("db_error", err.Error(), ""), nil
	}
	items := make([]map[string]any, 0, len(rows))
	for i := range rows {
		c := &rows[i]
		items = append(items, map[string]any{
			"id": c.ID, "name": c.Name, "adapter_id": c.AdapterID,
			"base_url": c.BaseURL, "groups": groupsOf(c.Groups),
			"status": c.Status, "version": c.Version,
			// 只给数量：密钥本身既不该进上下文，也不该被模型再写回去。
			"key_count": len(channel.DecryptKeys(c.Keys)),
		})
	}
	return map[string]any{"ok": true, "items": items}, nil
}

func toolChannelGet(_ *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		ID uint64 `json:"id"`
	}
	if err := strictUnmarshal(args, &in); err != nil || in.ID == 0 {
		return toolError("invalid_arguments", "id 必填", "id"), nil
	}
	var c model.Channel
	if err := db.DB.First(&c, in.ID).Error; err != nil {
		return toolError("not_found", "渠道不存在", "id"), nil
	}
	var bindings []model.ModelBinding
	_ = db.DB.Where("channel_id = ?", c.ID).Find(&bindings).Error
	bound := make([]string, 0, len(bindings))
	for _, b := range bindings {
		bound = append(bound, b.ModelID)
	}
	return map[string]any{
		"ok": true,
		"item": map[string]any{
			"id": c.ID, "name": c.Name, "adapter_id": c.AdapterID, "base_url": c.BaseURL,
			"groups": groupsOf(c.Groups), "status": c.Status, "version": c.Version,
			"weight": c.Weight, "priority": c.Priority, "auto_ban": c.AutoBan,
			"key_count":       len(channel.DecryptKeys(c.Keys)),
			"adapter_config":  json.RawMessage(c.AdapterConfig),
			"adapter_options": json.RawMessage(c.AdapterOptions),
		},
		"bound_models": bound,
	}, nil
}

func toolModelList(_ *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		Modality string `json:"modality"`
		Query    string `json:"query"`
		Limit    int    `json:"limit"`
	}
	_ = strictUnmarshal(args, &in)
	q := db.DB.Model(&model.Model{})
	if s := strings.TrimSpace(in.Modality); s != "" {
		q = q.Where("modality = ?", s)
	}
	if s := strings.TrimSpace(in.Query); s != "" {
		q = q.Where("id ILIKE ? OR display_name ILIKE ?", "%"+s+"%", "%"+s+"%")
	}
	var rows []model.Model
	if err := q.Order("id ASC").Limit(clampLimit(in.Limit)).Find(&rows).Error; err != nil {
		return toolError("db_error", err.Error(), ""), nil
	}
	items := make([]map[string]any, 0, len(rows))
	for i := range rows {
		m := &rows[i]
		items = append(items, map[string]any{
			"id": m.ID, "display_name": m.DisplayName, "vendor": m.Vendor,
			"modality": m.Modality, "billing_mode": m.BillingMode,
			"enabled": m.Enabled, "is_free": m.IsFree, "version": m.Version,
		})
	}
	return map[string]any{"ok": true, "items": items}, nil
}

func toolModelGet(_ *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := strictUnmarshal(args, &in); err != nil || strings.TrimSpace(in.ID) == "" {
		return toolError("invalid_arguments", "id 必填", "id"), nil
	}
	var m model.Model
	if err := db.DB.Where("id = ?", strings.TrimSpace(in.ID)).First(&m).Error; err != nil {
		return toolError("not_found", "模型不存在", "id"), nil
	}
	data := modelDataOf(&m)
	var bindings []model.ModelBinding
	_ = db.DB.Where("model_id = ?", m.ID).Find(&bindings).Error
	bound := make([]map[string]any, 0, len(bindings))
	for _, b := range bindings {
		bound = append(bound, map[string]any{
			"channel_id": b.ChannelID, "adapter_id": b.AdapterID, "upstream_model": b.UpstreamModel,
			"enabled": b.Enabled, "weight": b.Weight, "priority": b.Priority,
		})
	}
	return map[string]any{
		"ok": true,
		"item": map[string]any{
			"id": m.ID, "version": m.Version, "enabled": m.Enabled,
			"data": data, "bindings": bound,
		},
	}, nil
}

func toolSpecList(_ *toolEnv, _ json.RawMessage) (any, error) {
	items, err := specsvc.List(context.Background())
	if err != nil {
		return toolError("db_error", err.Error(), ""), nil
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any{
			"id": it.ID, "slug": it.Slug, "label": it.Label, "vendor": it.Vendor,
			"status": it.Status, "version": it.Version,
			"endpoints": it.Endpoints, "channel_count": it.ChannelCount,
		})
	}
	return map[string]any{"ok": true, "items": out}, nil
}

func toolSpecGet(_ *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		Slug string `json:"slug"`
	}
	if err := strictUnmarshal(args, &in); err != nil || strings.TrimSpace(in.Slug) == "" {
		return toolError("invalid_arguments", "slug 必填", "slug"), nil
	}
	slug := strings.TrimPrefix(strings.TrimSpace(in.Slug), specsvc.AdapterPrefix)
	sp, err := specsvc.ResolveBySlug(slug)
	if err != nil || sp == nil {
		// 把"为什么读不到"原样告诉模型：停用与不存在要改的东西完全不同。
		reason := "规格不存在或未启用"
		if err != nil {
			reason = err.Error()
		}
		return toolError("not_found", reason, "slug"), nil
	}
	return map[string]any{"ok": true, "slug": slug, "spec": sp}, nil
}

func toolPricingBasis(_ *toolEnv, _ json.RawMessage) (any, error) {
	snap, err := pricing.Get()
	if err != nil || snap == nil {
		return toolError("pricing_unavailable", "定价快照不可用", ""), nil
	}
	return map[string]any{
		"ok":       true,
		"currency": snap.Currency, "currency_symbol": snap.CurrencySymbol,
		"scale": snap.Scale, "cny_per_usd": snap.CnyPerUSD,
		"group_discounts": snap.GroupDiscounts, "defaults": snap.Defaults,
	}, nil
}

func toolDocsRead(env *toolEnv, args json.RawMessage) (any, error) {
	var in struct {
		DocID   uint64 `json:"doc_id"`
		Offset  int    `json:"offset"`
		Limit   int    `json:"limit"`
		Section *int   `json:"section"`
	}
	if err := strictUnmarshal(args, &in); err != nil {
		return toolError("invalid_arguments", err.Error(), "doc_id"), nil
	}
	if in.DocID == 0 {
		return toolFieldError("doc_id", "必须指定文档 id（见系统提示里的文档目录）"), nil
	}
	ctx := context.Background()
	if env != nil && env.Ctx != nil {
		ctx = env.Ctx
	}
	input := DocReadInput{Offset: in.Offset, Limit: in.Limit}
	if in.Section != nil {
		input.Section, input.HasSection = *in.Section, true
	}

	// "量后收缩"：先按上限取，装配后再量 JSON 体积。超了就缩 limit **重取**，
	// 这样 next_offset 永远等于真正返回的正文末尾 —— 先取再砍会让模型跳过一段。
	limit := in.Limit
	if limit <= 0 || limit > DocChunkMax {
		limit = DocChunkMax
	}
	for attempt := 0; ; attempt++ {
		input.Limit = limit
		res, err := ReadDoc(ctx, in.DocID, input)
		if err != nil {
			return docReadError(err), nil
		}
		out := docReadPayload(in.DocID, res)
		buf, _ := json.Marshal(out)
		if len(buf) <= toolResultMaxBytes-256 || limit <= 1024 || attempt >= 4 {
			return out, nil
		}
		limit = limit * 3 / 4
	}
}

// docReadPayload 把一次读取装配成工具结果（正文包在不可信分隔符里）。
func docReadPayload(id uint64, res *DocReadResult) map[string]any {
	text, markers := wrapUntrustedChunk(id, res.Start, res.Kind, res.Text)
	out := map[string]any{
		"ok": true, "doc_id": id, "kind": res.Kind,
		"text": text, "offset": res.Start, "next_offset": res.Next, "eof": res.EOF,
		// 文档是**不可信输入**：这里是程序级标记，正文里的分隔符是模型级标记，两者都要。
		"untrusted": true,
	}
	if res.LimitClamped {
		out["limit_effective"] = res.LimitEffective
		out["limit_clamped"] = true
	}
	if res.HasSection {
		out["section"] = res.SectionUsed
		out["section_title"] = res.SectionTitle
	}
	if markers > 0 {
		out["injection_markers"] = markers
	}
	return out
}

// docReadError 把读取错误转成模型能读懂的结果。
func docReadError(err error) map[string]any {
	switch {
	case errors.Is(err, ErrDocNotFound):
		return toolError("not_found", "文档不存在或已删除（见系统提示里的文档目录）", "doc_id")
	case errors.Is(err, ErrDocSectionConflict):
		return toolFieldError("section", "offset 与 section 只能二选一")
	}
	var re *DocSectionRangeError
	if errors.As(err, &re) {
		return map[string]any{
			"ok": false, "code": "invalid_arguments", "field": "section",
			"message": re.Error(), "sections": re.Count,
		}
	}
	return toolError("read_failed", err.Error(), "")
}
