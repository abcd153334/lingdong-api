package presets

import (
	"encoding/json"
	"errors"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/contractderive"
)

// reconcileMarker 是一次性能力校正的幂等标记。
// v2：修复 5.5 的 extra_params 缺少 appliesTo（只属于 image.generate），
// 否则契约编译会在 image.edit 上报 shape_mismatch，PATCH 模型 400。
const reconcileMarker = "m69_ark_preset_reconcile_v5"

// ReconcileBuiltinCapabilities 修正存量内置 Ark 模型的能力规则。
//
// 背景：能力统一到 model_capabilities.rules 后，`presetModel.Caps` 只被测试使用；
// 存量 5.0 pro/flash 的规则里没有 image_layer、却因为 counts>1 带上了 image_group。
// 这会让图层请求按 1 张冻结（结算被截顶少收），也会让契约 features 说谎。
//
// 边界（不可放宽）：
//   - 只处理 preset_group='builtin.volcengine_ark' 的模型；
//   - 只处理 model_capabilities.updated_by=0（从未在管理台保存过）的行；
//   - LD_BUILTIN_PRESETS=0 时直接写标记返回，不触碰任何内置行；
//   - 单条失败只记 ERROR，不阻断启动。
func ReconcileBuiltinCapabilities(gdb *gorm.DB) error {
	if gdb == nil {
		return nil
	}
	// 先查标记：已执行过就直接返回。
	var n int64
	if err := gdb.Model(&model.DataMigration{}).
		Where("name = ?", reconcileMarker).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if !conf.EnvConfig().BuiltinPresets {
		return gdb.Create(&model.DataMigration{
			Name: reconcileMarker, AppliedAt: time.Now(),
		}).Error
	}

	g := arkPreset()
	rowGroup := g.RowGroup()
	for _, preset := range g.Models {
		var m model.Model
		if err := gdb.First(&m, "id = ?", preset.ID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			logger.L().Warn("能力校正：读取内置模型失败", zap.String("model", preset.ID), zap.Error(err))
			continue
		}
		// 已被运营改成自建模型：不碰。
		if m.PresetGroup != rowGroup {
			continue
		}
		// 价目按官方参考值重刷（一次性 m68）。内置 Ark 模型是出厂骨架，
		// 本次任务要求「全面修正价格」；运营后续可在管理台再调整。
		if err := gdb.Model(&model.Model{}).
			Where("id = ? AND preset_group = ?", preset.ID, rowGroup).
			Updates(map[string]any{
				"spec_prices":  preset.Spec,
				"display_name": preset.DisplayName,
				"is_free":      false,
				// 价目变了必须推进乐观锁，否则管理台旧 version 保存会覆盖本次修正。
				"version": gorm.Expr("models.version + 1"),
			}).Error; err != nil {
			logger.L().Warn("能力校正：刷新内置价目失败", zap.String("model", m.ID), zap.Error(err))
		}
		var cfg model.ModelCapabilityConfig
		if err := gdb.First(&cfg, "model_id = ?", preset.ID).Error; err != nil {
			continue
		}
		// 管理台保存过的规则归运营所有；但 extra_params 的 appliesTo 是本次修复的
		// 契约必需字段，缺失会让 PATCH 模型 400，所以只修这一列、不动 rules。
		if cfg.UpdatedBy != 0 {
			if repairPresetExtraParams(gdb, m.ID, cfg, preset.ExtraParams) {
				if _, _, rerr := contractderive.Rebuild(gdb, m.ID, 0); rerr != nil {
					logger.L().Warn("能力校正：修复 extra_params 后重编译契约失败", zap.String("model", m.ID), zap.Error(rerr))
				}
			}
			continue
		}
		facts, err := contractderive.Collect(gdb, m.ID)
		if err != nil {
			logger.L().Warn("能力校正：读取绑定事实失败", zap.String("model", m.ID), zap.Error(err))
			continue
		}
		rules := contractderive.SuggestRules(m, facts)
		rules = contractderive.ApplyCaps(rules, preset.Caps)
		applyPresetCapability(&rules, preset.Capability)
		raw, err := json.Marshal(rules)
		if err != nil {
			logger.L().Warn("能力校正：序列化规则失败", zap.String("model", m.ID), zap.Error(err))
			continue
		}
		extra := []byte("[]")
		if len(preset.ExtraParams) > 0 {
			if b, xerr := json.Marshal(preset.ExtraParams); xerr == nil {
				extra = b
			}
		}
		if _, serr := contractderive.SaveConfig(gdb, m.ID, raw, extra, 0, nil); serr != nil {
			logger.L().Warn("能力校正：保存规则失败", zap.String("model", m.ID), zap.Error(serr))
			continue
		}
		if _, _, rerr := contractderive.Rebuild(gdb, m.ID, 0); rerr != nil {
			logger.L().Warn("能力校正：重编译契约失败", zap.String("model", m.ID), zap.Error(rerr))
		}
	}
	return gdb.Create(&model.DataMigration{
		Name: reconcileMarker, AppliedAt: time.Now(),
	}).Error
}

// repairPresetExtraParams 只修 extra_params 里已知键缺失 appliesTo 的坏形状。
//
// 不动 rules（管理台可能已改过），也不碰未知键；只有当前 extra_params 确实
// 含这些键且没有 appliesTo 时才用出厂定义整列替换，随后由调用方 Rebuild。
func repairPresetExtraParams(gdb *gorm.DB, modelID string, cfg model.ModelCapabilityConfig, want []modelcontract.ParamElement) bool {
	if len(want) == 0 || len(cfg.ExtraParams) == 0 {
		return false
	}
	var cur []modelcontract.ParamElement
	if err := json.Unmarshal(cfg.ExtraParams, &cur); err != nil {
		return false
	}
	wantKeys := make(map[string]bool, len(want))
	for _, p := range want {
		wantKeys[p.Key] = true
	}
	need := false
	for _, p := range cur {
		if wantKeys[p.Key] && len(p.AppliesTo) == 0 {
			need = true
			break
		}
	}
	if !need {
		return false
	}
	raw, err := json.Marshal(want)
	if err != nil {
		return false
	}
	if err := gdb.Model(&model.ModelCapabilityConfig{}).
		Where("model_id = ?", modelID).
		Updates(map[string]any{
			"extra_params": raw,
			// 与规则保存共用乐观锁：外部改了 extra_params 也要让管理台的旧 version 失效。
			"version": gorm.Expr("model_capabilities.version + 1"),
		}).Error; err != nil {
		logger.L().Warn("能力校正：修复 extra_params 失败", zap.String("model", modelID), zap.Error(err))
		return false
	}
	return true
}
