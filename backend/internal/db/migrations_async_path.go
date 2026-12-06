package db

import (
	"fmt"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
)

// MigrationNameAsyncPath 是「图像异步并入同一路径」的数据动作标识。
const MigrationNameAsyncPath = "m43_async_path"

// AsyncPathReport 是迁移结果摘要（供启动日志）。
type AsyncPathReport struct {
	// Specs 是被改写的规格适配器行数（spec 里含旧端点键）。
	Specs int64
	// Docs 是删掉的失效文档行数（旧端点已不存在于契约）。
	Docs int64
}

// MigrateAsyncPath 把「图像异步专用路径」并入正本端点。
//
// 背景：图像异步曾经是独立端点 `images/generations/async`，对应一条独立路由与
// 一篇独立文档。实际上上游是**同一套流程**（提交后要么在本次响应里返回图、
// 要么返回任务号），平台要不要等只由请求里的 `async` 决定。
//
// 能力与端点已收敛到 model_contracts，本迁移只处理适配器规格与旧文档行：
//  1. `adapter_specs.spec`：规格适配器的端点键与 `async.poll` 引用（JSON 里的键名）；
//  2. `doc_endpoint_docs`：旧端点的文档行（契约里已经没有它，留着就是永远打不开的导航项）。
//
// 幂等：data_migrations 标记 + 判据本身（替换后不再包含旧键）。dryRun 只数行数不写库。
func MigrateAsyncPath(gdb *gorm.DB, dryRun bool) (AsyncPathReport, error) {
	var rep AsyncPathReport
	if !dryRun && gdb.Migrator().HasTable(&model.DataMigration{}) {
		var n int64
		if err := gdb.Model(&model.DataMigration{}).
			Where("name = ?", MigrationNameAsyncPath).Count(&n).Error; err != nil {
			return rep, fmt.Errorf("db: 查询异步路径迁移标记失败: %w", err)
		}
		if n > 0 {
			return rep, nil
		}
	}

	const oldKey = "images/generations/async"

	// 规格适配器：JSON 里的键名与 async.poll 的取值都可能是旧键。
	// 必须先换 `@poll` 那条：先做短串替换会把 `.../async@poll` 变成 `...@poll` 的不完整键。
	specSQL := []string{
		`UPDATE adapter_specs SET spec = replace(spec::text, '"` + oldKey + `@poll"', '"images/generations@poll"')::jsonb
		  WHERE spec::text LIKE '%` + oldKey + `@poll%'`,
		`UPDATE adapter_specs SET spec = replace(spec::text, '"` + oldKey + `"', '"images/generations"')::jsonb
		  WHERE spec::text LIKE '%` + oldKey + `"%'`,
	}
	docSQL := `DELETE FROM doc_endpoint_docs WHERE doc_id = '` + oldKey + `' OR doc_id LIKE '` + oldKey + `@%'` +
		` OR doc_id = 'tasks/content' OR doc_id LIKE 'tasks/content@%'`

	if dryRun {
		if gdb.Migrator().HasTable("adapter_specs") {
			if err := gdb.Raw(`SELECT count(*) FROM adapter_specs WHERE spec::text LIKE '%` + oldKey + `%'`).
				Scan(&rep.Specs).Error; err != nil {
				return rep, err
			}
		}
		if gdb.Migrator().HasTable("doc_endpoint_docs") {
			if err := gdb.Raw(`SELECT count(*) FROM doc_endpoint_docs WHERE doc_id = '` + oldKey + `'`).
				Scan(&rep.Docs).Error; err != nil {
				return rep, err
			}
		}
		return rep, nil
	}

	if gdb.Migrator().HasTable("adapter_specs") {
		for i, q := range specSQL {
			res := gdb.Exec(q)
			if res.Error != nil {
				return rep, fmt.Errorf("db: 改写 adapter_specs（第 %d 条）失败: %w", i+1, res.Error)
			}
			rep.Specs += res.RowsAffected
		}
	}
	if gdb.Migrator().HasTable("doc_endpoint_docs") {
		res := gdb.Exec(docSQL)
		if res.Error != nil {
			return rep, fmt.Errorf("db: 清理失效接口文档失败: %w", res.Error)
		}
		rep.Docs = res.RowsAffected
	}

	if err := gdb.Create(&model.DataMigration{
		Name: MigrationNameAsyncPath, AppliedAt: time.Now(),
	}).Error; err != nil {
		return rep, fmt.Errorf("db: 写入异步路径迁移标记失败: %w", err)
	}
	return rep, nil
}

// LogAsyncPath 打印迁移结果（无变化时不打日志，避免每次启动刷屏）。
func LogAsyncPath(rep AsyncPathReport) {
	if rep.Specs == 0 && rep.Docs == 0 {
		return
	}
	logger.L().Info("已把图像异步并入 images/generations",
		zap.Int64("adapter_specs", rep.Specs), zap.Int64("docs", rep.Docs))
}
