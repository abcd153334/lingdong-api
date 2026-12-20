// Package pluginpolicy 是「Web 用户可安装哪些插件类型」的唯一读取点。
//
// 服务端能力接口与安装接口必须读同一份配置：各自读 system_config 会出现
// “界面显示可装、接口却拒绝”的双真相源。桌面本机安装不受此策略影响。
package pluginpolicy

import (
	"encoding/json"
	"strings"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
)

var installableKinds = map[string]struct{}{
	"node": {}, "skill": {}, "agent": {}, "tool": {},
}

// WebInstallKinds 返回允许 Web 用户安装的类型；空数组表示完全关闭。
func WebInstallKinds() []string {
	raw, ok := conf.System().Get(db.PluginWebInstallKindsKey)
	if !ok || strings.TrimSpace(string(raw)) == "null" {
		return append([]string{}, db.DefaultPluginWebInstallKinds...)
	}
	var kinds []string
	if err := json.Unmarshal(raw, &kinds); err != nil {
		return append([]string{}, db.DefaultPluginWebInstallKinds...)
	}
	out := make([]string, 0, len(kinds))
	seen := make(map[string]struct{}, len(kinds))
	for _, kind := range kinds {
		kind = strings.TrimSpace(kind)
		if _, ok := installableKinds[kind]; !ok {
			continue
		}
		if _, dup := seen[kind]; dup {
			continue
		}
		seen[kind] = struct{}{}
		out = append(out, kind)
	}
	return out
}

// AllowKind 判断指定类型是否允许 Web 用户安装。
func AllowKind(kind string) bool {
	for _, allowed := range WebInstallKinds() {
		if allowed == kind {
			return true
		}
	}
	return false
}
