// Package tiercfg 是「用户分组累充升级」配置的唯一解析处。
//
// 配置键：system_config.group_tiers
//
//	{"groups": {"default": {"threshold": 0, "auto": true},
//	            "vip":     {"threshold": 100000000, "auto": true}}}
//
// 分组名单不在这里维护：groups 的键必须属于 system_config.group_discount，
// 由调用方把分组名传入 Validate。本包只负责「阈值 + 是否自动」的解析与排序。
package tiercfg

import (
	"encoding/json"
	"fmt"
	"sort"

	"go.uber.org/zap"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/money"
)

// Key 是系统配置键名。
const Key = "group_tiers"

// GroupRule 是某一分组的累充策略。
type GroupRule struct {
	Threshold int64 `json:"threshold"`
	// Auto 表示该组参与自动升降档。default 恒为 true（兜底档）。
	Auto bool `json:"auto"`
}

// Config 是 group_tiers 的强类型形态。阈值单位与余额一致（微）。
type Config struct {
	Groups map[string]GroupRule `json:"groups"`
}

// Level 是排序后的一个档位。折扣不在这里：调用方按需从 group_discount 取。
type Level struct {
	Group     string
	Threshold int64
}

// Default 是出厂值：只有 default 兜底档，功能不活跃。
func Default() Config {
	return Config{Groups: map[string]GroupRule{
		"default": {Threshold: 0, Auto: true},
	}}
}

// Load 从内存配置镜像读取。缺失 / 解析失败一律回落 Default 并告警。
func Load() Config {
	raw, ok := conf.System().Get(Key)
	if !ok {
		return Default()
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		logger.L().Warn("分组升级配置解析失败，按关闭处理", zap.Error(err))
		return Default()
	}
	return Normalize(c)
}

// Normalize 补齐 default 并强制它是 {0,true}。
func Normalize(c Config) Config {
	if c.Groups == nil {
		c.Groups = map[string]GroupRule{}
	}
	if d, ok := c.Groups["default"]; !ok || d.Threshold != 0 || !d.Auto {
		c.Groups["default"] = GroupRule{Threshold: 0, Auto: true}
	}
	return c
}

// Active 表示是否存在非 default 的自动组；它是「功能是否开启」的唯一结构判据。
// 配置合法性仍要由调用方用 group_discount 校验（见 grouptier.Enabled）。
func Active(c Config) bool {
	for g, r := range c.Groups {
		if g != "default" && r.Auto {
			return true
		}
	}
	return false
}

// Validate 校验每组策略。groupNames 为 nil 时跳过「分组是否存在」检查；
// 运行时必须传入 group_discount 的键集。
func Validate(c Config, groupNames map[string]struct{}) error {
	d, ok := c.Groups["default"]
	if !ok {
		return fmt.Errorf("分组升级必须包含 default 分组")
	}
	if d.Threshold != 0 {
		return fmt.Errorf("default 分组的累计阈值必须为 0")
	}
	if !d.Auto {
		return fmt.Errorf("default 分组必须作为兜底档参与自动升级")
	}

	seen := make(map[int64]string, len(c.Groups))
	for g, r := range c.Groups {
		if g == "" {
			return fmt.Errorf("分组升级存在空分组名")
		}
		if r.Threshold < 0 {
			return fmt.Errorf("分组升级阈值不能为负：%s", g)
		}
		if err := money.Check(r.Threshold); err != nil {
			return fmt.Errorf("分组升级阈值超出范围：%s", g)
		}
		if groupNames != nil {
			if _, ok := groupNames[g]; !ok {
				return fmt.Errorf("分组升级引用了不存在的分组：%s", g)
			}
		}
		if !r.Auto {
			// 关闭自动的组可以保留阈值（便于以后开启），但不参与排序与唯一性校验。
			continue
		}
		if g != "default" && r.Threshold <= 0 {
			return fmt.Errorf("开启自动升级的分组阈值必须大于 0：%s", g)
		}
		if prev, dup := seen[r.Threshold]; dup {
			return fmt.Errorf("分组升级阈值不能重复：%s 与 %s 都是 %d", prev, g, r.Threshold)
		}
		seen[r.Threshold] = g
	}
	return nil
}

// Levels 返回参与自动升级的档位（按阈值升序）。
func Levels(c Config) []Level {
	out := make([]Level, 0, len(c.Groups))
	for g, r := range c.Groups {
		if !r.Auto {
			continue
		}
		out = append(out, Level{Group: g, Threshold: r.Threshold})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Threshold != out[j].Threshold {
			return out[i].Threshold < out[j].Threshold
		}
		return out[i].Group < out[j].Group
	})
	return out
}

// Desired 返回累计额命中的最高自动档位；低于所有阈值时返回 false。
func Desired(c Config, total int64) (Level, bool) {
	levels := Levels(c)
	for i := len(levels) - 1; i >= 0; i-- {
		if total >= levels[i].Threshold {
			return levels[i], true
		}
	}
	return Level{}, false
}
