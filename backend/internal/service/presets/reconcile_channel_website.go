package presets

import (
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// channelWebsiteMarker 是「内置渠道官网校正」的一次性标记。
const channelWebsiteMarker = "m70_builtin_channel_website_sync"

// SyncBuiltinChannelWebsites 把存量内置渠道的官网校正为出厂预设值。
//
// 为什么需要它：内置渠道的官网现在是**产品事实**（管理台不提供编辑入口、
// 更新接口拒绝修改），而存量库里的 website 可能还是旧域名或旧推广位。
// 新装实例由 Seed 直接写入，这里只修已存在的行。
//
// 边界：只处理 preset_group 命中的渠道（运营自建行不动），官网为空的组跳过。
func SyncBuiltinChannelWebsites(gdb *gorm.DB) error {
	if gdb == nil {
		return nil
	}
	var n int64
	if err := gdb.Model(&model.DataMigration{}).
		Where("name = ?", channelWebsiteMarker).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if !conf.EnvConfig().BuiltinPresets {
		return gdb.Create(&model.DataMigration{
			Name: channelWebsiteMarker, AppliedAt: time.Now().UTC(),
		}).Error
	}

	return gdb.Transaction(func(tx *gorm.DB) error {
		updated := int64(0)
		for _, g := range presetGroups() {
			website := strings.TrimSpace(g.Channel.Website)
			if website == "" {
				continue
			}
			res := tx.Unscoped().Model(&model.Channel{}).
				Where("preset_group = ? AND website <> ?", g.RowGroup(), website).
				UpdateColumn("website", website)
			if res.Error != nil {
				return res.Error
			}
			updated += res.RowsAffected
		}
		if updated > 0 {
			logger.L().Info("内置渠道官网已按出厂预设校正", zap.Int64("rows", updated))
		}
		return tx.Create(&model.DataMigration{
			Name: channelWebsiteMarker, AppliedAt: time.Now().UTC(),
		}).Error
	})
}
