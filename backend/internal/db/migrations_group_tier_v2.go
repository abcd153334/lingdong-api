package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// M68：group_tiers 从「全局开关 + 阈值表」升级为「每组 threshold/auto」。
//
//	旧：{"enabled":true,"thresholds":{"default":0,"vip":100000000}}
//	新：{"groups":{"default":{"threshold":0,"auto":true},
//	               "vip":{"threshold":100000000,"auto":true}}}
//
// 只跑一次；已有 groups 的新结构直接跳过。M67 的补键已改为新结构，
// 本迁移只处理“M67 曾写入旧结构”的既有库。
const migrationGroupTiersV2 = "m68_group_tiers_per_group"

type groupTiersV1 struct {
	Enabled    bool             `json:"enabled"`
	Thresholds map[string]int64 `json:"thresholds"`
}

// MigrateGroupTiersV2 返回是否真的改写过配置。
func MigrateGroupTiersV2(gdb *gorm.DB) (bool, error) {
	if !gdb.Migrator().HasTable(&model.SystemConfig{}) ||
		!gdb.Migrator().HasTable(&model.DataMigration{}) {
		return false, nil
	}

	var applied bool
	err := gdb.Transaction(func(tx *gorm.DB) error {
		claim := model.DataMigration{Name: migrationGroupTiersV2, AppliedAt: time.Now().UTC()}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&claim)
		if res.Error != nil {
			return fmt.Errorf("M68 写入迁移标记失败: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return nil
		}

		var row model.SystemConfig
		if err := tx.Where("key = ?", "group_tiers").First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return fmt.Errorf("M68 读取 group_tiers 失败: %w", err)
		}
		var probe map[string]json.RawMessage
		if err := json.Unmarshal(row.Value, &probe); err != nil {
			// 坏 JSON：直接写回默认新结构，避免管理台整页解析失败。
			probe = nil
		}
		if probe != nil {
			if _, ok := probe["groups"]; ok {
				return nil // 已是新结构
			}
		}
		var old groupTiersV1
		if probe != nil {
			_ = json.Unmarshal(row.Value, &old)
		}

		groups := map[string]any{
			"default": map[string]any{"threshold": 0, "auto": true},
		}
		for g, threshold := range old.Thresholds {
			if g == "default" {
				continue
			}
			groups[g] = map[string]any{
				"threshold": threshold,
				// 旧结构只有一个全局开关：开启时所有列出的阈值组都参与自动升级。
				"auto": old.Enabled && threshold > 0,
			}
		}
		raw, err := json.Marshal(map[string]any{"groups": groups})
		if err != nil {
			return fmt.Errorf("M68 序列化新结构失败: %w", err)
		}
		if err := tx.Model(&model.SystemConfig{}).Where("key = ?", "group_tiers").
			Update("value", model.JSON(raw)).Error; err != nil {
			return fmt.Errorf("M68 写回 group_tiers 失败: %w", err)
		}
		applied = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if applied {
		logger.L().Info("M68 group_tiers 已升级为每组 threshold/auto 结构")
	}
	return applied, nil
}
