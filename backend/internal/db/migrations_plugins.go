package db

import (
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
)

// 插件 Web 安装策略的唯一配置键。
//
// 值的含义：允许远程 Web 用户安装的插件类型（kind 列表）。空数组 = 完全关闭
// Web 自助安装，只保留已安装插件的使用与启停。桌面端本机安装不受此键影响。
const PluginWebInstallKindsKey = "plugins.web_install_kinds"

// DefaultPluginWebInstallKinds 是出厂策略：节点/技能/智能体/工具都允许用户级安装。
//
// 工具即使可安装也没有 Web runner（toolExecution=false），列表会标记
// “需桌面端执行”；技能/智能体为数据型安装，Web 页面已接服务端清单。
var DefaultPluginWebInstallKinds = []string{"node", "skill", "agent", "tool"}

// MigratePluginConfig 在缺键时写入 Web 安装策略默认值（幂等，不覆盖运营改动）。
func MigratePluginConfig(gdb *gorm.DB) (bool, error) {
	raw, err := json.Marshal(DefaultPluginWebInstallKinds)
	if err != nil {
		return false, fmt.Errorf("db: 序列化插件安装策略失败: %w", err)
	}
	row := model.SystemConfig{Key: PluginWebInstallKindsKey, Value: model.JSON(raw), UpdatedAt: time.Now()}
	res := gdb.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if res.Error != nil {
		return false, fmt.Errorf("db: 写入插件安装策略默认值失败: %w", res.Error)
	}
	return res.RowsAffected > 0, nil
}
