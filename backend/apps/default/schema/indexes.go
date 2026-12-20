package schema

import "lingdong-api/internal/appkit"

// Indexes 是默认应用模块向 db 包声明的全部索引。
//
// 命名约束由 app:verify 校验：只允许 idx_app_default_ / uq_app_default_ 前缀。
var Indexes = []appkit.Index{
	{
		Name:     "uq_app_default_media_sha",
		SQL:      `CREATE UNIQUE INDEX IF NOT EXISTS uq_app_default_media_sha ON app_default_media (app_id, sha256)`,
		Required: true,
	},
	{
		Name: "idx_app_default_media_created",
		SQL:  `CREATE INDEX IF NOT EXISTS idx_app_default_media_created ON app_default_media (app_id, created_at DESC)`,
	},
	{
		Name:     "uq_app_default_content_plugin",
		SQL:      `CREATE UNIQUE INDEX IF NOT EXISTS uq_app_default_content_plugin ON app_default_content_plugins (app_id, kind, slug)`,
		Required: true,
	},
	{
		Name: "idx_app_default_content_plugin_list",
		SQL:  `CREATE INDEX IF NOT EXISTS idx_app_default_content_plugin_list ON app_default_content_plugins (app_id, updated_at DESC)`,
	},
	{
		Name:     "uq_app_default_content_plugin_version",
		SQL:      `CREATE UNIQUE INDEX IF NOT EXISTS uq_app_default_content_plugin_version ON app_default_content_plugin_versions (package_id, version)`,
		Required: true,
	},
	{
		Name: "idx_app_default_content_plugin_versions",
		SQL:  `CREATE INDEX IF NOT EXISTS idx_app_default_content_plugin_versions ON app_default_content_plugin_versions (package_id, status, published_at DESC)`,
	},
	{
		Name: "idx_app_default_content_plugin_version_media",
		SQL:  `CREATE INDEX IF NOT EXISTS idx_app_default_content_plugin_version_media ON app_default_content_plugin_versions (media_id)`,
	},
	{
		Name:     "uq_app_default_work_asset",
		SQL:      `CREATE UNIQUE INDEX IF NOT EXISTS uq_app_default_work_asset ON app_default_work_assets (work_id, kind)`,
		Required: true,
	},
	{
		Name: "idx_app_default_work_public",
		SQL:  `CREATE INDEX IF NOT EXISTS idx_app_default_work_public ON app_default_works (app_id, status, published_at DESC, id DESC)`,
	},
	{
		Name: "idx_app_default_work_mine",
		SQL:  `CREATE INDEX IF NOT EXISTS idx_app_default_work_mine ON app_default_works (app_id, user_id, created_at DESC, id DESC)`,
	},
	{
		Name: "idx_app_default_work_category",
		SQL:  `CREATE INDEX IF NOT EXISTS idx_app_default_work_category ON app_default_works (app_id, category_id, status, published_at DESC, id DESC)`,
	},
}
