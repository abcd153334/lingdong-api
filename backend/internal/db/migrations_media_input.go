package db

import (
	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/pkg/logger"
)

// MigrateMediaInputDialects 对存量需要 Data URL 音频编码的渠道做一次性配置回填。
// 只在渠道未显式声明 media_input.audio 时写入；之后所有请求只读渠道配置，不在代码里按域名猜测。
func MigrateMediaInputDialects(gdb *gorm.DB) (int64, error) {
	if gdb.Dialector.Name() != "postgres" || !gdb.Migrator().HasTable("channels") {
		return 0, nil
	}
	const stmt = `
UPDATE channels
SET adapter_config = jsonb_set(
  CASE WHEN adapter_config IS NULL OR jsonb_typeof(adapter_config) <> 'object'
       THEN '{}'::jsonb ELSE adapter_config END,
  '{media_input}',
  (CASE WHEN jsonb_typeof(adapter_config -> 'media_input') = 'object'
        THEN adapter_config -> 'media_input' ELSE '{}'::jsonb END) || '{"audio":"data_url"}'::jsonb,
  true
)
WHERE COALESCE(adapter_config -> 'media_input' ->> 'audio', '') = ''
  AND (
    COALESCE(base_url, '') ILIKE '%dashscope.aliyuncs.com%'
    OR COALESCE(base_url, '') ILIKE '%qianwenaiapi.com%'
    OR COALESCE(preset_group, '') ILIKE '%aliyun%'
    OR COALESCE(preset_group, '') ILIKE '%dashscope%'
    OR COALESCE(name, '') ILIKE '%百炼%'
    OR COALESCE(name, '') ILIKE '%通义%'
  )`
	tx := gdb.Exec(stmt)
	if tx.Error != nil {
		return 0, tx.Error
	}
	if tx.RowsAffected > 0 {
		logger.L().Info("已回填渠道 media_input.audio=data_url", zap.Int64("rows", tx.RowsAffected))
	}
	return tx.RowsAffected, nil
}
