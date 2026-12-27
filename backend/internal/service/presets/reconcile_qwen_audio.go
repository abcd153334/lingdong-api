package presets

import (
	"encoding/json"
	"errors"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/contractderive"
	"lingdong-api/internal/service/voicecatalog"
)

// qwenAudioReconcileMarker 是一次性能力校正的幂等标记。
// v3：把内置千问 TTS 模型的音色升级为 voicecatalog 出厂目录（系统音色全量 + 3.0 基础音色）。
const qwenAudioReconcileMarker = "m76_qwen_audio_voice_catalog_v3"

// ReconcileQwenAudioCapabilities 把存量内置阿里千问 TTS 模型的音色校正为出厂目录。
//
// 规则：
//   - 只处理 preset_group 命中的内置模型；
//   - updated_by=0（从未在管理台保存过）：只替换 rules.tts.voices，保留 formats/languages 等
//     其余 TTS 字段与 extra_params；
//   - updated_by!=0（运营保存过）：只追加缺失音色，不覆盖已有音色（含停用项），
//     保留 updated_by / extra_params / updated_at；
//   - 写库后重编译契约；失败只记 WARN，不阻断启动。
func ReconcileQwenAudioCapabilities(gdb *gorm.DB) error {
	if gdb == nil {
		return nil
	}
	var n int64
	if err := gdb.Model(&model.DataMigration{}).
		Where("name = ?", qwenAudioReconcileMarker).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if !conf.EnvConfig().BuiltinPresets {
		return gdb.Create(&model.DataMigration{
			Name: qwenAudioReconcileMarker, AppliedAt: time.Now(),
		}).Error
	}

	g := qwenAudioPreset()
	rowGroup := g.RowGroup()
	for _, preset := range g.Models {
		if preset.Capability == nil || preset.Capability.TTS == nil {
			continue
		}
		catalogVoices := voicecatalog.VoicesForModel(preset.ID)
		if len(catalogVoices) == 0 {
			logger.L().Warn("千问音频音色校正：目录缺少模型", zap.String("model", preset.ID))
			continue
		}
		var m model.Model
		if err := gdb.First(&m, "id = ?", preset.ID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			logger.L().Warn("千问音频音色校正：读取内置模型失败", zap.String("model", preset.ID), zap.Error(err))
			continue
		}
		if m.PresetGroup != rowGroup {
			continue
		}
		var cfg model.ModelCapabilityConfig
		if err := gdb.First(&cfg, "model_id = ?", preset.ID).Error; err != nil {
			continue
		}
		var rules modelcap.Rules
		if len(cfg.Rules) > 0 {
			if err := json.Unmarshal(cfg.Rules, &rules); err != nil {
				logger.L().Warn("千问音频音色校正：解析存量规则失败", zap.String("model", m.ID), zap.Error(err))
				continue
			}
		}
		rules = contractderive.NormalizeLanguageLabels(contractderive.NormalizeRuleKind(m, rules))
		changed := false
		if cfg.UpdatedBy != 0 {
			// 管理台保存过的规则归运营所有：只追加缺失音色。
			if rules.TTS == nil {
				continue
			}
			existing := make(map[string]bool, len(rules.TTS.Voices))
			for _, voice := range rules.TTS.Voices {
				existing[voice.Value] = true
			}
			for _, voice := range catalogVoices {
				if existing[voice.Value] {
					continue
				}
				rules.TTS.Voices = append(rules.TTS.Voices, voice)
				existing[voice.Value] = true
				changed = true
			}
		} else {
			if rules.TTS == nil {
				rules.TTS = &modelcap.TtsRules{Voices: catalogVoices}
			} else {
				rules.TTS.Voices = catalogVoices
			}
			changed = true
		}
		if !changed {
			continue
		}
		raw, err := json.Marshal(rules)
		if err != nil {
			logger.L().Warn("千问音频音色校正：序列化规则失败", zap.String("model", m.ID), zap.Error(err))
			continue
		}
		updates := map[string]any{
			"rules":   raw,
			"version": gorm.Expr("model_capabilities.version + 1"),
		}
		if cfg.UpdatedBy == 0 {
			updates["updated_at"] = time.Now()
		}
		// UpdateColumns：避免 GORM 自动刷新 updated_at，运营保存过的行必须保留原时间。
		if err := gdb.Model(&model.ModelCapabilityConfig{}).
			Where("model_id = ?", m.ID).UpdateColumns(updates).Error; err != nil {
			logger.L().Warn("千问音频音色校正：保存规则失败", zap.String("model", m.ID), zap.Error(err))
			continue
		}
		if _, _, rerr := contractderive.Rebuild(gdb, m.ID, 0); rerr != nil {
			logger.L().Warn("千问音频音色校正：重编译契约失败", zap.String("model", m.ID), zap.Error(rerr))
		}
	}
	return gdb.Create(&model.DataMigration{
		Name: qwenAudioReconcileMarker, AppliedAt: time.Now(),
	}).Error
}
