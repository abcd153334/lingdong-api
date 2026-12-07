package presets

import (
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/contractderive"
)

// pixelReconcileMarker 是一次性像素矩阵校正的幂等标记。
const pixelReconcileMarker = "m71_builtin_image_pixels"

// ReconcileBuiltinImagePixels 修正存量内置 gpt-image 模型的默认像素矩阵。
//
// 只处理「应用自己生成且管理员从未保存过」的行：
//   - preset_group LIKE 'builtin.%'
//   - modality=image，且模型属于 gpt-image 家族
//   - model_capabilities.updated_by=0
//
// 只替换 rules.image.pixels，不改档位/画幅/张数/价目；管理员编辑过的行不碰。
// 这是对旧版本错误公式的有限数据修复，不是模型配置系统改造。
func ReconcileBuiltinImagePixels(gdb *gorm.DB) error {
	if gdb == nil {
		return nil
	}
	var n int64
	if err := gdb.Model(&model.DataMigration{}).
		Where("name = ?", pixelReconcileMarker).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if !conf.EnvConfig().BuiltinPresets {
		return gdb.Create(&model.DataMigration{
			Name: pixelReconcileMarker, AppliedAt: time.Now(),
		}).Error
	}

	for _, g := range presetGroups() {
		rowGroup := g.RowGroup()
		for _, preset := range g.Models {
			var m model.Model
			if err := gdb.First(&m, "id = ?", preset.ID).Error; err != nil {
				if !errors.Is(err, gorm.ErrRecordNotFound) {
					logger.L().Warn("像素矩阵校正：读取内置模型失败", zap.String("model", preset.ID), zap.Error(err))
				}
				continue
			}
			if m.PresetGroup != rowGroup || m.Modality != "image" {
				continue
			}
			family, ok := apidoc.FamilyDocOfModelID(m.ID)
			if !ok || family.Key != apidoc.FamilyImagesGptImage {
				continue
			}
			var cfg model.ModelCapabilityConfig
			if err := gdb.First(&cfg, "model_id = ?", m.ID).Error; err != nil {
				continue
			}
			if cfg.UpdatedBy != 0 {
				continue
			}
			var rules modelcap.Rules
			if len(cfg.Rules) == 0 || json.Unmarshal(cfg.Rules, &rules) != nil || rules.Image == nil {
				continue
			}
			next := normalizeGPTImagePixels(rules.Image)
			if reflect.DeepEqual(next, rules.Image.Pixels) {
				continue
			}
			rules.Image.Pixels = next
			raw, err := json.Marshal(rules)
			if err != nil {
				logger.L().Warn("像素矩阵校正：序列化规则失败", zap.String("model", m.ID), zap.Error(err))
				continue
			}
			var base *uint64
			if cfg.Version > 0 {
				base = &cfg.Version
			}
			if _, err := contractderive.SaveConfig(gdb, m.ID, raw, cfg.ExtraParams, 0, base); err != nil {
				logger.L().Warn("像素矩阵校正：保存规则失败", zap.String("model", m.ID), zap.Error(err))
				continue
			}
			if _, _, err := contractderive.Rebuild(gdb, m.ID, 0); err != nil {
				logger.L().Warn("像素矩阵校正：重编译契约失败", zap.String("model", m.ID), zap.Error(err))
			}
		}
	}

	return gdb.Create(&model.DataMigration{
		Name: pixelReconcileMarker, AppliedAt: time.Now(),
	}).Error
}

// normalizeGPTImagePixels 只按官方 gpt-image 表重写像素格；官方缺列不补。
func normalizeGPTImagePixels(img *modelcap.ImageRules) map[string]map[string]string {
	out := make(map[string]map[string]string, len(img.Pixels))
	for _, tier := range modelcap.Values(img.Tiers) {
		row := make(map[string]string)
		for _, aspect := range modelcap.Values(img.Aspects) {
			if px, _, ok := apidoc.GPTImagePixelFor(tier, aspect); ok {
				row[aspect] = px
			}
		}
		if len(row) > 0 {
			out[tier] = row
		}
	}
	return out
}
