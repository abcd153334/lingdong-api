package storageusage

import (
	"context"
	"fmt"

	"gorm.io/gorm"

	"lingdong-api/internal/db"
)

// ProjectBytes 是单个项目/应用的去重字节汇总。
type ProjectBytes struct {
	BillableBytes int64
	UsedBytes     int64
	BlobCount     int64
}

// projectScope 描述「哪些项目」参与统计（owner / 单项目 / 单应用）。
type projectScope struct {
	cte string
	arg any
}

func ownerScope(userID uint64) projectScope {
	return projectScope{
		cte: `SELECT cp.id FROM canvas_projects cp
			JOIN project_members pm ON pm.project_id = cp.id AND pm.role = 'owner'
			WHERE pm.user_id = ?`,
		arg: userID,
	}
}

func singleProjectScope(projectID string) projectScope {
	return projectScope{cte: `SELECT id FROM canvas_projects WHERE id = ?`, arg: projectID}
}

func appScope(appID uint64) projectScope {
	return projectScope{cte: `SELECT id FROM canvas_projects WHERE app_id = ?`, arg: appID}
}

// projectRefsCTE 是项目 live ref 的唯一 CTE 片段（供项目字节统计与待绑定去重复用）。
// refs 包含：workspace_paths、未归档 project_outputs、未删/未撤回聊天附件，
// 并保留逐 ref 的 billable 标记（路径豁免规则只在 sprintfPathBillable 一处）。
func projectRefsCTE(scope projectScope) string {
	return `scoped_projects AS (` + scope.cte + `),
	refs AS (
		SELECT wp.project_id AS project_id, wp.blob_id,
		       ` + sprintfPathBillable("wp") + ` AS billable
		FROM workspace_paths wp
		JOIN scoped_projects sp ON sp.id = wp.project_id
		WHERE wp.blob_id <> ''
		UNION ALL
		SELECT po.project_id AS project_id, po.blob_id,
		       ` + sprintfPathBillable("po") + ` AS billable
		FROM project_outputs po
		JOIN scoped_projects sp ON sp.id = po.project_id
		WHERE po.blob_id <> '' AND po.archived_at IS NULL
		UNION ALL
		SELECT pcm.project_id AS project_id, (att->>'blobId') AS blob_id, true AS billable
		FROM project_chat_messages pcm
		JOIN scoped_projects sp ON sp.id = pcm.project_id
		CROSS JOIN LATERAL jsonb_array_elements(COALESCE(pcm.attachments, '[]'::jsonb)) att
		WHERE pcm.deleted_at IS NULL AND pcm.recalled_at IS NULL
		  AND COALESCE(att->>'blobId', '') <> ''
	)`
}

// projectBytesQuery 是项目字节统计的唯一 SQL 生成器：
//   - live ref 来自 workspace_paths、未归档 project_outputs、未删/未撤回聊天附件；
//   - 按 blob_id 聚合，任一 ref 可计费即整块占用的 blob 计费，避免同 blob 多路径重复计；
//   - 只统计活跃 blob（deleting_at IS NULL）。
//   - groupByProject=false 时全局去重（用户/应用总量）；true 时按项目分别去重（列表展示）。
func projectBytesQuery(scope projectScope, groupByProject bool) string {
	refs := "WITH " + projectRefsCTE(scope)
	if groupByProject {
		return refs + `,
	dedup AS (
		SELECT r.project_id, r.blob_id, bool_or(r.billable) AS billable
		FROM refs r
		GROUP BY r.project_id, r.blob_id
	)
	SELECT d.project_id AS project_id,
		COALESCE(SUM(b.size) FILTER (WHERE d.billable), 0) AS billable_bytes,
		COALESCE(SUM(b.size), 0) AS used_bytes,
		COUNT(*) AS blob_count
	FROM dedup d
	JOIN blobs b ON b.sha256 = d.blob_id AND b.deleting_at IS NULL
	GROUP BY d.project_id`
	}
	return refs + `,
	dedup AS (
		SELECT r.blob_id, bool_or(r.billable) AS billable
		FROM refs r
		GROUP BY r.blob_id
	)
	SELECT
		COALESCE(SUM(b.size) FILTER (WHERE d.billable), 0) AS billable_bytes,
		COALESCE(SUM(b.size), 0) AS used_bytes,
		COUNT(*) AS blob_count
	FROM dedup d
	JOIN blobs b ON b.sha256 = d.blob_id AND b.deleting_at IS NULL`
}

func projectBytesWithScope(gdb *gorm.DB, scope projectScope) (ProjectBytes, error) {
	var row struct {
		BillableBytes int64 `gorm:"column:billable_bytes"`
		UsedBytes     int64 `gorm:"column:used_bytes"`
		BlobCount     int64 `gorm:"column:blob_count"`
	}
	if err := gdb.Raw(projectBytesQuery(scope, false), scope.arg).Scan(&row).Error; err != nil {
		return ProjectBytes{}, err
	}
	return ProjectBytes{
		BillableBytes: row.BillableBytes,
		UsedBytes:     row.UsedBytes,
		BlobCount:     row.BlobCount,
	}, nil
}

// ProjectBytesByIDs 批量汇总多个项目的去重字节（管理台列表一次查询，避免 N+1）。
func ProjectBytesByIDs(gdb *gorm.DB, projectIDs []string) (map[string]ProjectBytes, error) {
	out := make(map[string]ProjectBytes, len(projectIDs))
	if len(projectIDs) == 0 {
		return out, nil
	}
	scope := projectScope{cte: `SELECT id FROM canvas_projects WHERE id IN ?`, arg: projectIDs}
	var rows []struct {
		ProjectID     string `gorm:"column:project_id"`
		BillableBytes int64  `gorm:"column:billable_bytes"`
		UsedBytes     int64  `gorm:"column:used_bytes"`
		BlobCount     int64  `gorm:"column:blob_count"`
	}
	if err := gdb.Raw(projectBytesQuery(scope, true), scope.arg).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ProjectID] = ProjectBytes{
			BillableBytes: r.BillableBytes,
			UsedBytes:     r.UsedBytes,
			BlobCount:     r.BlobCount,
		}
	}
	return out, nil
}

// sprintfPathBillable 复用同一路径判定片段（alias 只由本文件传入硬编码表别名）。
// 排除内部运行时（.agent/.preview）与服务端物化投影 project.json，与
// collab/blobs.IsInternalPath 语义一致但避免包环。
func sprintfPathBillable(alias string) string {
	return fmt.Sprintf(`(lower(%s.path) NOT LIKE '.agent/%%' AND lower(%s.path) NOT LIKE '.preview/%%' AND lower(%s.path) <> 'project.json')`,
		alias, alias, alias)
}

func projectBytesForOwner(gdb *gorm.DB, userID uint64) (ProjectBytes, error) {
	return projectBytesWithScope(gdb, ownerScope(userID))
}

// ProjectBytesTx 汇总单个项目的去重字节（管理台复用；tx 可为普通 DB 连接或事务）。
func ProjectBytesTx(tx *gorm.DB, projectID string) (ProjectBytes, error) {
	return projectBytesWithScope(tx, singleProjectScope(projectID))
}

// AppBytes 汇总单个应用下全部项目的去重字节（管理台统计共用同一去重逻辑）。
func AppBytes(ctx context.Context, appID uint64) (ProjectBytes, error) {
	return projectBytesWithScope(db.DB.WithContext(ctx), appScope(appID))
}

func projectCountForOwnerTx(tx *gorm.DB, userID uint64) (int64, error) {
	var n int64
	err := tx.Raw(`SELECT COUNT(*) FROM canvas_projects cp
		JOIN project_members pm ON pm.project_id = cp.id AND pm.role = 'owner'
		WHERE pm.user_id = ?`, userID).Scan(&n).Error
	return n, err
}

// documentBytesForOwnerTx 统计 owner 名下项目 Y.Doc 数据库占用（仅展示，不计入文件配额）。
func documentBytesForOwnerTx(tx *gorm.DB, userID uint64) (int64, error) {
	var n int64
	err := tx.Raw(`WITH owned AS (`+ownerScope(userID).cte+`)
		SELECT
			COALESCE((SELECT SUM(octet_length(ds.state)) FROM doc_snapshots ds JOIN owned o ON o.id = ds.project_id), 0)
			+ COALESCE((SELECT SUM(octet_length(du."update")) FROM doc_updates du JOIN owned o ON o.id = du.project_id), 0)`,
		userID).Scan(&n).Error
	return n, err
}
