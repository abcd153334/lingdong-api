package db

import (
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
)

const MigrationNameAuthSessionPolicy = "m72_auth_session_policy"

type AuthSessionPolicyReport struct {
	Skipped bool
	DryRun  bool
	Updated bool
}

// MigrateAuthSessionPolicy 把仍停留在旧默认值（7 天绝对 + 12 小时空闲）的会话策略
// 一次性升级为 30 天硬绝对 + 7 天空闲；管理员自定义过的其它值不覆盖。
func MigrateAuthSessionPolicy(gdb *gorm.DB, dryRun bool) (AuthSessionPolicyReport, error) {
	rep := AuthSessionPolicyReport{DryRun: dryRun}
	if !gdb.Migrator().HasTable(&model.SystemConfig{}) {
		rep.Skipped = true
		return rep, nil
	}
	if !dryRun && gdb.Migrator().HasTable(&model.DataMigration{}) {
		var n int64
		if err := gdb.Model(&model.DataMigration{}).
			Where("name = ?", MigrationNameAuthSessionPolicy).Count(&n).Error; err != nil {
			return rep, fmt.Errorf("db: 查询会话策略迁移标记失败: %w", err)
		}
		if n > 0 {
			rep.Skipped = true
			return rep, nil
		}
	}

	var row model.SystemConfig
	err := gdb.Where("key = ?", "auth_session").First(&row).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			rep.Skipped = true
			return rep, nil
		}
		return rep, fmt.Errorf("db: 读取 auth_session 配置失败: %w", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(row.Value, &cfg); err != nil {
		rep.Skipped = true
		return rep, nil
	}
	abs, _ := cfg["absolute_ttl_sec"].(float64)
	idle, _ := cfg["idle_ttl_sec"].(float64)
	if abs != 604800 || idle != 43200 {
		// 已经是新默认或管理员自定义值：标记迁移已判定，避免以后管理员手动改回旧值时被再次覆盖。
		if !dryRun && gdb.Migrator().HasTable(&model.DataMigration{}) {
			if err := gdb.Create(&model.DataMigration{
				Name: MigrationNameAuthSessionPolicy, AppliedAt: time.Now(),
			}).Error; err != nil {
				return rep, fmt.Errorf("db: 记录会话策略迁移标记失败: %w", err)
			}
		}
		rep.Skipped = true
		return rep, nil
	}
	if dryRun {
		rep.Updated = true
		return rep, nil
	}
	cfg["absolute_ttl_sec"] = 2592000
	cfg["idle_ttl_sec"] = 604800
	value, err := json.Marshal(cfg)
	if err != nil {
		return rep, err
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.SystemConfig{}).Where("key = ?", "auth_session").
			Update("value", model.JSON(value)).Error; err != nil {
			return err
		}
		if tx.Migrator().HasTable(&model.DataMigration{}) {
			if err := tx.Create(&model.DataMigration{
				Name: MigrationNameAuthSessionPolicy, AppliedAt: time.Now(),
			}).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return rep, fmt.Errorf("db: 会话策略迁移失败: %w", err)
	}
	rep.Updated = true
	return rep, nil
}
