package db

import (
	"fmt"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// M65：Seedream 接口页按 5.5 新契约重播。
//
// 为什么需要：`docdocs.SeedDocs` 的规则是「已存在就跳过」，改代码不会更新
// 已部署实例的页面。5.5 新增 layer_decomposition_options / background /
// output_format / text_recognition / safety_identifier 等字段，必须定向重播。
//
// 圈定范围：只删 `origin='seed'` 且节点 key=`images-seedream` 的接口行。
// 管理台编辑过的页面 origin 会变成 manual/ai，不会被覆盖。
//
// 幂等：`data_migrations` 标记 + 全部语句是 DELETE ... WHERE。
const migrationDocsSeedream55 = "m65_docs_seedream55_replay"

// seedreamDocTargets 是 Seedream 族的接口页（**必须带表别名 `e`**）。
const seedreamDocTargets = `e.origin = 'seed'
	AND e.node_id IN (SELECT id FROM doc_nodes WHERE key = 'images-seedream')`

// MigrateDocsSeedream55 只执行一次，返回是否真的执行过。
func MigrateDocsSeedream55(gdb *gorm.DB) (bool, error) {
	if !gdb.Migrator().HasTable(&model.DocEndpoint{}) {
		return false, nil
	}
	if gdb.Migrator().HasTable(&model.DataMigration{}) {
		var n int64
		if err := gdb.Model(&model.DataMigration{}).
			Where("name = ?", migrationDocsSeedream55).Count(&n).Error; err != nil {
			return false, fmt.Errorf("db: 查询 Seedream 文档重播标记失败: %w", err)
		}
		if n > 0 {
			return false, nil
		}
	}
	// 页面还不存在（首次部署在 M65 之后才播种）时不必打标记：
	// 打了标记会让「先升级、后建库」的机器永远拿不到重播。
	var exists int64
	if err := gdb.Model(&model.DocEndpoint{}).
		Where("origin = ? AND node_id IN (SELECT id FROM doc_nodes WHERE key = ?)",
			model.DocOriginSeed, "images-seedream").
		Count(&exists).Error; err != nil {
		return false, fmt.Errorf("db: 查询 Seedream 接口页失败: %w", err)
	}
	if exists == 0 {
		return false, nil
	}

	const endpointIDs = `SELECT e.id FROM doc_endpoints e WHERE ` + seedreamDocTargets
	const fieldIDs = `SELECT f.id FROM doc_endpoint_fields f
	                    JOIN doc_endpoints e ON e.id = f.endpoint_id
	                   WHERE ` + seedreamDocTargets

	err := gdb.Transaction(func(tx *gorm.DB) error {
		stmts := []string{
			`DELETE FROM doc_field_enums WHERE field_id IN (` + fieldIDs + `)`,
			`DELETE FROM doc_endpoint_fields WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_response_variants WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_presets WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_endpoint_errors WHERE endpoint_id IN (` + endpointIDs + `)`,
			`DELETE FROM doc_endpoints e WHERE ` + seedreamDocTargets,
		}
		for _, q := range stmts {
			if err := tx.Exec(q).Error; err != nil {
				return fmt.Errorf("重播 Seedream 文档种子: %w", err)
			}
		}
		// 被删空的节点会被自动转成草稿，这里纠正回发布态。
		if err := tx.Exec(`
			UPDATE doc_nodes
			   SET status = 'published', published_at = COALESCE(published_at, now())
			 WHERE origin = 'seed' AND status <> 'published'`).Error; err != nil {
			return fmt.Errorf("恢复 Seedream 种子节点发布态: %w", err)
		}
		return tx.Create(&model.DataMigration{
			Name: migrationDocsSeedream55, AppliedAt: time.Now(),
		}).Error
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// LogDocsSeedream55 是 M65 的日志。
func LogDocsSeedream55(applied bool) {
	if !applied {
		return
	}
	logger.L().Warn("Seedream 接口页已重播（M65：5.5 字段/返回/示例）",
		zap.String("at", time.Now().Format(time.RFC3339)))
}
