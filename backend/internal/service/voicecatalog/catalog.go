// Package voicecatalog 保存阿里千问内置 TTS 音色的出厂目录（单一真相源）。
//
// 目录由 tools/qwenvoices 从官方音色列表页与基础音色 Excel 生成；运行时预设与存量校正
// 都只从这里派生，避免在代码里硬编码上千个音色。
package voicecatalog

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"

	"lingdong-api/internal/modelcap"
)

//go:embed catalog.json
var catalogJSON []byte

// BaseAudioArchive 记录官方基础音色试听音频包来源（只留溯源信息，不下载、不存储）。
type BaseAudioArchive struct {
	URL  string `json:"url"`
	Note string `json:"note"`
}

// Catalog 是目录文件结构；Models 按模型 ID 存有序音色列表。
type Catalog struct {
	Version          int                     `json:"version"`
	GeneratedAt      string                  `json:"generatedAt"`
	Source           string                  `json:"source"`
	SourceSha256     string                  `json:"sourceSha256"`
	BaseAudioArchive BaseAudioArchive        `json:"baseAudioArchive"`
	Models           map[string]ModelCatalog `json:"models"`
}

// ModelCatalog 是单个模型的音色目录。
type ModelCatalog struct {
	Voices []modelcap.VoiceOption `json:"voices"`
}

// modelOrder 是目录内模型的稳定顺序。
var modelOrder = []string{
	"qwen-audio-3.1-tts-plus",
	"qwen-audio-3.1-tts-flash",
	"qwen-audio-3.0-tts-plus",
	"qwen-audio-3.0-tts-flash",
}

var (
	loadOnce sync.Once
	loaded   Catalog
	loadErr  error
)

// Load 解析内嵌目录（只读；调用方不要修改返回值）。
func Load() (*Catalog, error) {
	loadOnce.Do(func() {
		loadErr = json.Unmarshal(catalogJSON, &loaded)
	})
	if loadErr != nil {
		return nil, fmt.Errorf("voicecatalog: 内嵌目录解析失败: %w", loadErr)
	}
	return &loaded, nil
}

// ModelIDs 返回目录内模型 ID（稳定顺序）。
func ModelIDs() []string {
	return append([]string(nil), modelOrder...)
}

// VoicesForModel 返回指定模型的出厂音色副本；未知模型返回 nil。
func VoicesForModel(modelID string) []modelcap.VoiceOption {
	cat, err := Load()
	if err != nil {
		panic(err)
	}
	model, ok := cat.Models[modelID]
	if !ok {
		return nil
	}
	return append([]modelcap.VoiceOption(nil), model.Voices...)
}
