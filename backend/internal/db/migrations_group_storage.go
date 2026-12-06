package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/groupcfg"
	"lingdong-api/internal/pkg/logger"
)

// M69：给内置分组回填长期存储默认值。
//
// 背景：group_discount 从「裸整数折扣」扩展为「折扣 + storage_mb + retention_days」。
// Seed 是 OnConflict{DoNothing}，已有库不会因为改 seed 而获得新字段；如果不迁移，
// 升级后所有分组的长期存储仍是 0（功能等于没开）。
//
// 只回填「还没有完整 storage 分配」的已知分组：
//   - 裸整数（旧形状）→ 转对象并补默认值；
//   - 对象 storage_mb 与 retention_days 都为 0/缺失 → 补默认值；
//   - 只有一项 >0 → 保留已有值，只补缺失/为 0 的那一项；
//   - 两项都 >0 → 视为运营已配置，原样保留。
//
// 这样既能让升级后的内置分组拿到默认容量（包括上一版 seed 显式写入的 0），
// 又不会覆盖运营已经调过的非 0 值。迁移只跑一次，运营之后可再显式设为 0。
const migrationGroupStorageDefaults = "m69_group_storage_defaults"

// applyGroupStorageDefaults 是纯函数，便于单测：只改已知分组，未知分组原样保留。
func applyGroupStorageDefaults(raw json.RawMessage) (json.RawMessage, bool, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return raw, false, nil
	}
	var groups map[string]json.RawMessage
	if err := json.Unmarshal(raw, &groups); err != nil {
		return nil, false, fmt.Errorf("group_discount 不是合法 JSON 对象: %w", err)
	}

	changed := false
	for name, def := range groupcfg.DefaultStorageAllocations() {
		v, ok := groups[name]
		if !ok {
			continue
		}
		trimmed := bytes.TrimSpace(v)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		// 旧形状：裸整数折扣。转对象并补默认存储。
		if trimmed[0] != '{' {
			var discount int64
			if err := json.Unmarshal(trimmed, &discount); err != nil {
				continue
			}
			obj, err := json.Marshal(map[string]any{
				"discount":       discount,
				"storage_mb":     def.StorageMB,
				"retention_days": def.RetentionDays,
			})
			if err != nil {
				return nil, false, err
			}
			groups[name] = obj
			changed = true
			continue
		}
		// 新形状：两项都 >0 才是运营完整配置；否则补齐缺项/零项。
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			continue
		}
		var mb, days int64
		if raw, ok := obj["storage_mb"]; ok {
			_ = json.Unmarshal(raw, &mb)
		}
		if raw, ok := obj["retention_days"]; ok {
			_ = json.Unmarshal(raw, &days)
		}
		if mb > 0 && days > 0 {
			continue
		}
		if mb <= 0 {
			mb = def.StorageMB
		}
		if days <= 0 {
			days = def.RetentionDays
		}
		obj["storage_mb"], _ = json.Marshal(mb)
		obj["retention_days"], _ = json.Marshal(days)
		merged, err := json.Marshal(obj)
		if err != nil {
			return nil, false, err
		}
		groups[name] = merged
		changed = true
	}
	if !changed {
		return raw, false, nil
	}
	next, err := json.Marshal(groups)
	if err != nil {
		return nil, false, err
	}
	return next, true, nil
}

// MigrateGroupStorageDefaults 执行一次默认值回填；返回是否真的改写了配置。
func MigrateGroupStorageDefaults(gdb *gorm.DB) (bool, error) {
	if !gdb.Migrator().HasTable(&model.SystemConfig{}) ||
		!gdb.Migrator().HasTable(&model.DataMigration{}) {
		return false, nil
	}

	var applied bool
	err := gdb.Transaction(func(tx *gorm.DB) error {
		claim := model.DataMigration{Name: migrationGroupStorageDefaults, AppliedAt: time.Now().UTC()}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&claim)
		if res.Error != nil {
			return fmt.Errorf("M69 写入迁移标记失败: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return nil
		}

		var row model.SystemConfig
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("key = ?", "group_discount").First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return fmt.Errorf("M69 读取 group_discount 失败: %w", err)
		}
		next, changed, err := applyGroupStorageDefaults(json.RawMessage(row.Value))
		if err != nil {
			// 坏 JSON 不阻断启动：运行时 groupcfg 会 fail-closed，管理台保存会重新校验。
			// 不在这里覆盖，避免把运营其它分组一并冲掉。
			logger.L().Warn("M69 group_discount 解析失败，跳过默认存储回填", zap.Error(err))
			return nil
		}
		if !changed {
			return nil
		}
		if err := tx.Model(&model.SystemConfig{}).Where("key = ?", "group_discount").
			Update("value", model.JSON(next)).Error; err != nil {
			return fmt.Errorf("M69 写回 group_discount 失败: %w", err)
		}
		applied = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if applied {
		logger.L().Info("M69 已为内置分组回填长期存储默认值")
	}
	return applied, nil
}
