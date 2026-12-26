// Package projectcleanup 定义项目域按 project_id 归属的全部表与统一删除清单。
//
// 项目删除（canvasapi.removeProjectCascade）与孤儿回收（worker.CanvasProjectOrphanJob）
// 必须共用同一份清单：两处各写一份迟早漂移，新增项目域表时只改一处会留下永远清不掉的残留。
//
// 注意：任务消息/回调（canvas_task_messages / canvas_task_calls）按 task_id 归属，
// 不在本清单内（删除项目时由调用方按 taskIDs 先删，孤儿回收按 task_id NOT IN 清理）。
package projectcleanup

import (
	"gorm.io/gorm"
)

// projectScopedTables 是全部按 project_id 归属的项目域表（顺序即删除顺序）。
var projectScopedTables = []string{
	"canvas_work_imports",
	"project_members",
	"project_invitations",
	"project_activity",
	"project_chat_messages",
	"project_chat_reads",
	"doc_updates",
	"doc_snapshots",
	"collab_rooms",
	"node_generation_guards",
	"canvas_task_batches",
	"canvas_tasks",
	"workspace_paths",
	"project_blobs",
	"project_upload_pending",
	"project_outputs",
	"canvas_run_events",
	"task_outbox",
	"canvas_calls",
}

// ScopedTables 返回项目域表清单的副本（测试与文档核对用）。
func ScopedTables() []string {
	out := make([]string, len(projectScopedTables))
	copy(out, projectScopedTables)
	return out
}

// DeleteByProjectTx 在事务内删除指定项目的全部项目域行（不含 canvas_projects 本身）。
func DeleteByProjectTx(tx *gorm.DB, projectID string) error {
	for _, table := range projectScopedTables {
		if err := tx.Exec(`DELETE FROM `+table+` WHERE project_id = ?`, projectID).Error; err != nil {
			return err
		}
	}
	return nil
}

// DeleteOrphans 回收项目已不存在的项目域残留行，返回删除总行数。
//
// task_outbox 带 `project_id <> ”` 条件：project_id 为空的是用户级事件（通知/存储用量），
// 不属于任何项目，绝不能被项目孤儿回收误删。
func DeleteOrphans(gdb *gorm.DB) (int64, error) {
	var total int64
	for _, table := range projectScopedTables {
		res := gdb.Exec(
			`DELETE FROM ` + table + ` WHERE project_id <> '' AND project_id NOT IN (SELECT id FROM canvas_projects)`)
		if res.Error != nil {
			return total, res.Error
		}
		total += res.RowsAffected
	}
	return total, nil
}
