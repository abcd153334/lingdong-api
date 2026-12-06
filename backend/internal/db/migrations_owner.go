package db

import "gorm.io/gorm"

// MigrateSingleOwner 保证「有且仅有一个站点所有者」。
//
// 为什么需要 owner：一键更新等于**在宿主机上换掉正在运行的代码**，它不该和
// "改个昵称"享受同一档权限。系统此前只有 role（0 管理 / 1 普通），所有管理员
// 平权 —— 任何管理员都能触发更新。owner 是这条能力的唯一闸门。
//
// 幂等：只在"一个 owner 都没有"时才写。重复执行不产生任何副作用，
// 因此不需要 data_migrations 标记 —— 标记会掩盖"owner 被误删"这类现场问题。
func MigrateSingleOwner(gdb *gorm.DB) error {
	if !gdb.Migrator().HasTable("users") {
		return nil
	}
	var n int64
	if err := gdb.Table("users").Where("is_owner AND deleted_at IS NULL").Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	// 出厂/存量库：把最早的管理员指定为 owner。选最早而不是随机，
	// 是因为它通常是部署者本人，且结果稳定可复现。
	return gdb.Exec(`
		UPDATE users SET is_owner = true
		 WHERE id = (
		   SELECT id FROM users
		    WHERE role = 0 AND deleted_at IS NULL
		    ORDER BY id
		    LIMIT 1
		 )`).Error
}
