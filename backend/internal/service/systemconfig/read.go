package systemconfig

import (
	"context"
	"encoding/json"
	"errors"

	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/affcfg"
	"lingdong-api/internal/pkg/groupcfg"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/storage"
)

// Read 返回全量配置（含敏感字段脱敏）。数字以 json.Number 保留字面量精度的原始形态。
func Read() map[string]any {
	out := make(map[string]any, len(Keys))
	for _, k := range Keys {
		raw, ok := conf.System().Get(k)
		if !ok {
			continue
		}
		// uploads 必须补齐成完整形状再回显：缺 types/limits/compress 的存量值
		// 会让管理台渲染崩溃（压缩开关直接读 compress.enabled）。补齐点只在这里，
		// 前端不维护第二份默认值。
		if k == "uploads" {
			out[k] = uploadcfg.Normalize(raw)
			continue
		}
		// group_discount 与 uploads 同理：旧库存量是裸整数，前端需要完整对象形状。
		// 解析失败时跳过（与 decode 失败的键一致），不在这里造默认分组。
		if k == "group_discount" {
			rules, err := groupcfg.Decode(raw)
			if err != nil {
				continue
			}
			out[k] = rules
			continue
		}
		v, err := decode(raw)
		if err != nil {
			continue
		}
		// aff 必须收敛成「只含已知键」：前端拿到 config 后 structuredClone 整份提交回来，
		// 回显里只要还带着 reward_for_inviter 之类的旧键，它就会被写回库 ——
		// 迁移清一次、下次保存又回来，而旧键与新键混存正是「保存成功、门户全 0」的现场。
		if k == "aff" {
			m, _ := v.(map[string]any)
			out[k] = affcfg.SanitizeMap(m)
			continue
		}
		out[k] = storage.MaskValue(v)
	}
	return out
}

// CurrentPlainFromDB 从数据库读取单个配置键并解封为明文。
// 管理台“先测后存”草稿还原必须用数据库当前值，不能用可能过期/被污染的内存镜像。
func CurrentPlainFromDB(ctx context.Context, gdb *gorm.DB, key string) (json.RawMessage, error) {
	if gdb == nil {
		return nil, errors.New("数据库未初始化")
	}
	var row model.SystemConfig
	if err := gdb.WithContext(ctx).Where("key = ?", key).First(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	plain, _, err := storage.UnsealSecrets(key, json.RawMessage(row.Value))
	if err != nil {
		return nil, err
	}
	return plain, nil
}

// RestoreDraftFromDB 用数据库当前明文还原草稿中的脱敏占位符（不落库）。
func RestoreDraftFromDB(ctx context.Context, gdb *gorm.DB, key string, draft json.RawMessage) (json.RawMessage, error) {
	current, err := CurrentPlainFromDB(ctx, gdb, key)
	if err != nil {
		return nil, err
	}
	return storage.RestoreDraft(key, draft, current)
}
