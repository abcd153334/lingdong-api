package db

import (
	"gorm.io/gorm"

	"lingdong-api/internal/model"
)

// MigrateProjectBlobLinks 一次性回填存量 blob 的项目归属（幂等）。
//
// 只在 project_blobs 表首次创建时执行：把历史 workspace_paths / project_outputs /
// 项目封面 / 聊天附件中已引用的 blob 补登记到 project_blobs，使「按项目校验 blob 归属」
// 对存量数据立即生效，不需要在运行时做多表兜底查询。
func MigrateProjectBlobLinks(gdb *gorm.DB) error {
	if !gdb.Migrator().HasTable(&model.ProjectBlob{}) {
		return nil
	}
	const stmt = `
INSERT INTO project_blobs (project_id, blob_id, created_at)
SELECT project_id, blob_id, now() FROM workspace_paths WHERE blob_id <> ''
UNION
SELECT project_id, blob_id, now() FROM project_outputs WHERE blob_id <> ''
UNION
SELECT id, cover_blob_id, now() FROM canvas_projects WHERE cover_blob_id <> ''
UNION
SELECT m.project_id, att->>'blobId', now()
  FROM project_chat_messages m, jsonb_array_elements(m.attachments) att
 WHERE att->>'blobId' IS NOT NULL AND char_length(att->>'blobId') = 64
ON CONFLICT DO NOTHING`
	return gdb.Exec(stmt).Error
}
