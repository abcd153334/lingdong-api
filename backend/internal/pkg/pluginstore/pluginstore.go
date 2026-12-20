// Package pluginstore 是画布插件包对象目录的唯一路径定义。
//
// 安装服务（apps/default）与读取端（canvasapi 技能/智能体）必须共用这一份：
// 各自拼路径会出现“安装写到 A、读取找 B”的静默故障。
package pluginstore

import (
	"path/filepath"

	"lingdong-api/internal/conf"
)

const (
	// ObjectsDirName 是按 sha256 去重的全局对象目录。
	ObjectsDirName = "canvas-plugins"
	// StagingDirName 是一次安装准备的暂存目录（按 token 隔离，10 分钟 TTL）。
	StagingDirName = "canvas-plugin-staging"
)

// ObjectsRoot 返回插件包对象根目录。
func ObjectsRoot() string {
	return filepath.Join(conf.EnvConfig().StorageDir, ObjectsDirName)
}

// ObjectDir 返回某个包体摘要对应的对象目录。
func ObjectDir(sha string) string {
	return filepath.Join(ObjectsRoot(), sha)
}

// StagingRoot 返回安装暂存根目录。
func StagingRoot() string {
	return filepath.Join(conf.EnvConfig().StorageDir, StagingDirName)
}
