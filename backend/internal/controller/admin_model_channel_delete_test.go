package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/model"
)

// TestDeleteAdminModelCascades 守模型删除单事务级联：绑定/契约/能力硬删、默认配置清理、模型软删。
func TestDeleteAdminModelCascades(t *testing.T) {
	gdb := withModelListDB(t)
	if err := gdb.AutoMigrate(&model.ModelCapabilityConfig{}, &model.SystemConfig{}, &model.AdminAudit{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	m := model.Model{ID: "m-del", DisplayName: "待删除模型", Vendor: "openai", Modality: "chat", Enabled: true}
	if err := gdb.Select("*").Create(&m).Error; err != nil {
		t.Fatalf("造模型失败: %v", err)
	}
	ch := makeChannel(t, gdb, "删除模型渠道")
	if err := gdb.Table("model_bindings").Create(map[string]any{
		"model_id": "m-del", "channel_id": ch.ID, "upstream_model": "up", "weight": 1, "priority": 1, "enabled": true,
	}).Error; err != nil {
		t.Fatalf("造绑定失败: %v", err)
	}
	seedModelContract(t, gdb, "m-del", "chat.completions")
	if err := gdb.Table("model_capabilities").Create(map[string]any{
		"model_id": "m-del", "version": 1, "rules": model.MustJSON(map[string]any{}),
	}).Error; err != nil {
		t.Fatalf("造能力配置失败: %v", err)
	}
	if err := gdb.Table("system_config").Create(map[string]any{
		"key": "modality_defaults", "value": model.MustJSON(map[string]string{"chat": "m-del", "image": "other"}),
	}).Error; err != nil {
		t.Fatalf("造默认配置失败: %v", err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.DELETE("/models/:id", DeleteAdminModel)
	req := httptest.NewRequest(http.MethodDelete, "/models/m-del", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("删除应 200，实际 %d：%s", w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			Deleted         string   `json:"deleted"`
			Unbound         int64    `json:"unbound"`
			ClearedDefaults []string `json:"cleared_defaults"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v（%s）", err, w.Body.String())
	}
	if resp.Data.Deleted != "m-del" || resp.Data.Unbound != 1 {
		t.Fatalf("响应字段不符：%+v", resp.Data)
	}
	if len(resp.Data.ClearedDefaults) != 1 || resp.Data.ClearedDefaults[0] != "chat" {
		t.Fatalf("cleared_defaults 应为 [chat]，实际 %v", resp.Data.ClearedDefaults)
	}
	var deleted model.Model
	if err := gdb.Unscoped().Where("id = ?", "m-del").Take(&deleted).Error; err != nil {
		t.Fatalf("读取模型失败: %v", err)
	}
	if !deleted.DeletedAt.Valid {
		t.Fatal("模型应被软删")
	}
	for _, table := range []string{"model_bindings", "model_contracts", "model_capabilities"} {
		var n int64
		if err := gdb.Unscoped().Table(table).Where("model_id = ?", "m-del").Count(&n).Error; err != nil {
			t.Fatalf("统计 %s 失败: %v", table, err)
		}
		if n != 0 {
			t.Fatalf("%s 应清空，实际 %d 行", table, n)
		}
	}
	var cfg model.SystemConfig
	if err := gdb.Where("key = ?", "modality_defaults").Take(&cfg).Error; err != nil {
		t.Fatalf("读取默认配置失败: %v", err)
	}
	var defaults map[string]string
	if err := json.Unmarshal(cfg.Value, &defaults); err != nil {
		t.Fatalf("解析默认配置失败: %v", err)
	}
	if _, ok := defaults["chat"]; ok {
		t.Fatalf("已删模型的默认引用应清理，实际 %v", defaults)
	}
	if defaults["image"] != "other" {
		t.Fatalf("其它模态默认应保留，实际 %v", defaults)
	}

	// 再删一次：已软删不可见，应 404。
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/models/m-del", nil)
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("重复删除应 404，实际 %d：%s", w.Code, w.Body.String())
	}
}

// TestDeleteAdminChannelDisablesOrphanModels 守渠道删除级联：硬删绑定，失去最后可用绑定的在售模型自动停用。
func TestDeleteAdminChannelDisablesOrphanModels(t *testing.T) {
	gdb := withBindingDB(t)
	if err := gdb.AutoMigrate(&model.AdminAudit{}); err != nil {
		t.Fatalf("迁移审计表失败: %v", err)
	}
	chDel := makeChannel(t, gdb, "待删除渠道")
	chKeep := makeChannel(t, gdb, "保留渠道")
	orphan := model.Model{ID: "m-orphan", DisplayName: "孤立模型", Vendor: "openai", Modality: "chat", Enabled: true}
	kept := model.Model{ID: "m-kept", DisplayName: "双渠道模型", Vendor: "openai", Modality: "chat", Enabled: true}
	for _, m := range []*model.Model{&orphan, &kept} {
		if err := gdb.Select("*").Create(m).Error; err != nil {
			t.Fatalf("造模型失败: %v", err)
		}
	}
	for _, b := range []map[string]any{
		{"model_id": "m-orphan", "channel_id": chDel.ID, "upstream_model": "u", "weight": 1, "priority": 1, "enabled": true},
		{"model_id": "m-kept", "channel_id": chDel.ID, "upstream_model": "u", "weight": 1, "priority": 1, "enabled": true},
		{"model_id": "m-kept", "channel_id": chKeep.ID, "upstream_model": "u", "weight": 1, "priority": 1, "enabled": true},
	} {
		if err := gdb.Table("model_bindings").Create(b).Error; err != nil {
			t.Fatalf("造绑定失败: %v", err)
		}
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.DELETE("/channels/:id", DeleteAdminChannel)
	req := httptest.NewRequest(http.MethodDelete, "/channels/"+strconv.FormatUint(chDel.ID, 10), nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("删除渠道应 200，实际 %d：%s", w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			Deleted        uint64   `json:"deleted"`
			UnboundModels  int      `json:"unbound_models"`
			DisabledModels []string `json:"disabled_models"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v（%s）", err, w.Body.String())
	}
	if resp.Data.Deleted != chDel.ID || resp.Data.UnboundModels != 2 {
		t.Fatalf("响应字段不符：%+v", resp.Data)
	}
	if len(resp.Data.DisabledModels) != 1 || resp.Data.DisabledModels[0] != "m-orphan" {
		t.Fatalf("disabled_models 应为 [m-orphan]，实际 %v", resp.Data.DisabledModels)
	}
	var afterOrphan, afterKept model.Model
	if err := gdb.Where("id = ?", "m-orphan").Take(&afterOrphan).Error; err != nil {
		t.Fatalf("读取孤立模型失败: %v", err)
	}
	if afterOrphan.Enabled {
		t.Fatal("失去最后可用绑定的模型应自动停用")
	}
	if err := gdb.Where("id = ?", "m-kept").Take(&afterKept).Error; err != nil {
		t.Fatalf("读取双渠道模型失败: %v", err)
	}
	if !afterKept.Enabled {
		t.Fatal("仍有其它可用绑定的模型不应被停用")
	}
	var n int64
	if err := gdb.Unscoped().Table("model_bindings").Where("channel_id = ?", chDel.ID).Count(&n).Error; err != nil {
		t.Fatalf("统计绑定失败: %v", err)
	}
	if n != 0 {
		t.Fatalf("渠道绑定应硬删，实际残留 %d 行", n)
	}
	var deletedCh model.Channel
	if err := gdb.Unscoped().Where("id = ?", chDel.ID).Take(&deletedCh).Error; err != nil {
		t.Fatalf("读取渠道失败: %v", err)
	}
	if !deletedCh.DeletedAt.Valid {
		t.Fatal("渠道应被软删")
	}
}
