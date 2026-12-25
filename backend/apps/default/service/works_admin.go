package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	dm "lingdong-api/apps/default/model"
)

// ReviewWork 执行状态流转：通过 / 驳回 / 下架。
//
// 全部走条件 UPDATE：并发点击时只有一次能命中，其余返回 ErrWorkState（409）。
func ReviewWork(ctx context.Context, gdb *gorm.DB, appID, adminID uint64, workID, status, reason string) error {
	target, ok := WireStatus(strings.TrimSpace(status))
	if !ok || target == dm.WorkStatusDraft || target == dm.WorkStatusPending {
		return workInvalid("目标状态不合法")
	}
	reason = strings.TrimSpace(reason)
	if (target == dm.WorkStatusRejected || target == dm.WorkStatusOffline) && reason == "" {
		return workInvalid("请填写原因")
	}
	if len([]rune(reason)) > worksReasonMax {
		return workInvalid("原因不能超过 500 字")
	}

	now := time.Now().UTC()
	updates := map[string]any{
		"status": target, "reviewed_by": adminID, "reviewed_at": now, "updated_at": now,
	}
	var from []int
	switch target {
	case dm.WorkStatusApproved:
		from = []int{dm.WorkStatusPending}
		updates["published_at"] = now
		updates["reject_reason"] = ""
	case dm.WorkStatusRejected:
		from = []int{dm.WorkStatusPending}
		updates["reject_reason"] = reason
	case dm.WorkStatusOffline:
		from = []int{dm.WorkStatusApproved}
		updates["reject_reason"] = reason
	}

	res := gdb.WithContext(ctx).Model(&dm.Work{}).
		Where("id = ? AND app_id = ? AND status IN ?", workID, appID, from).
		Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrWorkState
	}
	return nil
}

// AdminDelete 硬删除任意状态的作品（行 + 对象）。
func AdminDelete(ctx context.Context, gdb *gorm.DB, appID uint64, workID string) error {
	var w dm.Work
	if err := gdb.WithContext(ctx).Where("id = ? AND app_id = ?", workID, appID).First(&w).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrWorkNotFound
		}
		return err
	}
	return hardDeleteWork(ctx, gdb, &w)
}

// PublicAsset 返回公开作品的封面/视频资产（仅 approved）。
func PublicAsset(ctx context.Context, gdb *gorm.DB, appID uint64, workID, kind string) (*dm.WorkAsset, error) {
	kind, ok := workKindOf(kind)
	if !ok || kind == dm.WorkAssetProject {
		return nil, ErrWorkNotFound
	}
	var w dm.Work
	if err := gdb.WithContext(ctx).
		Where("id = ? AND app_id = ? AND status = ?", workID, appID, dm.WorkStatusApproved).
		First(&w).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrWorkNotFound
		}
		return nil, err
	}
	return assetOf(ctx, gdb, workID, kind)
}

// AdminAsset 返回任意状态作品的封面/视频资产（审核预览用）。
//
// 与 PublicAsset 的分工：公开面只放行 approved；审核要看的是 pending/rejected/
// offline —— 走公开面必然 404，所以管理端必须有这一条覆盖全状态的读路径。
// 项目包不在此开放（导出走作者侧下载）。
func AdminAsset(ctx context.Context, gdb *gorm.DB, appID uint64, workID, kind string) (*dm.WorkAsset, error) {
	kind, ok := workKindOf(kind)
	if !ok || kind == dm.WorkAssetProject {
		return nil, ErrWorkNotFound
	}
	var w dm.Work
	if err := gdb.WithContext(ctx).Where("id = ? AND app_id = ?", workID, appID).
		First(&w).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrWorkNotFound
		}
		return nil, err
	}
	return assetOf(ctx, gdb, workID, kind)
}

// IncrementCloneCountTx 在事务内累加已通过审核作品的拉取次数。
// 与作品导出下载、云端导入共用同一条件，避免成功判定不一致。
func IncrementCloneCountTx(tx *gorm.DB, appID uint64, workID string) error {
	return tx.Model(&dm.Work{}).
		Where("id = ? AND app_id = ? AND status = ?", workID, appID, dm.WorkStatusApproved).
		UpdateColumn("clone_count", gorm.Expr("clone_count + 1")).Error
}

// DownloadProject 返回作品与项目包资产；count=true 时原子累加克隆数（HEAD 不计数）。
func DownloadProject(ctx context.Context, gdb *gorm.DB, appID uint64, workID string, count bool) (*dm.Work, *dm.WorkAsset, error) {
	var w dm.Work
	if err := gdb.WithContext(ctx).
		Where("id = ? AND app_id = ? AND status = ?", workID, appID, dm.WorkStatusApproved).
		First(&w).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, ErrWorkNotFound
		}
		return nil, nil, err
	}
	if count {
		if err := IncrementCloneCountTx(gdb.WithContext(ctx), appID, workID); err != nil {
			return nil, nil, err
		}
	}
	asset, err := assetOf(ctx, gdb, workID, dm.WorkAssetProject)
	if err != nil {
		return nil, nil, err
	}
	return &w, asset, nil
}
