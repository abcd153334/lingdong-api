package db

import (
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/pkg/logger"
)

// M77：阿里千问语音族（audio-qwen）文档按内置音色目录规范化重播。
//
// 背景：M74 播下的语音合成文档只提到少量系统音色；本次把 4 个 TTS 模型的官方全量音色
// （系统音色 + 3.0 基础音色）写入 voice 字段说明与示例，旧库需要先删种子接口页再重新播种。
//
// 幂等：`data_migrations` 标记 + 只删 origin='seed' 的接口页；人工页保留。
const migrationDocsAudioQwenReplayV2 = "m77_docs_audio_qwen_replay_v2"

// MigrateDocsAudioQwenReplayV2 只执行一次，返回是否真的执行过。
func MigrateDocsAudioQwenReplayV2(gdb *gorm.DB) (bool, error) {
	return replayAudioQwenDocs(gdb, migrationDocsAudioQwenReplayV2)
}

// LogDocsAudioQwenReplayV2 是 M77 的日志。
func LogDocsAudioQwenReplayV2(applied bool) {
	if !applied {
		return
	}
	logger.L().Warn("阿里千问语音文档已重播（M77：语音合成音色说明改为内置音色目录口径）",
		zap.String("at", time.Now().Format(time.RFC3339)))
}
