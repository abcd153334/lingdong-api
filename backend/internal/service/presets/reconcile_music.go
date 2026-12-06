package presets

import (
	"encoding/json"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/contractderive"
)

// musicReconcileMarker 是内置音乐模型角色校正的幂等标记。
const musicReconcileMarker = "m70_builtin_music_capabilities"

// ReconcileBuiltinMusicCapabilities 校正内置音乐/写词模型的角色。
//
// 背景：旧版 SuggestRules 对任何 music 模型都写 Lyrics=true，契约编译器又无条件
// 生成 music.generate，导致 chirp-hawk 与 suno-lyrics 的 operations 完全一样。
// 本校正只处理内置组里管理台从未保存过的规则（updated_by=0），按预设 Caps 重算：
//   - caps=["music"]  -> generate=true, lyrics=false
//   - caps=["lyrics"] -> generate=false, lyrics=true
//
// 必须在 Adopt 之后执行：老库里的渠道/模型行先被认领到 preset_group，才能按组筛选。
func ReconcileBuiltinMusicCapabilities(gdb *gorm.DB) error {
	if gdb == nil {
		return nil
	}
	var n int64
	if err := gdb.Model(&model.DataMigration{}).
		Where("name = ?", musicReconcileMarker).Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if !conf.EnvConfig().BuiltinPresets {
		return gdb.Create(&model.DataMigration{
			Name: musicReconcileMarker, AppliedAt: time.Now(),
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

			// 只修正旧出厂名，避免覆盖运营已经改过的自定义展示名。
			if preset.ID == "suno-lyrics" && m.DisplayName == "SUNO 歌词" {
				if err := gdb.Model(&model.Model{}).Where("id = ?", m.ID).
					Update("display_name", preset.DisplayName).Error; err != nil {
					logger.L().Warn("音乐能力校正：更新展示名失败", zap.String("model", m.ID), zap.Error(err))
				}
			}

			var cfg model.ModelCapabilityConfig
			if err := gdb.First(&cfg, "model_id = ?", preset.ID).Error; err != nil {
				continue
			}
			if cfg.UpdatedBy != 0 {
				continue // 管理台保存过的规则归运营所有
			}
			rules, extraRaw, _, err := contractderive.LoadConfig(gdb, m.ID)
			if err != nil || rules.Music == nil {
				facts, ferr := contractderive.Collect(gdb, m.ID)
				if ferr != nil {
					logger.L().Warn("音乐能力校正：读取绑定事实失败", zap.String("model", m.ID), zap.Error(ferr))
					continue
				}
				rules = contractderive.SuggestRules(m, facts)
			}
			rules = contractderive.ApplyCaps(rules, preset.Caps)
			raw, err := json.Marshal(rules)
			if err != nil {
				logger.L().Warn("音乐能力校正：序列化规则失败", zap.String("model", m.ID), zap.Error(err))
				continue
			}
			extra := extraRaw
			if len(extra) == 0 {
				extra = []byte("[]")
			}
			if _, err := contractderive.SaveConfig(gdb, m.ID, raw, extra, 0, nil); err != nil {
				logger.L().Warn("音乐能力校正：保存规则失败", zap.String("model", m.ID), zap.Error(err))
				continue
			}
			if _, _, err := contractderive.Rebuild(gdb, m.ID, 0); err != nil {
				logger.L().Warn("音乐能力校正：重编译契约失败", zap.String("model", m.ID), zap.Error(err))
			}
		}
	}
	return gdb.Create(&model.DataMigration{
		Name: musicReconcileMarker, AppliedAt: time.Now(),
	}).Error
}
