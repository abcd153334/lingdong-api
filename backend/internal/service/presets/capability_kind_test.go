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

// TestReconcileRuleKindsRepairsStoredKind 守存量修复语义：
// 历史 rules.kind 为空/错误时按 models.modality 回填，保留 updated_by 与其他规则字段，
// 第二次执行幂等不再改版本。
func TestReconcileRuleKindsRepairsStoredKind(t *testing.T) {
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

	oldRules := `{"tts":{"voices":[{"value":"longanhuan_v3.1"}],"formats":[{"value":"mp3"}]}}`
	if err := gdb.Model(&model.ModelCapabilityConfig{}).
		Where("model_id = ?", "qwen-audio-3.1-tts-flash").
		Updates(map[string]any{
			"rules": oldRules, "updated_by": 7, "version": 5,
		}).Error; err != nil {
		t.Fatalf("写入缺失 kind 的规则失败: %v", err)
	}

	if err := contractderive.ReconcileRuleKinds(gdb); err != nil {
		t.Fatalf("回填 kind 失败: %v", err)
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
	if rules.Kind != "tts" {
		t.Fatalf("rules.kind = %q, want tts", rules.Kind)
	}
	if len(rules.TTS.Voices) != 1 || rules.TTS.Voices[0].Value != "longanhuan_v3.1" {
		t.Fatalf("回填不应改写其他规则字段: %+v", rules.TTS)
	}

	if err := contractderive.ReconcileRuleKinds(gdb); err != nil {
		t.Fatalf("重复回填失败: %v", err)
	}
	if err := gdb.First(&cfg, "model_id = ?", "qwen-audio-3.1-tts-flash").Error; err != nil {
		t.Fatalf("重读配置失败: %v", err)
	}
	if cfg.Version != 6 {
		t.Fatalf("重复回填不应再改版本，实际 %d", cfg.Version)
	}
}
