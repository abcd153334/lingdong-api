package db

import (
	"encoding/json"
	"fmt"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/storage"
)

// MaskedSecretMigrationReport 记录历史脱敏占位符清理结果。
type MaskedSecretMigrationReport struct {
	Rows   int
	Fields int
	Paths  []string
}

// MigrateMaskedSecrets 清理历史被误写入 system_config 的脱敏占位符（******）。
//
// 占位符不可能是真实密钥，留着只会让上游鉴权/发信静默失败。这里只清理
// 字面量占位符并保留其余字段；清空后的凭据按“未配置”处理，由管理员重填。
func MigrateMaskedSecrets(gdb *gorm.DB) (MaskedSecretMigrationReport, error) {
	var rep MaskedSecretMigrationReport
	keys := storage.SecretConfigKeys()
	for _, key := range keys {
		var row model.SystemConfig
		if err := gdb.Where("key = ?", key).First(&row).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				continue
			}
			return rep, fmt.Errorf("db: 读取 %s 配置失败: %w", key, err)
		}
		cleaned, paths, err := storage.ClearMaskLiterals(key, json.RawMessage(row.Value))
		if err != nil {
			return rep, fmt.Errorf("db: 清理 %s 脱敏占位符失败: %w", key, err)
		}
		if len(paths) == 0 {
			continue
		}
		if err := gdb.Model(&model.SystemConfig{}).Where("key = ?", key).
			Updates(map[string]any{"value": model.JSON(cleaned), "updated_at": gorm.Expr("clock_timestamp()")}).Error; err != nil {
			return rep, fmt.Errorf("db: 写回 %s 清理结果失败: %w", key, err)
		}
		rep.Rows++
		rep.Fields += len(paths)
		rep.Paths = append(rep.Paths, paths...)
	}
	return rep, nil
}

// LogMaskedSecretMigration 输出清理结果（只打字段路径，不打值）。
func LogMaskedSecretMigration(rep MaskedSecretMigrationReport) {
	if rep.Rows == 0 {
		return
	}
	logger.L().Warn("db: 已清理历史脱敏占位符凭据（请到管理台重新填写对应密钥）",
		zap.Int("rows", rep.Rows), zap.Int("fields", rep.Fields), zap.Strings("paths", rep.Paths))
}
