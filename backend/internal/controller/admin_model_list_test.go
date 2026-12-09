package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/pricing"
)

// withModelListDB 在绑定测试基座上补 vendors（vendorList 从定价快照取，快照要查这张表）。
func withModelListDB(t *testing.T) *gorm.DB {
	t.Helper()
	gdb := withBindingDB(t)
	if err := gdb.AutoMigrate(&model.Vendor{}); err != nil {
		t.Fatalf("迁移 vendors 失败: %v", err)
	}
	if err := gdb.Create(&model.Vendor{ID: "openai", Name: "OpenAI"}).Error; err != nil {
		t.Fatalf("造供应商失败: %v", err)
	}
	// 快照是全局单例：先失效，结束时再失效一次，避免把已 DROP 的 schema 留在缓存里
	// 让后续包级测试读到脏数据。
	pricing.InvalidatePricingCache()
	t.Cleanup(pricing.InvalidatePricingCache)
	return gdb
}

// TestListModelsFiltersByChannelAndEnabled 覆盖「模型服务」右栏的两个查询维度。
//
// 为什么这两个参数必须由后端过滤而不是前端筛：
//   - 渠道下可能有几百个模型，前端全量拉再筛会让首屏等一次全表；
//   - `channel_id` 的语义是「存在一条绑定（**不看绑定启停**）」——
//     若把它写成「绑定也启用才算」，停用一条绑定模型会从右栏凭空消失，
//     运营会以为解绑成功，实际还在库里。
func TestListModelsFiltersByChannelAndEnabled(t *testing.T) {
	gdb := withModelListDB(t)

	bound := model.Model{ID: "m-bound", DisplayName: "已绑定", Vendor: "openai", Modality: "chat", Enabled: true}
	other := model.Model{ID: "m-other", DisplayName: "未绑定", Vendor: "openai", Modality: "chat", Enabled: false}
	for _, m := range []*model.Model{&bound, &other} {
		if err := gdb.Select("*").Create(m).Error; err != nil {
			t.Fatalf("造模型失败: %v", err)
		}
	}
	// `enabled` 带 default:true，Create 会把零值换成列默认值（`Select("*")` 也拦不住，
	// 见铁律「GORM Create 把零值+default 列换成列默认值」）。要造停用模型只能再补一次 UPDATE。
	if err := gdb.Model(&model.Model{}).Where("id = ?", "m-other").Update("enabled", false).Error; err != nil {
		t.Fatalf("停用模型失败: %v", err)
	}
	ch := makeChannel(t, gdb, "右栏渠道")
	// 绑定本身设为**停用**：正好验证「channel_id 不看绑定启停」。
	if err := gdb.Table("model_bindings").Create(map[string]any{
		"model_id": "m-bound", "channel_id": ch.ID, "upstream_model": "up-bound",
		"weight": 2, "priority": 3, "enabled": false,
	}).Error; err != nil {
		t.Fatalf("造绑定失败: %v", err)
	}
	pricing.InvalidatePricingCache()

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/models", ListAdminModels)
	type bindJSON struct {
		UpstreamModel string `json:"upstream_model"`
		Weight        int    `json:"weight"`
		Priority      int    `json:"priority"`
		Enabled       bool   `json:"enabled"`
	}
	type itemJSON struct {
		ID      string    `json:"id"`
		Enabled bool      `json:"enabled"`
		Binding *bindJSON `json:"binding"`
	}
	// 平台信封：{code,message,data:{items,total,...}}
	get := func(q string) []itemJSON {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/models"+q, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("列表应 200，实际 %d：%s", w.Code, w.Body.String())
		}
		var body struct {
			Data struct {
				Items []itemJSON `json:"items"`
				Total int        `json:"total"`
			} `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("解析响应失败: %v（原文 %s）", err, w.Body.String())
		}
		if body.Data.Items == nil {
			t.Fatalf("items 必须是数组，不能是 null（原文 %s）", w.Body.String())
		}
		return body.Data.Items
	}

	// ① 按渠道过滤：只剩已绑定的那个，且带出这条绑定的全部字段
	items := get("?channel_id=" + strconv.FormatUint(ch.ID, 10))
	if len(items) != 1 || items[0].ID != "m-bound" {
		t.Fatalf("channel_id 应只返回已绑定的模型，实际 %+v", items)
	}
	b := items[0].Binding
	if b == nil {
		t.Fatal("带 channel_id 时必须回带 binding（右栏要显示上游名/权重/启停）")
	}
	if b.UpstreamModel != "up-bound" || b.Weight != 2 || b.Priority != 3 || b.Enabled {
		t.Fatalf("binding 内容不符: %+v", b)
	}

	// ② 渠道 + 模型启用态：停用的 m-other 被 enabled=true 排除，结果仍是空
	if got := get("?channel_id=" + strconv.FormatUint(ch.ID, 10) + "&enabled=false"); len(got) != 0 {
		t.Fatalf("m-bound 是启用的，enabled=false 应为空，实际 %+v", got)
	}

	// ③ 只按模型启用态：应只剩 m-bound
	got := get("?enabled=true")
	if len(got) != 1 || got[0].ID != "m-bound" {
		t.Fatalf("enabled=true 应只返回启用的模型，实际 %+v", got)
	}
	if got[0].Binding != nil {
		t.Fatal("不带 channel_id 时不应下发 binding（没有渠道上下文，binding 无意义）")
	}

	// ④ 非法参数明确 400，而不是静默当成"不过滤"
	for _, q := range []string{"?channel_id=abc", "?enabled=maybe"} {
		req := httptest.NewRequest(http.MethodGet, "/models"+q, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400，实际 %d", q, w.Code)
		}
	}
}

// TestListModelsModalityAndBoundChannels 覆盖本次新增的两个面：
//   - modality 必须后端过滤，非法值 400；
//   - 全部模型视图下发 bound_channels（id + usable），渠道视图不下发；
//   - bound_channels 的条数必须等于 bindings_total（同一套 JOIN 口径）。
func TestListModelsModalityAndBoundChannels(t *testing.T) {
	gdb := withModelListDB(t)

	chat := model.Model{ID: "m-chat", DisplayName: "对话模型", Vendor: "openai", Modality: "chat", Enabled: true}
	image := model.Model{ID: "m-image", DisplayName: "图像模型", Vendor: "openai", Modality: "image", Enabled: true}
	for _, m := range []*model.Model{&chat, &image} {
		if err := gdb.Select("*").Create(m).Error; err != nil {
			t.Fatalf("造模型失败: %v", err)
		}
	}
	chOn := makeChannel(t, gdb, "启用渠道")
	chOff := makeChannel(t, gdb, "停用渠道")
	if err := gdb.Model(&model.Channel{}).Where("id = ?", chOff.ID).Update("status", 2).Error; err != nil {
		t.Fatalf("停用渠道失败: %v", err)
	}
	for _, chID := range []uint64{chOn.ID, chOff.ID} {
		if err := gdb.Table("model_bindings").Create(map[string]any{
			"model_id": "m-chat", "channel_id": chID, "upstream_model": "m-chat",
			"weight": 1, "priority": 1, "enabled": true,
		}).Error; err != nil {
			t.Fatalf("造绑定失败: %v", err)
		}
	}
	pricing.InvalidatePricingCache()

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/models", ListAdminModels)

	type chanJSON struct {
		ID     uint64 `json:"id"`
		Usable bool   `json:"usable"`
	}
	type itemJSON struct {
		ID            string     `json:"id"`
		Bindings      int64      `json:"bindings"`
		BindingsTotal int64      `json:"bindings_total"`
		BoundChannels []chanJSON `json:"bound_channels"`
	}
	type bodyJSON struct {
		Data struct {
			Items []itemJSON `json:"items"`
		} `json:"data"`
	}
	call := func(q string, want int) bodyJSON {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/models"+q, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s 应 %d，实际 %d：%s", q, want, w.Code, w.Body.String())
		}
		var body bodyJSON
		if want == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("解析响应失败: %v（原文 %s）", err, w.Body.String())
			}
		}
		return body
	}

	// ① 模态下推
	body := call("?modality=image&page=1&page_size=20", http.StatusOK)
	if len(body.Data.Items) != 1 || body.Data.Items[0].ID != "m-image" {
		t.Fatalf("modality=image 应只返回图像模型，实际 %+v", body.Data.Items)
	}
	// ② 非法模态 400
	call("?modality=bogus", http.StatusBadRequest)

	// ②-2 表头可排序字段必须都被后端接受，避免点击表头 400
	for _, sort := range []string{"display_name", "vendor", "billing_mode", "enabled"} {
		call("?sort="+sort+":asc&page=1&page_size=20", http.StatusOK)
	}
	call("?sort=act:asc&page=1&page_size=20", http.StatusBadRequest)

	// ③ 全部模型：bound_channels 与计数同口径，usable 正确
	body = call("?page=1&page_size=20", http.StatusOK)
	byID := map[string]itemJSON{}
	for _, it := range body.Data.Items {
		byID[it.ID] = it
	}
	got, ok := byID["m-chat"]
	if !ok {
		t.Fatalf("全部模型应包含 m-chat，实际 %+v", body.Data.Items)
	}
	if got.Bindings != 1 || got.BindingsTotal != 2 {
		t.Fatalf("m-chat 计数应为 1 可路由 / 2 绑定，实际 %+v", got)
	}
	if int64(len(got.BoundChannels)) != got.BindingsTotal {
		t.Fatalf("bound_channels 条数(%d) 必须等于 bindings_total(%d)", len(got.BoundChannels), got.BindingsTotal)
	}
	var usable, unusable int
	for _, c := range got.BoundChannels {
		if c.Usable {
			usable++
		} else {
			unusable++
		}
	}
	if usable != 1 || unusable != 1 {
		t.Fatalf("应 1 条可路由 + 1 条不可路由，实际 usable=%d unusable=%d", usable, unusable)
	}
	if img := byID["m-image"]; len(img.BoundChannels) != 0 {
		t.Fatalf("未绑定模型不应下发 bound_channels，实际 %+v", img.BoundChannels)
	}

	// ④ 渠道视图不下发 bound_channels，仍只下发 binding
	body = call("?channel_id="+strconv.FormatUint(chOn.ID, 10)+"&page=1&page_size=20", http.StatusOK)
	for _, it := range body.Data.Items {
		if len(it.BoundChannels) != 0 {
			t.Fatalf("渠道视图不应下发 bound_channels，实际 %+v", it)
		}
	}
}

// TestListModelsInCatalog 验证“下游”状态：保存契约 + 已上架 + 编译通过 → true；
// 没有契约行 → false。
func TestListModelsInCatalog(t *testing.T) {
	gdb := withModelListDB(t)

	image := model.Model{
		ID: "m-image-contract", DisplayName: "图像契约模型", Vendor: "openai",
		Modality: "image", BillingMode: model.BillingModeSpec, Enabled: true,
	}
	image.SpecPrices = model.SpecPrices{
		Kind:      billing.SpecKindPerImage,
		TierPrice: map[string]int64{"1K": 100000},
	}
	chat := model.Model{
		ID: "m-chat-plain", DisplayName: "普通对话模型", Vendor: "openai",
		Modality: "chat", BillingMode: model.BillingModeTokens, Enabled: true,
	}
	for _, m := range []*model.Model{&image, &chat} {
		if err := gdb.Select("*").Create(m).Error; err != nil {
			t.Fatalf("造模型失败: %v", err)
		}
	}
	ch := makeChannel(t, gdb, "启用渠道")
	if err := gdb.Table("model_bindings").Create(map[string]any{
		"model_id": "m-image-contract", "channel_id": ch.ID,
		"upstream_model": "m-image-contract", "weight": 1, "priority": 1, "enabled": true,
	}).Error; err != nil {
		t.Fatalf("造绑定失败: %v", err)
	}
	pricing.InvalidatePricingCache()

	raw := []byte(`{
		"capability": "image",
		"capabilities": {"features": ["t2i"]},
		"params": [{"key":"prompt","label":"提示词","type":"string","control":"textarea","target":{"in":"body","name":"prompt"}}],
		"operations": [{"shape":"image.generate"}],
		"limits": {}
	}`)
	base := uint64(0)
	if _, err := contract.Save(gdb, "m-image-contract", raw, 7, &base); err != nil {
		t.Fatalf("保存契约失败: %v", err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/models", ListAdminModels)

	type itemJSON struct {
		ID              string `json:"id"`
		ContractVersion uint64 `json:"contract_version"`
		InCatalog       bool   `json:"in_catalog"`
	}
	type bodyJSON struct {
		Data struct {
			Items []itemJSON `json:"items"`
		} `json:"data"`
	}
	req := httptest.NewRequest(http.MethodGet, "/models?page=1&page_size=20", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("列表应 200，实际 %d：%s", w.Code, w.Body.String())
	}
	var body bodyJSON
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	byID := make(map[string]itemJSON, len(body.Data.Items))
	for _, it := range body.Data.Items {
		byID[it.ID] = it
	}
	if got := byID["m-image-contract"]; !got.InCatalog || got.ContractVersion != 1 {
		t.Fatalf("已保存契约且已上架应 in_catalog=true / version=1，实际 %+v", got)
	}
	if got := byID["m-chat-plain"]; got.InCatalog || got.ContractVersion != 0 {
		t.Fatalf("无契约模型应 in_catalog=false / version=0，实际 %+v", got)
	}
}
