package db

import (
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
)

// 用户数据总量配额的**唯一键名**。读取方只走 `conf.System().Int(UserDataMaxBytesKey, ...)`，
// 不在各 handler 里重复写默认值。
const (
	UserDataMaxBytesKey     = "userdata.max_bytes"
	UserDataMaxBytesDefault = 4 << 20 // 4 MiB
)

// MigrateUserDataConfig 在缺键时写入用户数据总量默认配额（幂等）。
//
// 必须放在 RunMigrations（Seed 之后、LoadSystemConfig 之前）：
// 内存镜像在 LoadSystemConfig 时一次性装载，事后补写要等下一次热更新才生效；
// 而配额是写路径的 fail-closed 闸门，读不到就会退回默认值（这里显式写一行，
// 让运营能在管理台看到并调整）。已存在时**不覆盖**运营调过的值。
func MigrateUserDataConfig(gdb *gorm.DB) (bool, error) {
	raw, err := json.Marshal(UserDataMaxBytesDefault)
	if err != nil {
		return false, fmt.Errorf("db: 序列化 userdata 配额失败: %w", err)
	}
	row := model.SystemConfig{Key: UserDataMaxBytesKey, Value: model.JSON(raw), UpdatedAt: time.Now()}
	res := gdb.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if res.Error != nil {
		return false, fmt.Errorf("db: 写入 userdata 配额默认值失败: %w", res.Error)
	}
	return res.RowsAffected > 0, nil
}
