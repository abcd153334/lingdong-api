package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/service/contract"
)

// 本文件覆盖 B2-6「绑定校验」的四条规则与存量豁免。
//
// 为什么这些用例必须存在：绑定是**唯一**能把「模型」与「渠道」连起来的配置，
// 一旦允许把 chat 模型绑到只做视频的适配器上，表现是「保存成功、每次调用都 400 →
// 记渠道失败 → 熔断」，运营在渠道页看到的是「渠道被自动封禁」，
// 根本不会想到根因是模型绑定。保存期拦住是成本最低的位置。

// upstreamJSON 是绑定必填的上游模型名片段。
//
// 收敛后 `upstream_model` 是硬性必填（它是「上游真名」的唯一真相源），
// 所以每个构造 payload 的用例都必须带上它 —— 以前这里缺省也能保存。
const upstreamJSON = `"upstream_model":"upstream-x"`

// putBindings 以受控上下文调用**整组**绑定接口，返回状态码与响应体。
//
// 整组 PUT 需要 version（乐观锁 CAS），这里先查当前 version 再发，对用例透明。
func putBindings(t *testing.T, modelID string, payload string) (int, string) {
	t.Helper()
	var wrap struct {
		Version  int              `json:"version"`
		Bindings []map[string]any `json:"bindings"`
	}
	if err := json.Unmarshal([]byte(payload), &wrap); err != nil || len(wrap.Bindings) == 0 {
		t.Fatalf("用例 payload 必须是 {\"bindings\":[{...}]}: %s", payload)
	}
	// 整组保存是 CAS：读当前版本作为 expectVersion。
	var m model.Model
	if err := db.DB.Where("id = ?", modelID).First(&m).Error; err != nil {
		t.Fatalf("读模型版本失败: %v", err)
	}
	wrap.Version = m.Version
	raw, err := json.Marshal(wrap)
	if err != nil {
		t.Fatalf("重新序列化失败: %v", err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.PUT("/models/:id/bindings", ApplyModelBindings)
	req := httptest.NewRequest(http.MethodPut, "/models/"+modelID+"/bindings", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// mustCreateModel 造一个模型（Select("*") 保证 enabled/is_free 等零值列真的落库）。
//
// 端点现在由 model_contracts 持有：与模态相符的创作模型要同时种一条契约行，
// 否则测的是一个"没有端点、永远不会被覆盖校验拦住"的假状态。
func mustCreateModel(t *testing.T, gdb *gorm.DB, m model.Model) {
	t.Helper()
	if err := gdb.Select("*").Create(&m).Error; err != nil {
		t.Fatalf("造模型失败: %v", err)
	}
	seedModelContract(t, gdb, m.ID, defaultShapesOf(m.Modality)...)
}

// seedModelContract 直接落一条契约行（只填 operations，facts 读取只需要它）。
func seedModelContract(t *testing.T, gdb *gorm.DB, modelID string, shapes ...string) {
	t.Helper()
	if len(shapes) == 0 {
		return
	}
	payload := contract.Payload{Operations: make([]modelcontract.OperationElement, 0, len(shapes))}
	for _, shape := range shapes {
		payload.Operations = append(payload.Operations, modelcontract.OperationElement{Shape: modelcontract.ShapeID(shape)})
	}
	raw, err := payload.Marshal()
	if err != nil {
		t.Fatalf("序列化契约失败: %v", err)
	}
	row := model.ModelContract{ModelID: modelID, Version: 1, ContractHash: "test", Payload: model.JSON(raw)}
	if err := gdb.Create(&row).Error; err != nil {
		t.Fatalf("造契约失败: %v", err)
	}
}

// defaultShapesOf 按模态给出模板基线操作；非创作模态（embedding/rerank…）返回空。
func defaultShapesOf(modality string) []string {
	switch modality {
	case "chat":
		return []string{"chat.completions"}
	case "image":
		return []string{"image.generate"}
	case "video":
		return []string{"video.submit"}
	case "audio", "tts":
		return []string{"audio.speech"}
	case "music":
		return []string{"music.generate"}
	}
	return nil
}

// mustCreateChannel 造一个渠道并返回其 ID。
func mustCreateChannel(t *testing.T, gdb *gorm.DB, name, adapterID string, status int16) uint64 {
	t.Helper()
	ch := model.Channel{
		Name: name, AdapterID: adapterID, BaseURL: "https://api.example.com",
		Keys: model.MustJSON([]string{"enc"}), MultiKeyMode: "random",
		Groups: model.MustJSON([]string{"default"}),
		Weight: 1, Priority: 1, Status: status, AutoBan: true,
	}
	if err := gdb.Select("*").Create(&ch).Error; err != nil {
		t.Fatalf("造渠道失败: %v", err)
	}
	// status 列声明 default:1，GORM 对零值不写 INSERT 并回填默认值 ——
	// 「造一个停用渠道」必须再补一条 UPDATE，否则测出来永远是启用态。
	if status != 1 {
		if err := gdb.Model(&model.Channel{}).Where("id = ?", ch.ID).
			Update("status", status).Error; err != nil {
			t.Fatalf("置渠道状态失败: %v", err)
		}
	}
	return ch.ID
}

// TestBindingFallsBackToOpenAIWhenNativeUnsupported 断言「渠道原生不支持该模态」自动走 OpenAI 兜底。
//
// autodl 的 SupportsEndpoint 全 false、只做异步视频任务；chat 模型绑它时
// 不应被拒绝，而是把绑定适配器解析成 openai（管理员仍可按显式选择覆盖）。
func TestBindingFallsBackToOpenAIWhenNativeUnsupported(t *testing.T) {
	gdb := withBindingDB(t)
	mustCreateModel(t, gdb, model.Model{ID: "gpt-4o", Vendor: "openai", Modality: "chat", Enabled: true})
	chID := mustCreateChannel(t, gdb, "视频渠道", "autodl", 1)

	code, body := putBindings(t, "gpt-4o",
		`{"bindings":[{"channel_id":`+strconv.FormatUint(chID, 10)+`,"weight":1,`+upstreamJSON+`}]}`)
	if code != http.StatusOK {
		t.Fatalf("原生不支持时应走 OpenAI 兜底并保存，实际 %d：%s", code, body)
	}
	var row model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", "gpt-4o", chID).Take(&row).Error; err != nil {
		t.Fatalf("读取绑定失败: %v", err)
	}
	if row.AdapterID != "openai" {
		t.Fatalf("绑定适配器应为 openai 兜底，实际 %q", row.AdapterID)
	}
}

// TestBindingAllowsTaskAdapterForVideoModel 断言异步任务适配器能绑视频模型。
//
// 判定路径是 TaskEndpointSupported 而不是 SupportsEndpoint：视频是异步任务，没有同步端点。
// 这条用例同时锁死「模态探针走 task 分支」这个细节——写错成同步端点会把所有视频渠道拒掉。
func TestBindingAllowsTaskAdapterForVideoModel(t *testing.T) {
	gdb := withBindingDB(t)
	mustCreateModel(t, gdb, model.Model{ID: "kling-v1", Vendor: "kuaishou", Modality: "video", BillingMode: model.BillingModeSpec, Enabled: true})
	chID := mustCreateChannel(t, gdb, "视频渠道", "autodl", 1)

	code, body := putBindings(t, "kling-v1",
		`{"bindings":[{"channel_id":`+strconv.FormatUint(chID, 10)+`,"weight":1,`+upstreamJSON+`}]}`)
	if code != http.StatusOK {
		t.Fatalf("视频模型绑异步适配器应 200，实际 %d：%s", code, body)
	}
	var row model.ModelBinding
	if err := gdb.Where("model_id = ?", "kling-v1").First(&row).Error; err != nil {
		t.Fatalf("读取绑定失败: %v", err)
	}
	if row.ChannelID != chID {
		t.Fatalf("绑定渠道不符: %+v", row)
	}
}

// TestBindingRejectsDisabledChannelForNewBinding 断言新增绑定必须渠道启用。
func TestBindingRejectsDisabledChannelForNewBinding(t *testing.T) {
	gdb := withBindingDB(t)
	mustCreateModel(t, gdb, model.Model{ID: "gpt-4o", Vendor: "openai", Modality: "chat", Enabled: true})
	chID := mustCreateChannel(t, gdb, "停用渠道", "openai", 0)

	code, body := putBindings(t, "gpt-4o",
		`{"bindings":[{"channel_id":`+strconv.FormatUint(chID, 10)+`,"weight":1,`+upstreamJSON+`}]}`)
	if code != http.StatusBadRequest {
		t.Fatalf("停用渠道新增绑定应 400，实际 %d：%s", code, body)
	}
	if !strings.Contains(body, "停用") {
		t.Fatalf("错误应说明渠道已停用，实际：%s", body)
	}
}

// TestBindingKeepsExistingBindingOnDisabledChannel 断言存量豁免：
// 渠道停用后，模型绑定页仍能保存（否则运营连模型名都改不了）。
//
// 这是整页 PUT 的语义：前端每次都把当前全部绑定回传，
// 只要有一条历史绑定指向停用渠道就整体 400，等于把模型配置页锁死。
func TestBindingKeepsExistingBindingOnDisabledChannel(t *testing.T) {
	gdb := withBindingDB(t)
	mustCreateModel(t, gdb, model.Model{ID: "gpt-4o", Vendor: "openai", Modality: "chat", Enabled: true})
	chID := mustCreateChannel(t, gdb, "渠道A", "openai", 1)
	idStr := strconv.FormatUint(chID, 10)

	if code, body := putBindings(t, "gpt-4o",
		`{"bindings":[{"channel_id":`+idStr+`,"weight":1,`+upstreamJSON+`}]}`); code != http.StatusOK {
		t.Fatalf("首次绑定应 200，实际 %d：%s", code, body)
	}
	// 渠道被停用（运营在渠道页关闭，或自动封禁）。
	if err := gdb.Model(&model.Channel{}).Where("id = ?", chID).Update("status", 0).Error; err != nil {
		t.Fatalf("停用渠道失败: %v", err)
	}
	// 再保存一次（只改权重）必须放行 —— 存量豁免。
	code, body := putBindings(t, "gpt-4o",
		`{"bindings":[{"channel_id":`+idStr+`,"weight":5,"enabled":true,`+upstreamJSON+`}]}`)
	if code != http.StatusOK {
		t.Fatalf("存量绑定应豁免渠道状态校验，实际 %d：%s", code, body)
	}
	var row model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", "gpt-4o", chID).First(&row).Error; err != nil {
		t.Fatalf("读取绑定失败: %v", err)
	}
	if row.Weight != 5 {
		t.Fatalf("权重应更新为 5，实际 %d", row.Weight)
	}
}

// TestBindingEmbeddingModelOnOpenAIChannel 覆盖「模态 + 端点」双闸都通过的正路径。
func TestBindingEmbeddingModelOnOpenAIChannel(t *testing.T) {
	gdb := withBindingDB(t)
	mustCreateModel(t, gdb, model.Model{
		ID: "text-embedding-3", Vendor: "openai", Modality: "embedding", Enabled: true,
	})
	chID := mustCreateChannel(t, gdb, "通用渠道", "openai", 1)
	body := `{"bindings":[{"channel_id":` + strconv.FormatUint(chID, 10) + `,"weight":1,` + upstreamJSON + `}]}`
	if code, resp := putBindings(t, "text-embedding-3", body); code != http.StatusOK {
		t.Fatalf("embedding 模型绑 openai 渠道应 200，实际 %d：%s", code, resp)
	}
}

// TestBindingExplicitUnsupportedAdapterSavesWithWarning 断言显式选择不支持的协议时
// **保存成功但返回告警**，由管理员确认上游实际能力；不再硬拒。
func TestBindingExplicitUnsupportedAdapterSavesWithWarning(t *testing.T) {
	gdb := withBindingDB(t)
	mustCreateModel(t, gdb, model.Model{
		ID: "gpt-4o", Vendor: "openai", Modality: "chat", Enabled: true,
	})
	chID := mustCreateChannel(t, gdb, "视频渠道", "autodl", 1)
	body := `{"bindings":[{"channel_id":` + strconv.FormatUint(chID, 10) +
		`,"adapter_id":"autodl","weight":1,` + upstreamJSON + `}]}`
	code, resp := putBindings(t, "gpt-4o", body)
	if code != http.StatusOK {
		t.Fatalf("显式不支持的协议应保存成功并告警，实际 %d：%s", code, resp)
	}
	if !strings.Contains(resp, "不支持模态") {
		t.Fatalf("响应应包含非阻断告警，实际：%s", resp)
	}
	var row model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", "gpt-4o", chID).Take(&row).Error; err != nil {
		t.Fatalf("读取绑定失败: %v", err)
	}
	if row.AdapterID != "autodl" {
		t.Fatalf("显式协议应原样落库，实际 %q", row.AdapterID)
	}
}

// TestBindingRejectsEmptyUpstream 断言上游模型名必填。
//
// 空 upstream_model 是**合法状态**：= 与模型 ID 同名。
//
// 以前这里是硬错误，理由写的是"同步图像桥会把 model://"//"" 发给上游。但那条桥拿到的
// 是 Candidate.UpstreamModel —— selectCandidates 已把它回落成模型 ID，永远不会是空串。
// 强制必填只会让运营在每个渠道上把同一个名字再抄一遍，并把"没配"这个信息抹掉。
func TestBindingAcceptsEmptyUpstream(t *testing.T) {
	gdb := withBindingDB(t)
	mustCreateModel(t, gdb, model.Model{ID: "gpt-4o", Vendor: "openai", Modality: "chat", Enabled: true})
	chID := mustCreateChannel(t, gdb, "渠道A", "openai", 1)

	code, body := putBindings(t, "gpt-4o",
		fmt.Sprintf(`{"bindings":[{"channel_id":%d,"weight":1,"upstream_model":"  "}]}`, chID))
	if code != http.StatusOK {
		t.Fatalf("空上游名应 200（空 = 同名），实际 %d：%s", code, body)
	}
	var b model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", "gpt-4o", chID).Take(&b).Error; err != nil {
		t.Fatalf("应写入绑定: %v", err)
	}
	if b.UpstreamModel != "" {
		t.Fatalf("空上游名必须原样落库，实际 %q", b.UpstreamModel)
	}
}

// TestBindingWarnsUnsupportedModel 断言「保存成功但给出告警」。
//
// 这是本次改造的核心闭环：多协议适配器（多米）在保存期就能判断某个模型 ID
// 能否被承接。不做硬拦截是因为绑定与渠道配置分属两个页面，合理的操作顺序可能相反；
// 但也不能静默 —— 否则运营只能等用户报障才知道模型用不了。
func TestBindingWarnsUnsupportedModel(t *testing.T) {
	gdb := withBindingDB(t)
	mustCreateModel(t, gdb, model.Model{ID: "zzz-9", Vendor: "duomi", Modality: "image", Enabled: true})
	chID := mustCreateChannel(t, gdb, "多米渠道", "duomiapi", 1)

	code, body := putBindings(t, "zzz-9",
		fmt.Sprintf(`{"bindings":[{"channel_id":%d,"weight":1,"upstream_model":"zzz-9"}]}`, chID))
	if code != http.StatusOK {
		t.Fatalf("预检失败不应阻断保存，实际 %d：%s", code, body)
	}
	if !strings.Contains(body, `"notes":[{"channel_id"`) {
		t.Fatalf("未知模型应产出告警，实际：%s", body)
	}
	if !strings.Contains(body, "未知的多米模型") {
		t.Fatalf("告警应带适配器的原始原因，实际：%s", body)
	}
	// 数据确实落库（告警不是失败）。
	var n int64
	if err := gdb.Model(&model.ModelBinding{}).Where("model_id = ?", "zzz-9").Count(&n).Error; err != nil {
		t.Fatalf("统计绑定失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("告警不应阻断落库，实际 %d 条", n)
	}
}

// TestBindingPersistsPriority 断言 binding.priority 真的落库（P3-02）。
//
// 改造前 SaveModelBindings 把 Priority 硬编码成 1，选路也完全不读它，
// 运营在界面上填的优先级被静默丢弃。
func TestBindingPersistsPriority(t *testing.T) {
	gdb := withBindingDB(t)
	mustCreateModel(t, gdb, model.Model{ID: "gpt-4o", Vendor: "openai", Modality: "chat", Enabled: true})
	chID := mustCreateChannel(t, gdb, "渠道A", "openai", 1)
	idStr := strconv.FormatUint(chID, 10)

	code, body := putBindings(t, "gpt-4o",
		`{"bindings":[{"channel_id":`+idStr+`,"weight":1,"priority":7,`+upstreamJSON+`}]}`)
	if code != http.StatusOK {
		t.Fatalf("保存应 200，实际 %d：%s", code, body)
	}
	var row model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", "gpt-4o", chID).First(&row).Error; err != nil {
		t.Fatalf("读取绑定失败: %v", err)
	}
	if row.Priority != 7 {
		t.Fatalf("优先级应落库为 7，实际 %d", row.Priority)
	}

	// 未填（0）归一为 1，不能落成 0 —— 0 会让这条绑定永远排在最前。
	code, body = putBindings(t, "gpt-4o", `{"bindings":[{"channel_id":`+idStr+`,"weight":1,`+upstreamJSON+`}]}`)
	if code != http.StatusOK {
		t.Fatalf("保存应 200，实际 %d：%s", code, body)
	}
	// 必须用新变量：绑定是「硬删 + 重建」，行 ID 会变；复用 row 会带上旧主键做条件。
	var row2 model.ModelBinding
	if err := gdb.Where("model_id = ? AND channel_id = ?", "gpt-4o", chID).First(&row2).Error; err != nil {
		t.Fatalf("读取绑定失败: %v", err)
	}
	if row2.Priority != 1 {
		t.Fatalf("未填优先级应归一为 1，实际 %d", row2.Priority)
	}
}

// TestBindingPriorityUpperBound 断言优先级有上限（否则单条绑定可以把其它层饿死）。
func TestBindingPriorityUpperBound(t *testing.T) {
	gdb := withBindingDB(t)
	mustCreateModel(t, gdb, model.Model{ID: "gpt-4o", Vendor: "openai", Modality: "chat", Enabled: true})
	chID := mustCreateChannel(t, gdb, "渠道A", "openai", 1)
	body := fmt.Sprintf(`{"bindings":[{"channel_id":%d,"weight":1,"priority":%d,%s}]}`, chID, 1001, upstreamJSON)
	code, resp := putBindings(t, "gpt-4o", body)
	if code != http.StatusBadRequest {
		t.Fatalf("超上限优先级应 400，实际 %d：%s", code, resp)
	}
	var env struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal([]byte(resp), &env)
	if !strings.Contains(env.Message, "优先级") {
		t.Fatalf("错误文案应提到优先级，实际：%s", resp)
	}
}
