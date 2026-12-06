package schema

import "lingdong-api/internal/appkit"

// Indexes 是默认应用模块向 db 包声明的全部索引。
//
// 命名约束由 app:verify 校验：只允许 idx_app_default_ / uq_app_default_ 前缀。
var Indexes = []appkit.Index{
	{
		Name:     "uq_app_default_site_app",
		SQL:      `CREATE UNIQUE INDEX IF NOT EXISTS uq_app_default_site_app ON app_default_site_settings (app_id)`,
		Required: true,
	},
	{
		Name: "idx_app_default_gallery_list",
		SQL:  `CREATE INDEX IF NOT EXISTS idx_app_default_gallery_list ON app_default_site_gallery_items (app_id, sort, id)`,
	},
	{
		Name: "idx_app_default_tutorial_list",
		SQL:  `CREATE INDEX IF NOT EXISTS idx_app_default_tutorial_list ON app_default_site_tutorials (app_id, sort, id)`,
	},
	{
		Name: "idx_app_default_nav_list",
		SQL:  `CREATE INDEX IF NOT EXISTS idx_app_default_nav_list ON app_default_site_nav_links (app_id, sort, id)`,
	},
	{
		Name:     "uq_app_default_image_slot",
		SQL:      `CREATE UNIQUE INDEX IF NOT EXISTS uq_app_default_image_slot ON app_default_site_images (app_id, slot_key)`,
		Required: true,
	},
	{
		Name:     "uq_app_default_media_sha",
		SQL:      `CREATE UNIQUE INDEX IF NOT EXISTS uq_app_default_media_sha ON app_default_media (app_id, sha256)`,
		Required: true,
	},
	{
		Name: "idx_app_default_media_created",
		SQL:  `CREATE INDEX IF NOT EXISTS idx_app_default_media_created ON app_default_media (app_id, created_at DESC)`,
	},
}
