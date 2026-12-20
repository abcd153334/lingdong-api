package presets

import (
	"encoding/json"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcontract"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/contractderive"
)

// musicTagsParamMarker 是内置音乐契约重编译的一次性标记。
const musicTagsParamMarker = "m72_builtin_music_tags_param"

// ReconcileBuiltinMusicTagsParam 重编译内置音乐模型契约，使字段目录里的 tags
// （风格标签）进入契约。
//
// 背景：云端音乐契约模板长期只有 prompt/lyrics/title/instrumental/custom_mode，
// 桌面剪辑页选的风格标签在 buildContractBody 阶段被静默丢弃。字段目录新增 tags
// 后，存量契约必须重编译一次；早期修复版本曾把 tags 写进 extra_params，而目录
// 现在已原生提供该参数，extra 里的同键会造成「参数 key 重复」，这里一并清掉。
//
// 边界：只清 extra_params 里的重复 tags 并重建契约；不改 rules、不改 updated_by。
func ReconcileBuiltinMusicTagsParam(gdb *gorm.DB) error {
	if gdb == nil {
		return nil
	}
	var n int64
	if err := gdb.Model(&model.DataMigration{}).
		Where("name = ?", musicTagsParamMarker).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if !conf.EnvConfig().BuiltinPresets {
		return gdb.Create(&model.DataMigration{
			Name: musicTagsParamMarker, AppliedAt: time.Now(),
		}).Error
	}

	for _, g := range presetGroups() {
		rowGroup := g.RowGroup()
		for _, preset := range g.Models {
			if preset.Modality != "music" {
				continue
			}
			var m model.Model
			if err := gdb.First(&m, "id = ?", preset.ID).Error; err != nil {
				continue
			}
			if m.PresetGroup != rowGroup {
				continue
			}
			rules, extraRaw, ver, err := contractderive.LoadConfig(gdb, m.ID)
			if err != nil || ver == 0 || rules.Music == nil {
				continue
			}
			if rules.Music.Generate != nil && !*rules.Music.Generate {
				continue
			}
			var extra []modelcontract.ParamElement
			if len(extraRaw) > 0 {
				if err := json.Unmarshal(extraRaw, &extra); err != nil {
					logger.L().Warn("音乐 tags 补参：解析 extra_params 失败",
						zap.String("model", m.ID), zap.Error(err))
					continue
				}
			}
			if kept, removed := dropParamKey(extra, "tags"); removed {
				raw, err := json.Marshal(kept)
				if err != nil {
					logger.L().Warn("音乐 tags 补参：序列化失败",
						zap.String("model", m.ID), zap.Error(err))
					continue
				}
				// 直接更新 extra_params：SaveConfig 会把 updated_by 改成调用方，等于
				// 把运营保存过的规则“收归系统所有”，这里必须保留原 owner。
				if err := gdb.Model(&model.ModelCapabilityConfig{}).
					Where("model_id = ?", m.ID).
					Updates(map[string]any{
						"extra_params": model.JSON(raw),
						"updated_at":   time.Now(),
						"version":      gorm.Expr("model_capabilities.version + 1"),
					}).Error; err != nil {
					logger.L().Warn("音乐 tags 补参：清理 extra_params 失败",
						zap.String("model", m.ID), zap.Error(err))
					continue
				}
			}
			// 字段目录已提供 tags，重建即可让存量契约跟上。
			if _, issues, err := contractderive.Rebuild(gdb, m.ID, 0); err != nil {
				logger.L().Warn("音乐 tags 补参：重编译契约失败",
					zap.String("model", m.ID), zap.Error(err))
			} else if len(issues) > 0 {
				logger.L().Warn("音乐 tags 补参：契约校验未通过",
					zap.String("model", m.ID), zap.Any("issues", issues))
			}
		}
	}
	return gdb.Create(&model.DataMigration{
		Name: musicTagsParamMarker, AppliedAt: time.Now(),
	}).Error
}

// dropParamKey 返回删除指定 key 后的参数表，以及是否真的删除了。
func dropParamKey(params []modelcontract.ParamElement, key string) ([]modelcontract.ParamElement, bool) {
	removed := false
	out := make([]modelcontract.ParamElement, 0, len(params))
	for _, param := range params {
		if param.Key == key {
			removed = true
			continue
		}
		out = append(out, param)
	}
	return out, removed
}
