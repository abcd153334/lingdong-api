package systemconfig

import (
	"lingdong-api/internal/conf"
	"lingdong-api/internal/pkg/affcfg"
	"lingdong-api/internal/pkg/groupcfg"
	"lingdong-api/internal/pkg/uploadcfg"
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
		out[k] = maskSensitive(v)
	}
	return out
}
