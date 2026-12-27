package db

import (
	"fmt"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// M74：阿里千问语音族（audio-qwen）按真机校验后的契约重播。
//
// 背景：SeedDocs 对已存在的种子页是「跳过」而不是更新，audio-qwen 的示例音色、
// 默认值、枚举与返回格式在真机验证后做了修正，旧库不先删种子页就永远停留在旧文案。
//
// 圈定范围：只删 origin='seed' 且节点 key 为 audio-qwen 的接口页；管理台编辑过的页面
// （origin 为 manual/ai）不删不重建，播种会按 transport_doc_id 跳过。
//
// 幂等：`data_migrations` 标记 + 全部语句是 DELETE/UPDATE ... WHERE。
const migrationDocsAudioQwenReplay = "m74_docs_audio_qwen_replay"

const audioQwenSeedTargets = `e.origin = 'seed'
	AND e.node_id IN (SELECT id FROM doc_nodes WHERE key = 'audio-qwen')`

// MigrateDocsAudioQwenReplay 只执行一次，返回是否真的执行过。
func MigrateDocsAudioQwenReplay(gdb *gorm.DB) (bool, error) {
	return replayAudioQwenDocs(gdb, migrationDocsAudioQwenReplay)
}

// replayAudioQwenDocs 是阿里千问语音族文档重播的共用实现：只删 origin='seed' 的接口页，
// 页面不存在（新库尚未播种）时不打标记。
func replayAudioQwenDocs(gdb *gorm.DB, marker string) (bool, error) {
	if !gdb.Migrator().HasTable(&model.DocEndpoint{}) {
		return false, nil
	}
	if gdb.Migrator().HasTable(&model.DataMigration{}) {
		var n int64
		if err := gdb.Model(&model.DataMigration{}).
			Where("name = ?", marker).Count(&n).Error; err != nil {
			return false, fmt.Errorf("db: 查询阿里千问文档重播标记失败: %w", err)
		}
		if n > 0 {
			return false, nil
		}
	}
	// 页面还不存在（首次部署在 M74 之后才播种）时不必打标记：
	// 打了标记会让「先升级、后建库」的机器永远拿不到重播。
	var exists int64
	if err := gdb.Model(&model.DocEndpoint{}).
		Where("origin = ? AND node_id IN (SELECT id FROM doc_nodes WHERE key = 'audio-qwen')",
			model.DocOriginSeed).
		Count(&exists).Error; err != nil {
		return false, fmt.Errorf("db: 查询阿里千问接口页失败: %w", err)
	}
	if exists == 0 {
		return false, nil
	}

	const endpointIDs = `SELECT e.id FROM doc_endpoints e WHERE ` + audioQwenSeedTargets
	const fieldIDs = `SELECT f.id FROM doc_endpoint_fields f
	                    JOIN doc_endpoints e ON e.id = f.endpoint_id
	                   WHERE ` + audioQwenSeedTargets

	err := gdb.Transaction(func(tx *gorm.DB) error {
		stmts := []string{
			`DELETE FROM doc_field_enums WHERE field_id IN (` + fieldIDs + `)`,
			`DELETE FROM doc_endpoint_fields WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_response_variants WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_presets WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_endpoint_errors WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_endpoints e WHERE ` + audioQwenSeedTargets,
		}
		for _, q := range stmts {
			if err := tx.Exec(q).Error; err != nil {
				return fmt.Errorf("重播阿里千问文档种子: %w", err)
			}
		}
		now := time.Now()
		if err := tx.Exec(
			`UPDATE doc_nodes SET title = ?, summary = ?, updated_at = ?
			  WHERE key = ? AND origin = ?`,
			"阿里千问", "阿里千问语音：文字转语音、语音转文字、音色设计与复刻，一套接口全搞定。",
			now, "audio-qwen", model.DocOriginSeed).Error; err != nil {
			return fmt.Errorf("同步阿里千问节点: %w", err)
		}
		// 被删空的节点可能被自动转成草稿；只恢复原本发布过的种子节点，不覆盖运营主动下架。
		if err := tx.Exec(`
			UPDATE doc_nodes
			   SET status = 'published', published_at = COALESCE(published_at, now()), updated_at = now()
			 WHERE origin = 'seed' AND published_at IS NOT NULL AND status <> 'published'
			   AND key = 'audio-qwen'`).Error; err != nil {
			return fmt.Errorf("恢复阿里千问种子节点发布态: %w", err)
		}
		return tx.Create(&model.DataMigration{
			Name: marker, AppliedAt: now,
		}).Error
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// LogDocsAudioQwenReplay 是 M74 的日志。
func LogDocsAudioQwenReplay(applied bool) {
	if !applied {
		return
	}
	logger.L().Warn("阿里千问语音文档已重播（M74：按真机校验结果修正示例音色、默认值、枚举与返回格式）",
		zap.String("at", time.Now().Format(time.RFC3339)))
}
