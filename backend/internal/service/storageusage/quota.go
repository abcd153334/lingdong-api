package storageusage

import (
	"context"
	"strconv"

	"gorm.io/gorm"

	"lingdong-api/internal/pkg/groupcfg"
)

const quotaLockPrefix = "storage-quota:"

// AdvisoryLockTx 获取用户级存储配额事务锁（事务结束自动释放）。
//
// 锁序约定：项目行锁（若有）→ 用户配额 advisory 锁 → blob/路径写入。
// 同一事务内重复获取是幂等的（PostgreSQL 事务级 advisory lock 可重入）。
func AdvisoryLockTx(tx *gorm.DB, userID uint64) error {
	if tx == nil || userID == 0 {
		return nil
	}
	return tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`,
		quotaLockPrefix+strconv.FormatUint(userID, 10)).Error
}

// billableUsedTx 在事务内重算「长期活跃 + 项目可计费 + 待绑定上传」总量。
func billableUsedTx(tx *gorm.DB, userID uint64) (int64, error) {
	var lt int64
	if err := tx.Raw(`SELECT COALESCE(SUM(size_bytes), 0) FROM longterm_files
		WHERE user_id = ? AND expires_at > now()`, userID).Scan(&lt).Error; err != nil {
		return 0, err
	}
	pb, err := projectBytesForOwner(tx, userID)
	if err != nil {
		return 0, err
	}
	pending, err := pendingBytesForOwnerTx(tx, userID)
	if err != nil {
		return 0, err
	}
	return lt + pb.BillableBytes + pending, nil
}

// EnsureLongTermUploadTx 在事务内做长期上传的权威配额校验（advisory 锁 → 策略 → 全量用量）。
//
// 成功返回当前策略（调用方据此写 expires_at）；超限返回 *QuotaError，未开通返回
// ErrStorageDisabled。调用方负责把错误映射回自身域错误。
func EnsureLongTermUploadTx(tx *gorm.DB, userID uint64, incoming int64) (groupcfg.Policy, error) {
	if err := AdvisoryLockTx(tx, userID); err != nil {
		return groupcfg.Policy{}, err
	}
	group, err := userGroupTx(tx, userID)
	if err != nil {
		return groupcfg.Policy{}, err
	}
	policy, ok := groupcfg.StoragePolicy(group)
	if !ok {
		return groupcfg.Policy{}, ErrStorageDisabled
	}
	used, err := billableUsedTx(tx, userID)
	if err != nil {
		return groupcfg.Policy{}, err
	}
	quota := policy.StorageMB << 20
	if incoming > 0 && used+incoming > quota {
		return groupcfg.Policy{}, &QuotaError{Used: used, Quota: quota, Need: incoming, Over: overOf(used, quota)}
	}
	return policy, nil
}

// EnsureWithinQuotaTx 在写后做权威配额校验（调用方在同一事务内已写入新的 live ref）。
//
// 自动处理「同路径替换旧内容」：因为重算的是写后净额，旧 blob 释放已体现在结果里。
// 成功后调用方应入队用量变更事件。
func EnsureWithinQuotaTx(tx *gorm.DB, userID uint64) error {
	if tx == nil || userID == 0 {
		return nil
	}
	if err := AdvisoryLockTx(tx, userID); err != nil {
		return err
	}
	group, err := userGroupTx(tx, userID)
	if err != nil {
		return err
	}
	policy, ok := groupcfg.StoragePolicy(group)
	if !ok {
		return ErrStorageDisabled
	}
	used, err := billableUsedTx(tx, userID)
	if err != nil {
		return err
	}
	quota := policy.StorageMB << 20
	if used > quota {
		return &QuotaError{Used: used, Quota: quota, Over: used - quota}
	}
	return nil
}

// PreflightUpload 在写对象之前做只读预检（避免白写对象/白读上传体）。
// 长期上传与项目 blob 上传共用同一判定：未开通或本次写入会超配额即拒绝。
func PreflightUpload(ctx context.Context, userID uint64, size int64) error {
	if userID == 0 {
		return nil
	}
	sn, err := Snapshot(ctx, userID)
	if err != nil {
		return err
	}
	if !sn.Enabled {
		return ErrStorageDisabled
	}
	quota := sn.quotaBytes()
	if size > 0 && sn.UsedBytes+size > quota {
		return &QuotaError{Used: sn.UsedBytes, Quota: quota, Need: size, Over: overOf(sn.UsedBytes, quota)}
	}
	return nil
}

// PreflightProjectUpload 是 PreflightUpload 的项目面别名（语义相同，供画布上传入口使用）。
func PreflightProjectUpload(ctx context.Context, userID uint64, size int64) error {
	return PreflightUpload(ctx, userID, size)
}

// CheckCanStartStorageTask 在创建会产生项目文件的任务前预检：
// 未开通 → ErrStorageDisabled；已满/超额 → *QuotaError（不冻结计费）。
func CheckCanStartStorageTask(ctx context.Context, ownerID uint64) error {
	if ownerID == 0 {
		return nil
	}
	sn, err := Snapshot(ctx, ownerID)
	if err != nil {
		return err
	}
	if !sn.Enabled {
		return ErrStorageDisabled
	}
	quota := sn.quotaBytes()
	if sn.UsedBytes >= quota {
		return &QuotaError{Used: sn.UsedBytes, Quota: quota, Over: overOf(sn.UsedBytes, quota)}
	}
	return nil
}
