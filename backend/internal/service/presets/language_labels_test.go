package presets

import (
	"encoding/json"
	"testing"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/service/contractderive"
	"lingdong-api/internal/service/pricing"
)

// TestReconcileLanguageLabelsBackfill 守存量语种标签回填：保留语种代码与 updated_by，
// 补全规范中文名并重编译契约；重复执行幂等。
func TestReconcileLanguageLabelsBackfill(t *testing.T) {
	gdb := withPresetDB(t)
	enablePresets(t)
	if err := gdb.AutoMigrate(&model.ModelCapabilityConfig{}, &model.ModelContract{}, &model.DataMigration{},
		&model.ModelTag{}, &model.Vendor{}); err != nil {
		t.Fatalf("迁移能力表失败: %v", err)
	}
	prevDB := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		db.DB = prevDB
		pricing.InvalidatePricingCache()
	})
	if err := Seed(gdb); err != nil {
		t.Fatalf("写入预设失败: %v", err)
	}

	oldRules := `{"kind":"tts","tts":{"voices":[],"formats":[{"value":"mp3"}],"languages":[{"value":"zh"},{"value":"zh-yue"}],"voiceClone":{"enabled":true,"languages":[{"value":"fil"}]}}}`
	if err := gdb.Model(&model.ModelCapabilityConfig{}).
		Where("model_id = ?", "qwen-audio-3.1-tts-flash").
		Updates(map[string]any{
			"rules": oldRules, "updated_by": 7, "version": 5,
		}).Error; err != nil {
		t.Fatalf("写入无标签规则失败: %v", err)
	}

	if err := contractderive.ReconcileLanguageLabels(gdb); err != nil {
		t.Fatalf("回填语种标签失败: %v", err)
	}

	var cfg model.ModelCapabilityConfig
	if err := gdb.First(&cfg, "model_id = ?", "qwen-audio-3.1-tts-flash").Error; err != nil {
		t.Fatalf("读取回填后配置失败: %v", err)
	}
	if cfg.UpdatedBy != 7 || cfg.Version != 6 {
		t.Fatalf("updated_by/version = %d/%d, want 7/6", cfg.UpdatedBy, cfg.Version)
	}
	var rules modelcap.Rules
	if err := json.Unmarshal(cfg.Rules, &rules); err != nil {
		t.Fatalf("解析回填后规则失败: %v", err)
	}
	if rules.TTS.Languages[0].Label != "中文（普通话）" || rules.TTS.Languages[1].Label != "广东话" {
		t.Fatalf("语种标签未回填: %+v", rules.TTS.Languages)
	}
	if rules.TTS.VoiceClone.Languages[0].Label != "菲律宾语" {
		t.Fatalf("复刻语种标签未回填: %+v", rules.TTS.VoiceClone.Languages)
	}

	if err := contractderive.ReconcileLanguageLabels(gdb); err != nil {
		t.Fatalf("重复回填失败: %v", err)
	}
	if err := gdb.First(&cfg, "model_id = ?", "qwen-audio-3.1-tts-flash").Error; err != nil {
		t.Fatalf("重读配置失败: %v", err)
	}
	if cfg.Version != 6 {
		t.Fatalf("重复回填不应再改版本，实际 %d", cfg.Version)
	}
}
