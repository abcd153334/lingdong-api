package service

import "strings"

// resolvePluginVersion 决定最终入库版本（服务端唯一权威，前端 plugins-meta.ts 只做镜像校验）。
//
// 请求为空 → 取包内清单版本；非空 → 必须匹配 x.y.z 且不超过 32 字符。
// 覆写后的版本会由 loadPackageForVersion 写回包内根清单，保证目录版本与桌面读取的包内版本一致。
func resolvePluginVersion(requested, detectedVersion string) (string, error) {
	value := strings.TrimSpace(requested)
	if value == "" {
		return detectedVersion, nil
	}
	if len(value) > detectMaxVersionLen || !pluginVersionRE.MatchString(value) {
		return "", invalid("version", "版本号必须是 x.y.z（如 1.2.0）")
	}
	return value, nil
}
