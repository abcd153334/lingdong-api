package db

import (
	"testing"
	"time"
)

// TestMigrateSiteDrop 守官网下线迁移的**无损**约束：旧官网表与媒资行必须保留，
// 只写入一次性迁移标记，重复执行幂等。
func TestMigrateSiteDrop(t *testing.T) {
	gdb := withIndexDB(t)

	for _, ddl := range []string{
		`CREATE TABLE app_default_site_settings (id bigserial PRIMARY KEY, app_id bigint)`,
		`CREATE TABLE app_default_site_gallery_items (id bigserial PRIMARY KEY, app_id bigint)`,
		`CREATE TABLE app_default_site_tutorials (id bigserial PRIMARY KEY, app_id bigint)`,
		`CREATE TABLE app_default_site_nav_links (id bigserial PRIMARY KEY, app_id bigint)`,
		`CREATE TABLE app_default_site_images (id bigserial PRIMARY KEY, app_id bigint)`,
	} {
		if err := gdb.Exec(ddl).Error; err != nil {
			t.Fatalf("建官网旧表失败: %v\n%s", err, ddl)
		}
	}

	now := time.Now().UTC()
	media := []map[string]any{
		{
			"id": "m-site", "app_id": 1, "kind": "image", "mime": "image/png", "size": 1,
			"sha256": "a", "storage_backend": "local", "storage_bucket": "b",
			"storage_key": "app-default/site/20260101/a.png", "original_name": "a.png",
			"created_by": 1, "created_at": now,
		},
		{
			"id": "m-icon", "app_id": 1, "kind": "image", "mime": "image/png", "size": 1,
			"sha256": "b", "storage_backend": "local", "storage_bucket": "b",
			"storage_key": "app-default/icons/20260101/b.png", "original_name": "b.png",
			"created_by": 1, "created_at": now,
		},
		{
			"id": "m-reused", "app_id": 1, "kind": "image", "mime": "image/png", "size": 1,
			"sha256": "c", "storage_backend": "local", "storage_bucket": "b",
			"storage_key": "app-default/site/20260101/c.png", "original_name": "c.png",
			"created_by": 1, "created_at": now,
		},
	}
	for _, row := range media {
		if err := gdb.Table("app_default_media").Create(row).Error; err != nil {
			t.Fatalf("插入媒资失败: %v", err)
		}
	}

	if err := MigrateSiteDrop(gdb); err != nil {
		t.Fatalf("迁移失败: %v", err)
	}
	for _, tbl := range []string{
		"app_default_site_settings",
		"app_default_site_gallery_items",
		"app_default_site_tutorials",
		"app_default_site_nav_links",
		"app_default_site_images",
	} {
		var exists bool
		if err := gdb.Raw(`SELECT to_regclass(?) IS NOT NULL`, tbl).Scan(&exists).Error; err != nil {
			t.Fatalf("查询 %s 是否存在失败: %v", tbl, err)
		}
		if !exists {
			t.Fatalf("%s 应被保留（无损升级），不能被删除", tbl)
		}
	}
	var left []string
	if err := gdb.Raw(`SELECT id FROM app_default_media ORDER BY id`).Scan(&left).Error; err != nil {
		t.Fatalf("查询媒资失败: %v", err)
	}
	if len(left) != 3 || left[0] != "m-icon" || left[1] != "m-reused" || left[2] != "m-site" {
		t.Fatalf("媒资行应全部保留，实际 = %v", left)
	}

	if err := MigrateSiteDrop(gdb); err != nil {
		t.Fatalf("重复执行应幂等: %v", err)
	}
	var marker int64
	if err := gdb.Table("data_migrations").Where("name = ?", MigrationNameSiteDrop).Count(&marker).Error; err != nil {
		t.Fatalf("查询迁移标记失败: %v", err)
	}
	if marker != 1 {
		t.Fatalf("迁移标记数量 = %d，期望 1（重复执行不得重复写入）", marker)
	}
}
