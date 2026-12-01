package controller

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	// 注册内置适配器：绑定校验会按 adapter_id 查适配器能力，
	// 没注册时任何绑定都会被判成「适配器不支持」。
	_ "lingdong-api/internal/relay/adapters"
)

const bindingTestSchema = "ld_test_model_binding"

func withBindingDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("LD_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 LD_TEST_DSN，跳过绑定写入集成用例")
	}
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + bindingTestSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+bindingTestSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.Model{}, &model.ModelBinding{}, &model.Channel{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + bindingTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

// bindingRouter 只挂整组绑定的两条路由（与 router.go 的注册完全一致）。
func bindingRouter(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/models/:id/bindings", GetModelBindings)
	r.PUT("/models/:id/bindings", ApplyModelBindings)
	return r
}

// putAll 发一次整组绑定写入（body 直接带 bindings 数组；version 自动取当前值）。
func putAll(t *testing.T, r *gin.Engine, modelID string, bindingsJSON string) *httptest.ResponseRecorder {
	t.Helper()
	var m model.Model
	if err := db.DB.Where("id = ?", modelID).First(&m).Error; err != nil {
		t.Fatalf("读模型版本失败: %v", err)
	}
	body := `{"version":` + strconv.Itoa(m.Version) + `,"bindings":` + bindingsJSON + `}`
	req := httptest.NewRequest(http.MethodPut, "/models/"+modelID+"/bindings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// makeChannel 造一个渠道（status 列带 default:1，停用态必须补一次 UPDATE）。
func makeChannel(t *testing.T, gdb *gorm.DB, name string) model.Channel {
	t.Helper()
	ch := model.Channel{
		Name: name, AdapterID: "openai", BaseURL: "https://api.example.com",
		Keys: model.MustJSON([]string{"enc"}), MultiKeyMode: "random",
		Groups: model.MustJSON([]string{"default"}), Weight: 1, Priority: 1, Status: 1, AutoBan: true,
	}
	if err := gdb.Select("*").Create(&ch).Error; err != nil {
		t.Fatalf("造渠道失败: %v", err)
	}
	return ch
}

// TestApplyBindingsNormalizesEnabledTrue 锁住人工路径的唯一归一。
//
// 新语义「勾选即绑定且启用」下，controller 的 toModelBinding 恒写 enabled=true：
// 旧前端/老 API 即使显式传 false 也不会再落库成停用。真正的停用能力只剩 AI 提案
// 的 OpDisable（SetBindingEnabledTx），那条路径的 GORM 零值回归在 modelcfg 包
// bindings_replace_test.go 里独立守着，不依赖本测试。
func TestApplyBindingsNormalizesEnabledTrue(t *testing.T) {
	gdb := withBindingDB(t)
	m := model.Model{ID: "gpt-4o", DisplayName: "GPT-4o", Vendor: "openai", Modality: "chat", BillingMode: model.BillingModeTokens, Enabled: true,
		Endpoints: model.MustJSON([]string{"chat/completions"})}
	if err := gdb.Select("*").Create(&m).Error; err != nil {
		t.Fatalf("造模型失败: %v", err)
	}
	ch := makeChannel(t, gdb, "c1")
	r := bindingRouter(t)

	w := putAll(t, r, "gpt-4o", `[{"channel_id":`+strconv.FormatUint(ch.ID, 10)+`,"weight":3,"enabled":false,"upstream_model":"gpt-4o"}]`)
	if w.Code != http.StatusOK {
		t.Fatalf("保存绑定应 200，实际 %d：%s", w.Code, w.Body.String())
	}
	var row model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", "gpt-4o", ch.ID).First(&row).Error; err != nil {
		t.Fatalf("读取绑定失败: %v", err)
	}
	if !row.Enabled {
		t.Fatal("人工提交 enabled=false 必须归一为启用（勾选即绑定且启用）")
	}
	if row.Weight != 3 {
		t.Fatalf("权重应为 3，实际 %d", row.Weight)
	}

	// 反向：enabled=true 仍应正常写入。
	if w := putAll(t, r, "gpt-4o", `[{"channel_id":`+strconv.FormatUint(ch.ID, 10)+`,"weight":3,"enabled":true,"upstream_model":"gpt-4o"}]`); w.Code != http.StatusOK {
		t.Fatalf("二次保存应 200，实际 %d：%s", w.Code, w.Body.String())
	}
	row = model.ModelBinding{}
	if err := gdb.Where("model_id = ? AND channel_id = ?", "gpt-4o", ch.ID).First(&row).Error; err != nil {
		t.Fatalf("读取绑定失败: %v", err)
	}
	if !row.Enabled {
		t.Fatal("enabled=true 应正常写入")
	}
}

// TestApplyBindingsValidatesInput 覆盖「写进去不报错、运行期才炸」的输入。
func TestApplyBindingsValidatesInput(t *testing.T) {
	gdb := withBindingDB(t)
	m := model.Model{ID: "gpt-4o-mini", DisplayName: "mini", Vendor: "openai", Modality: "chat", Enabled: true,
		Endpoints: model.MustJSON([]string{"chat/completions"})}
	if err := gdb.Select("*").Create(&m).Error; err != nil {
		t.Fatalf("造模型失败: %v", err)
	}
	ch1 := makeChannel(t, gdb, "c1")
	ch2 := makeChannel(t, gdb, "c2")
	r := bindingRouter(t)

	// ① 不存在的渠道 → 400（NormalizeReplace 报 FieldError）。
	w := putAll(t, r, "gpt-4o-mini", `[{"channel_id":999999,"upstream_model":"u"}]`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("不存在的渠道应 400，实际 %d：%s", w.Code, w.Body.String())
	}
	var n int64
	if err := gdb.Model(&model.ModelBinding{}).Where("model_id = ?", m.ID).Count(&n).Error; err != nil {
		t.Fatalf("统计绑定失败: %v", err)
	}
	if n != 0 {
		t.Fatalf("校验失败时不应落库，实际 %d 条", n)
	}

	// ② 权重越界 → 400
	if w := putAll(t, r, "gpt-4o-mini", `[{"channel_id":`+strconv.FormatUint(ch2.ID, 10)+`,"weight":100000,"upstream_model":"u"}]`); w.Code != http.StatusBadRequest {
		t.Fatalf("权重越界应 400，实际 %d：%s", w.Code, w.Body.String())
	}

	// ③ 覆盖语义：整组回传，最后一次为准。
	if w := putAll(t, r, "gpt-4o-mini", `[{"channel_id":`+strconv.FormatUint(ch1.ID, 10)+`,"weight":2,"upstream_model":"u"}]`); w.Code != http.StatusOK {
		t.Fatalf("首次绑定应 200，实际 %d：%s", w.Code, w.Body.String())
	}
	if w := putAll(t, r, "gpt-4o-mini", `[{"channel_id":`+strconv.FormatUint(ch1.ID, 10)+`,"weight":5,"upstream_model":"u2"}]`); w.Code != http.StatusOK {
		t.Fatalf("覆盖绑定应 200，实际 %d：%s", w.Code, w.Body.String())
	}
	var rows []model.ModelBinding
	if err := gdb.Where("model_id = ?", m.ID).Find(&rows).Error; err != nil {
		t.Fatalf("读取绑定失败: %v", err)
	}
	if len(rows) != 1 || rows[0].Weight != 5 || rows[0].UpstreamModel != "u2" {
		t.Fatalf("应按渠道覆盖成 1 条且取最后一次的值，实际 %+v", rows)
	}

	// ④ 空上游名 → 200，且必须原样落库（空 = 与模型 ID 同名）。
	if w := putAll(t, r, "gpt-4o-mini", `[{"channel_id":`+strconv.FormatUint(ch2.ID, 10)+`,"upstream_model":"  "}]`); w.Code != http.StatusOK {
		t.Fatalf("空上游名应 200（空 = 同名），实际 %d：%s", w.Code, w.Body.String())
	}
	var empty model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", "gpt-4o-mini", ch2.ID).Take(&empty).Error; err != nil {
		t.Fatalf("应写入到渠道 %d 的绑定: %v", ch2.ID, err)
	}
	if empty.UpstreamModel != "" {
		t.Fatalf("空上游名必须原样落库，实际 %q", empty.UpstreamModel)
	}
}

// TestApplyBindingsLeavesOtherChannelsUntouched 守「差量落库」的核心：
// 改 A 渠道不重建 B 渠道的行（id + created_at 一个字节都不动）。
//
// 整组替换曾是硬删重建：改 A 的权重会把 B 的行一起删掉重插，id 与 created_at 全变；
// 两人同时改同一模型的不同渠道时，后写者会把对方改动覆盖回旧值。
func TestApplyBindingsLeavesOtherChannelsUntouched(t *testing.T) {
	gdb := withBindingDB(t)
	m := model.Model{ID: "gpt-4o", DisplayName: "GPT-4o", Vendor: "openai", Modality: "chat", Enabled: true,
		Endpoints: model.MustJSON([]string{"chat/completions"})}
	if err := gdb.Select("*").Create(&m).Error; err != nil {
		t.Fatalf("造模型失败: %v", err)
	}
	ch1 := makeChannel(t, gdb, "c1")
	ch2 := makeChannel(t, gdb, "c2")
	r := bindingRouter(t)

	// 一次整组提交两条。
	w := putAll(t, r, "gpt-4o", `[{"channel_id":`+strconv.FormatUint(ch1.ID, 10)+`,"weight":1,"upstream_model":"u1"},{"channel_id":`+strconv.FormatUint(ch2.ID, 10)+`,"weight":9,"upstream_model":"u2"}]`)
	if w.Code != http.StatusOK {
		t.Fatalf("绑定两条应 200，实际 %d：%s", w.Code, w.Body.String())
	}

	var before2 model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", "gpt-4o", ch2.ID).First(&before2).Error; err != nil {
		t.Fatalf("读取 ch2 绑定失败: %v", err)
	}

	// 只改 ch1 的权重，ch2 原样回传。
	w = putAll(t, r, "gpt-4o", `[{"channel_id":`+strconv.FormatUint(ch1.ID, 10)+`,"weight":4,"upstream_model":"u1"},{"channel_id":`+strconv.FormatUint(ch2.ID, 10)+`,"weight":9,"upstream_model":"u2"}]`)
	if w.Code != http.StatusOK {
		t.Fatalf("改 ch1 应 200，实际 %d：%s", w.Code, w.Body.String())
	}

	var after2 model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", "gpt-4o", ch2.ID).First(&after2).Error; err != nil {
		t.Fatalf("读取 ch2 绑定失败: %v", err)
	}
	if after2.ID != before2.ID || !after2.CreatedAt.Equal(before2.CreatedAt) || after2.Weight != 9 {
		t.Fatalf("改 ch1 不应动 ch2：before=%+v after=%+v", before2, after2)
	}
}

// TestApplyBindingsRejectsZeroUsableOnSale 在售模型清空绑定的边界。
func TestApplyBindingsRejectsZeroUsableOnSale(t *testing.T) {
	gdb := withBindingDB(t)
	m := model.Model{ID: "gpt-4o", DisplayName: "GPT-4o", Vendor: "openai", Modality: "chat", Enabled: true,
		Endpoints: model.MustJSON([]string{"chat/completions"})}
	if err := gdb.Select("*").Create(&m).Error; err != nil {
		t.Fatalf("造模型失败: %v", err)
	}
	ch := makeChannel(t, gdb, "c1")
	r := bindingRouter(t)
	if w := putAll(t, r, "gpt-4o", `[{"channel_id":`+strconv.FormatUint(ch.ID, 10)+`,"upstream_model":"u"}]`); w.Code != http.StatusOK {
		t.Fatalf("绑定应 200，实际 %d：%s", w.Code, w.Body.String())
	}

	// 在售模型清空 → 400。
	w := putAll(t, r, "gpt-4o", `[]`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("在售模型清空绑定应 400，实际 %d：%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "先停用该模型") {
		t.Fatalf("400 必须给出可执行建议，实际：%s", w.Body.String())
	}
	var still int64
	if err := gdb.Model(&model.ModelBinding{}).Where("model_id = ?", m.ID).Count(&still).Error; err != nil {
		t.Fatalf("统计绑定失败: %v", err)
	}
	if still != 1 {
		t.Fatalf("被拒的请求不应改动库内绑定，实际剩 %d 条", still)
	}

	// 先停用模型 → 再清空：200 且真的硬删干净。
	if err := gdb.Model(&model.Model{}).Where("id = ?", m.ID).Update("enabled", false).Error; err != nil {
		t.Fatalf("停用模型失败: %v", err)
	}
	if w := putAll(t, r, "gpt-4o", `[]`); w.Code != http.StatusOK {
		t.Fatalf("停用后清空应 200，实际 %d：%s", w.Code, w.Body.String())
	}
	var ghosts int64
	if err := gdb.Unscoped().Model(&model.ModelBinding{}).Where("model_id = ?", m.ID).Count(&ghosts).Error; err != nil {
		t.Fatalf("统计墓碑失败: %v", err)
	}
	if ghosts != 0 {
		t.Fatalf("软删行会永久占用 (model_id, channel_id) 唯一键，实际留了 %d 条墓碑", ghosts)
	}
}

// TestApplyBindingsCASConflict 守 CAS：过期 version → 409 model_conflict。
func TestApplyBindingsCASConflict(t *testing.T) {
	gdb := withBindingDB(t)
	m := model.Model{ID: "gpt-4o", DisplayName: "GPT-4o", Vendor: "openai", Modality: "chat", Enabled: true,
		Endpoints: model.MustJSON([]string{"chat/completions"})}
	if err := gdb.Select("*").Create(&m).Error; err != nil {
		t.Fatalf("造模型失败: %v", err)
	}
	ch := makeChannel(t, gdb, "c1")
	r := bindingRouter(t)
	if w := putAll(t, r, "gpt-4o", `[{"channel_id":`+strconv.FormatUint(ch.ID, 10)+`,"upstream_model":"u"}]`); w.Code != http.StatusOK {
		t.Fatalf("首次绑定应 200，实际 %d：%s", w.Code, w.Body.String())
	}
	// 用过期 version（1，但当前已是 2）→ 409。
	req := httptest.NewRequest(http.MethodPut, "/models/gpt-4o/bindings",
		strings.NewReader(`{"version":1,"bindings":[{"channel_id":`+strconv.FormatUint(ch.ID, 10)+`,"upstream_model":"u"}]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("过期 version 应 409，实际 %d：%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "model_conflict") {
		t.Fatalf("409 应带 model_conflict 码，实际：%s", w.Body.String())
	}
}

// TestGetBindingsReturnsFit 守 GET 契约：返回 model / bindings / fit 三个键。
func TestGetBindingsReturnsFit(t *testing.T) {
	gdb := withBindingDB(t)
	m := model.Model{ID: "gpt-4o", DisplayName: "GPT-4o", Vendor: "openai", Modality: "chat", Enabled: true,
		Endpoints: model.MustJSON([]string{"chat/completions"})}
	if err := gdb.Select("*").Create(&m).Error; err != nil {
		t.Fatalf("造模型失败: %v", err)
	}
	ch := makeChannel(t, gdb, "c1")
	r := bindingRouter(t)
	if w := putAll(t, r, "gpt-4o", `[{"channel_id":`+strconv.FormatUint(ch.ID, 10)+`,"upstream_model":"u"}]`); w.Code != http.StatusOK {
		t.Fatalf("绑定应 200，实际 %d：%s", w.Code, w.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/models/gpt-4o/bindings", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET 应 200，实际 %d：%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, key := range []string{`"model"`, `"bindings"`, `"fit"`} {
		if !strings.Contains(body, key) {
			t.Fatalf("GET 响应缺少 %s：%s", key, body)
		}
	}
	if !strings.Contains(body, `"modality_ok"`) {
		t.Fatalf("fit 应含 modality_ok：%s", body)
	}
}
