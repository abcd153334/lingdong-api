package contractderive

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/contract"
)

// LoadRules 读取管理员规则；没有配置时返回空规则。
func LoadRules(db *gorm.DB, modelID string) (modelcap.Rules, []byte, error) {
	var row model.ModelCapabilityConfig
	err := db.First(&row, "model_id = ?", modelID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return modelcap.Rules{}, nil, nil
	}
	if err != nil {
		return modelcap.Rules{}, nil, err
	}
	var rules modelcap.Rules
	if len(row.Rules) > 0 {
		if err := json.Unmarshal(row.Rules, &rules); err != nil {
			return modelcap.Rules{}, nil, err
		}
	}
	return rules, append([]byte(nil), row.ExtraParams...), nil
}

// LoadConfig 读取规则 + 额外参数 + 版本。
func LoadConfig(db *gorm.DB, modelID string) (modelcap.Rules, []byte, uint64, error) {
	var row model.ModelCapabilityConfig
	err := db.First(&row, "model_id = ?", modelID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return modelcap.Rules{}, nil, 0, nil
	}
	if err != nil {
		return modelcap.Rules{}, nil, 0, err
	}
	var rules modelcap.Rules
	if len(row.Rules) > 0 {
		if err := json.Unmarshal(row.Rules, &rules); err != nil {
			return modelcap.Rules{}, nil, 0, err
		}
	}
	return rules, append([]byte(nil), row.ExtraParams...), row.Version, nil
}

// SaveConfig 保存规则与额外参数；base 非 nil 时启用乐观锁。
func SaveConfig(db *gorm.DB, modelID string, rulesRaw, extraRaw []byte, userID uint64, base *uint64) (*model.ModelCapabilityConfig, error) {
	var m model.Model
	if err := db.First(&m, "id = ?", modelID).Error; err != nil {
		return nil, err
	}
	var rules modelcap.Rules
	if len(rulesRaw) > 0 && string(rulesRaw) != "null" {
		if err := json.Unmarshal(rulesRaw, &rules); err != nil {
			return nil, err
		}
	}
	rules = NormalizeRuleKind(m, rules)
	rules = NormalizeLanguageLabels(rules)
	if rules.Image != nil {
		if err := modelcap.ValidateImageMaskField(rules.Image.MaskField); err != nil {
			return nil, err
		}
	}
	if rules.TTS != nil {
		if problems := modelcap.ValidateVoiceOptions(rules.TTS.Voices); len(problems) > 0 {
			return nil, fmt.Errorf("音色规则非法：%s", strings.Join(problems, "；"))
		}
	}
	storedRules, err := json.Marshal(rules)
	if err != nil {
		return nil, err
	}
	storedExtra := []byte("[]")
	if len(extraRaw) > 0 && string(extraRaw) != "null" {
		storedExtra = extraRaw
	}

	now := time.Now()
	if base != nil {
		var current model.ModelCapabilityConfig
		err := db.First(&current, "model_id = ?", modelID).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			if *base != 0 && *base != 1 {
				return nil, &contract.ErrVersionConflict{Current: 0}
			}
			row := model.ModelCapabilityConfig{
				ModelID: modelID, Version: 1, Rules: model.JSON(storedRules),
				ExtraParams: model.JSON(storedExtra), UpdatedBy: userID, UpdatedAt: now,
			}
			if err := db.Create(&row).Error; err != nil {
				return nil, err
			}
		case err != nil:
			return nil, err
		default:
			if current.Version != *base {
				return nil, &contract.ErrVersionConflict{Current: current.Version}
			}
			res := db.Model(&model.ModelCapabilityConfig{}).
				Where("model_id = ? AND version = ?", modelID, *base).
				Updates(map[string]any{
					"rules": storedRules, "extra_params": storedExtra,
					"updated_by": userID, "updated_at": now,
					"version": gorm.Expr("model_capabilities.version + 1"),
				})
			if res.Error != nil {
				return nil, res.Error
			}
			if res.RowsAffected == 0 {
				return nil, &contract.ErrVersionConflict{Current: current.Version}
			}
		}
	} else {
		row := model.ModelCapabilityConfig{
			ModelID: modelID, Version: 1, Rules: model.JSON(storedRules),
			ExtraParams: model.JSON(storedExtra), UpdatedBy: userID, UpdatedAt: now,
		}
		if err := db.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "model_id"}},
			DoUpdates: clause.Assignments(map[string]any{
				"rules": storedRules, "extra_params": storedExtra,
				"updated_by": userID, "updated_at": now,
				"version": gorm.Expr("model_capabilities.version + 1"),
			}),
		}).Create(&row).Error; err != nil {
			return nil, err
		}
	}

	var saved model.ModelCapabilityConfig
	if err := db.First(&saved, "model_id = ?", modelID).Error; err != nil {
		return nil, err
	}
	return &saved, nil
}

// Rebuild 用当前规则重新编译并落库契约。
//
// 规则无效时不覆盖既有契约，返回 issues 供管理台修正。
func Rebuild(db *gorm.DB, modelID string, userID uint64) (*model.ModelContract, []contract.Issue, error) {
	var m model.Model
	if err := db.First(&m, "id = ?", modelID).Error; err != nil {
		return nil, nil, err
	}
	rules, extraRaw, err := LoadRules(db, modelID)
	if err != nil {
		return nil, nil, err
	}
	facts, err := Collect(db, modelID)
	if err != nil {
		return nil, nil, err
	}
	payload, issues := Compile(m, rules, extraRaw, facts)
	if len(issues) > 0 {
		return nil, issues, nil
	}
	raw, err := payload.Marshal()
	if err != nil {
		return nil, nil, err
	}
	row, err := contract.Save(db, modelID, raw, userID, nil)
	if err != nil {
		var invalid *contract.ValidationError
		if errors.As(err, &invalid) {
			return nil, append(issues, invalid.Issues...), nil
		}
		return nil, nil, err
	}
	return row, nil, nil
}

// ReconcileRuleKinds 回填存量能力规则中缺失或错误的 kind，使其与 models.modality 一致。
//
// 幂等：仅当 kind 与规范值不一致时更新并重编译契约；不修改其他规则字段，
// 也不改变 updated_by（管理台保存过的配置仍归运营所有）。
func ReconcileRuleKinds(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	var models []model.Model
	if err := db.Select("id, modality").Order("id ASC").Find(&models).Error; err != nil {
		return err
	}
	for _, m := range models {
		capability, ok := contract.CapabilityOf(m.Modality)
		if !ok {
			continue
		}
		var row model.ModelCapabilityConfig
		err := db.First(&row, "model_id = ?", m.ID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			logger.L().Warn("能力规则 kind 回填：读取配置失败",
				zap.String("model", m.ID), zap.Error(err))
			continue
		}
		var rules modelcap.Rules
		if len(row.Rules) > 0 {
			if err := json.Unmarshal(row.Rules, &rules); err != nil {
				logger.L().Warn("能力规则 kind 回填：解析规则失败",
					zap.String("model", m.ID), zap.Error(err))
				continue
			}
		}
		expected := string(capability)
		if rules.Kind == expected {
			continue
		}
		rules.Kind = expected
		raw, err := json.Marshal(rules)
		if err != nil {
			logger.L().Warn("能力规则 kind 回填：序列化规则失败",
				zap.String("model", m.ID), zap.Error(err))
			continue
		}
		if err := db.Model(&model.ModelCapabilityConfig{}).
			Where("model_id = ?", m.ID).
			UpdateColumns(map[string]any{
				"rules":   raw,
				"version": gorm.Expr("model_capabilities.version + 1"),
			}).Error; err != nil {
			logger.L().Warn("能力规则 kind 回填：保存规则失败",
				zap.String("model", m.ID), zap.Error(err))
			continue
		}
		if _, _, rerr := Rebuild(db, m.ID, 0); rerr != nil {
			logger.L().Warn("能力规则 kind 回填：重编译契约失败",
				zap.String("model", m.ID), zap.Error(rerr))
		}
	}
	return nil
}

// ReconcileLanguageLabels 回填存量能力规则中缺失/不规范的语种中文标签。
//
// 幂等：仅当规则发生变化时更新 rules、递增 version 并重编译契约；
// 保留 updated_by 与 updated_at，不改变语种代码集合。
func ReconcileLanguageLabels(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	var rows []model.ModelCapabilityConfig
	if err := db.Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if len(row.Rules) == 0 {
			continue
		}
		var rules modelcap.Rules
		if err := json.Unmarshal(row.Rules, &rules); err != nil {
			logger.L().Warn("能力规则语种标签回填：解析规则失败",
				zap.String("model", row.ModelID), zap.Error(err))
			continue
		}
		normalized := NormalizeLanguageLabels(rules)
		if reflect.DeepEqual(rules, normalized) {
			continue
		}
		raw, err := json.Marshal(normalized)
		if err != nil {
			logger.L().Warn("能力规则语种标签回填：序列化规则失败",
				zap.String("model", row.ModelID), zap.Error(err))
			continue
		}
		if err := db.Model(&model.ModelCapabilityConfig{}).
			Where("model_id = ?", row.ModelID).
			UpdateColumns(map[string]any{
				"rules":   raw,
				"version": gorm.Expr("model_capabilities.version + 1"),
			}).Error; err != nil {
			logger.L().Warn("能力规则语种标签回填：保存规则失败",
				zap.String("model", row.ModelID), zap.Error(err))
			continue
		}
		if _, _, rerr := Rebuild(db, row.ModelID, 0); rerr != nil {
			logger.L().Warn("能力规则语种标签回填：重编译契约失败",
				zap.String("model", row.ModelID), zap.Error(rerr))
		}
	}
	return nil
}

// BackfillMissing 为所有缺少契约行的模型补编译一次契约。
//
// 幂等：每次启动都可以跑；首次补齐后查询为空。用于修复历史路径
// （AI 提案创建模型 / 改绑定未重编译）留下的缺口。
func BackfillMissing(db *gorm.DB) error {
	if db == nil {
		return nil
	}
	var ids []string
	if err := db.Model(&model.Model{}).
		Where("NOT EXISTS (SELECT 1 FROM model_contracts WHERE model_contracts.model_id = models.id)").
		Order("id ASC").Pluck("id", &ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		row, issues, err := Rebuild(db, id, 0)
		if err != nil {
			logger.L().Warn("补齐缺失模型契约失败",
				zap.String("model", id), zap.Error(err))
			continue
		}
		if row == nil {
			logIssues(id, issues)
		}
	}
	return nil
}

// ModelsBySpec 返回绑定到使用该规格的渠道的模型 ID（去重、升序）。
func ModelsBySpec(db *gorm.DB, slug string) ([]string, error) {
	if db == nil || strings.TrimSpace(slug) == "" {
		return nil, nil
	}
	var ids []string
	adapterID := "spec:" + slug
	err := db.Table("model_bindings b").
		Joins("JOIN channels c ON c.id = b.channel_id").
		Where("(b.adapter_id = ? OR (b.adapter_id = '' AND c.adapter_id = ?))"+
			" AND b.deleted_at IS NULL AND c.deleted_at IS NULL", adapterID, adapterID).
		Order("b.model_id ASC").
		Select("DISTINCT b.model_id").
		Scan(&ids).Error
	return ids, err
}

// ModelsByChannel 返回绑定到该渠道的模型 ID（去重、升序）。
func ModelsByChannel(db *gorm.DB, channelID uint64) ([]string, error) {
	if db == nil || channelID == 0 {
		return nil, nil
	}
	var ids []string
	err := db.Table("model_bindings b").
		Where("b.channel_id = ? AND b.deleted_at IS NULL", channelID).
		Order("b.model_id ASC").
		Select("DISTINCT b.model_id").
		Scan(&ids).Error
	return ids, err
}

// RebuildModels 对一组模型去重后逐个 Rebuild；单条失败只记 WARN。
//
// 这是「配置变更后重建契约」的唯一入口：模型/绑定/规格/渠道变更都复用它，
// 避免各控制器手写循环与各自处理 issues。
func RebuildModels(db *gorm.DB, modelIDs []string, reason string) {
	seen := make(map[string]bool, len(modelIDs))
	for _, raw := range modelIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		row, issues, err := Rebuild(db, id, 0)
		if err != nil {
			logger.L().Warn("重建模型契约失败",
				zap.String("model", id), zap.String("reason", reason), zap.Error(err))
			continue
		}
		if row == nil {
			logIssues(id, issues)
		}
	}
}

func logIssues(modelID string, issues []contract.Issue) {
	for _, issue := range issues {
		logger.L().Warn("模型契约推导问题",
			zap.String("model", modelID),
			zap.String("code", issue.Code),
			zap.String("message", issue.Message))
	}
}
