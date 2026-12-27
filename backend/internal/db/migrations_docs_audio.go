package db

import (
	"fmt"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// M73：通用语音两族按新契约重播，并清掉上一轮误挂在通用族的音色资源页。
//
// 背景：
//  1. 音色资源（设计/复刻/列表/查询/更新/删除/试听）已归入独立模型族 audio-qwen（阿里千问）；
//     上一轮若已把这些页播到 audio-indextts 节点下，旧库会与新族页面重复；
//  2. 通用语音合成/识别的种子字段收敛回通用协议，但 SeedDocs 规则是「已存在就跳过」，
//     不先删旧种子页就不会更新；节点标题也从「语音合成/语音识别」改为「通用语音合成/通用语音识别」。
//
// 圈定范围：只删 origin='seed' 且节点 key 为 audio-indextts / audio-whisper 的接口页；
// 管理台编辑过的页面（origin 为 manual/ai）不删不重建，播种会按 transport_doc_id 跳过。
//
// 幂等：`data_migrations` 标记 + 全部语句是 DELETE/UPDATE ... WHERE。
const migrationDocsAudioReplay = "m73_docs_audio_replay"

// audioGenericSeedTargets 圈定两个通用语音族节点下的种子接口页（**必须带表别名 `e`**）。
const audioGenericSeedTargets = `e.origin = 'seed'
	AND e.node_id IN (SELECT id FROM doc_nodes WHERE key IN ('audio-indextts','audio-whisper'))`

// MigrateDocsAudioReplay 只执行一次，返回是否真的执行过。
func MigrateDocsAudioReplay(gdb *gorm.DB) (bool, error) {
	if !gdb.Migrator().HasTable(&model.DocEndpoint{}) {
		return false, nil
	}
	if gdb.Migrator().HasTable(&model.DataMigration{}) {
		var n int64
		if err := gdb.Model(&model.DataMigration{}).
			Where("name = ?", migrationDocsAudioReplay).Count(&n).Error; err != nil {
			return false, fmt.Errorf("db: 查询语音文档重播标记失败: %w", err)
		}
		if n > 0 {
			return false, nil
		}
	}
	// 页面还不存在（首次部署在 M73 之后才播种）时不必打标记：
	// 打了标记会让「先升级、后建库」的机器永远拿不到重播。
	var exists int64
	if err := gdb.Model(&model.DocEndpoint{}).
		Where("origin = ? AND node_id IN (SELECT id FROM doc_nodes WHERE key IN ('audio-indextts','audio-whisper'))",
			model.DocOriginSeed).
		Count(&exists).Error; err != nil {
		return false, fmt.Errorf("db: 查询通用语音接口页失败: %w", err)
	}
	if exists == 0 {
		return false, nil
	}

	const endpointIDs = `SELECT e.id FROM doc_endpoints e WHERE ` + audioGenericSeedTargets
	const fieldIDs = `SELECT f.id FROM doc_endpoint_fields f
	                    JOIN doc_endpoints e ON e.id = f.endpoint_id
	                   WHERE ` + audioGenericSeedTargets

	err := gdb.Transaction(func(tx *gorm.DB) error {
		stmts := []string{
			`DELETE FROM doc_field_enums WHERE field_id IN (` + fieldIDs + `)`,
			`DELETE FROM doc_endpoint_fields WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_response_variants WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_presets WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_endpoint_errors WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_endpoints e WHERE ` + audioGenericSeedTargets,
		}
		for _, q := range stmts {
			if err := tx.Exec(q).Error; err != nil {
				return fmt.Errorf("重播语音通用族文档种子: %w", err)
			}
		}
		now := time.Now()
		// 节点标题/摘要与代码声明对齐（只动未被人工编辑过的种子节点）。
		nodes := []struct {
			key, title, summary string
		}{
			{"audio-indextts", "通用语音合成", "通用文字转语音接口：系统音色与参考音频克隆，适用于未单独分组的语音模型。"},
			{"audio-whisper", "通用语音识别", "通用语音识别接口：录音转写与翻译，multipart 上传音频。"},
		}
		for _, n := range nodes {
			if err := tx.Exec(
				`UPDATE doc_nodes SET title = ?, summary = ?, updated_at = ?
				  WHERE key = ? AND origin = ?`,
				n.title, n.summary, now, n.key, model.DocOriginSeed).Error; err != nil {
				return fmt.Errorf("同步通用语音节点 %s: %w", n.key, err)
			}
		}
		// 被删空的节点可能被自动转成草稿；只恢复原本发布过的种子节点，不覆盖运营主动下架。
		if err := tx.Exec(`
			UPDATE doc_nodes
			   SET status = 'published', published_at = COALESCE(published_at, now()), updated_at = now()
			 WHERE origin = 'seed' AND published_at IS NOT NULL AND status <> 'published'
			   AND key IN ('audio-indextts','audio-whisper')`).Error; err != nil {
			return fmt.Errorf("恢复通用语音种子节点发布态: %w", err)
		}
		return tx.Create(&model.DataMigration{
			Name: migrationDocsAudioReplay, AppliedAt: now,
		}).Error
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// LogDocsAudioReplay 是 M73 的日志。
func LogDocsAudioReplay(applied bool) {
	if !applied {
		return
	}
	logger.L().Warn("通用语音文档已重播（M73：音色页迁至阿里千问分组，通用族收敛字段）",
		zap.String("at", time.Now().Format(time.RFC3339)))
}
