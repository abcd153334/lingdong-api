package releaseupdate

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/releasecheck"
)

// 执行器种类。**一个枚举、两处使用**（任务行与心跳行），不要另起别名。
//
// agent：生产宿主机上的 `lingdong-api updater`（systemd 常驻），靠 Docker 完成拉镜像/切容器；
// dev：本地开发机上的 `lingdong-api updater`（由后端 supervise 拉起），
// 靠 go build + 进程替换完成更新。
//
// 为什么必须落库：任务表是全局的（一个库一张表），而执行器是**按机器**的。
// 不区分种类时，开发机的执行器会抢到生产任务 —— 那不是"更新错了版本"，
// 是"在错误的机器上换了代码"。
const (
	ExecutorAgent = "agent"
	ExecutorDev   = "dev"
)

// NormalizeExecutor 把空值归一到 agent：存量行（迁移前写入）没有这一列的值。
func NormalizeExecutor(v string) string {
	if v == "" {
		return ExecutorAgent
	}
	return v
}

// ObserveLatest 记录"本库见过的最高发布版本"，并报告**本次清单是否发生了回退**。
//
// 为什么需要：发布清单在 CDN 后面，实测出现过发版后仍连续十几分钟返回旧清单。
// 旧逻辑把"清单比当前版本旧"直接当成"已是最新"，于是回退被伪装成正常 ——
// 管理员既看不到新版本，也看不出异常。TUF 对这类问题的对策是让客户端记住
// 见过的最高版本，这里就是那份状态。
//
// 语义边界（重要）：
//   - 它**不是**"当前版本"的真相（那是 controller.Identity），也不参与"能不能升级"；
//   - 它只增不减；回退时**不更新**水位，仅返回 regressed=true 供上层告警；
//   - 同版本不同 commit（tag 被移动）不算回退，但会把 commit 更新成新的。
func (s *Service) ObserveLatest(ctx context.Context, version, commit string) (regressed bool, err error) {
	if version == "" {
		return false, nil
	}
	var row model.ReleaseSeen
	err = s.gdb.WithContext(ctx).Where("id = 1").First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, s.gdb.WithContext(ctx).Create(&model.ReleaseSeen{
			ID: 1, HighestVersion: version, HighestCommit: commit, UpdatedAt: time.Now(),
		}).Error
	}
	if err != nil {
		return false, err
	}

	if cmp, ok := releasecheck.Compare(version, row.HighestVersion); ok && cmp < 0 {
		// 清单比见过的最高版本还旧：不覆盖水位（否则下次就被"洗白"了）。
		return true, nil
	}
	if row.HighestVersion == version && row.HighestCommit == commit {
		return false, nil // 没变化就不写库，避免每 60 秒一次无意义的 UPDATE
	}
	return false, s.gdb.WithContext(ctx).Model(&model.ReleaseSeen{}).Where("id = 1").
		Updates(map[string]any{
			"highest_version": version,
			"highest_commit":  commit,
			"updated_at":      time.Now(),
		}).Error
}

// Watermark 读取当前水位（排障用；正常流程不读它）。
func (s *Service) Watermark(ctx context.Context) (model.ReleaseSeen, error) {
	var row model.ReleaseSeen
	err := s.gdb.WithContext(ctx).Where("id = 1").First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model.ReleaseSeen{}, nil
	}
	return row, err
}
