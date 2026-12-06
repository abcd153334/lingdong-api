package upgrader

import (
	"context"
	"fmt"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/pkg/disk"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/releaseupdate"
)

// 磁盘安全阈值。两侧不同是**部署差异**，不是口径漂移：生产一次要落一个
// 几百 MB 的镜像 + 一份数据库备份，本地只落一个几十 MB 的 exe。
const (
	minFreeGBDev   = 2
	minFreeGBAgent = 12
)

// checkDisk 在动手之前确认还有空间。
//
// 查不到容量时只警告不拦截：容量探测失败（无 statfs 的极简镜像、权限）是
// 监控问题，不该变成"更新永久不可用"。真正的写失败会在后面报 build_failed。
func checkDisk(path string, minFreeGB uint64) error {
	_, avail, err := disk.Usage(path)
	if err != nil {
		logger.L().Warn("磁盘容量探测失败，跳过空间校验", zap.String("path", path), zap.Error(err))
		return nil
	}
	if avail < minFreeGB<<30 {
		return failStage(releaseupdate.CodeDiskLow,
			fmt.Sprintf("可用磁盘不足 %dGB（当前 %.1fGB），先清理再更新", minFreeGB, float64(avail)/(1<<30)), nil)
	}
	return nil
}

// dataEpoch 取"已应用的迁移集合"指纹：`<条数>/<名称集合的 md5>`。
//
// 为什么本地也要算：更新会先跑迁移再起新代码。"新代码 + 已迁移的库"在本地
// 同样成立，而且更容易被忽视 —— 于是回滚后旧代码对着迁移过的库跑，故障
// 表现为"某些字段莫名读不到"，没有任何报错指向更新。
//
// 口径与 deploy/scripts/tag-release.sh、旧 ld-updater.sh 完全一致（同一条 SQL）。
// 注意它算的是**迁移指纹**，不是 backup.sh 里那份业务账务指纹（两者不可混）。
func dataEpoch(ctx context.Context, gdb *gorm.DB) (string, error) {
	var out string
	err := gdb.WithContext(ctx).Raw(
		`select count(*) || '/' || md5(coalesce(string_agg(name, ',' order by name), '')) from data_migrations`,
	).Row().Scan(&out)
	if err != nil {
		return "", fmt.Errorf("取数据迁移指纹失败: %w", err)
	}
	return out, nil
}
