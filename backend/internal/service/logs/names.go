package logs

import (
	"context"
	"strconv"
	"strings"

	"lingdong-api/internal/db"
)

// PortalDetail 是门户详情：在 Detail 基础上按白名单裁剪。
//
// 裁剪项（与既有两端约定一致）：渠道名 / 适配器 / IP / 上游单号 / 上游 usage 原文 /
// 计费快照（里面含 model_ratio 等平台定价参数）。
// 保留项：原始请求与响应、错误原文、扣费明细、耗时 —— 这些是用户自查需要的。
/* ------------------------------ 展示名解析 ------------------------------ */

// names 批量解析 id → 展示名（列名由调用方指定，避免 SQL 注入面）。
func names(ctx context.Context, tbl, col string, ids []uint64) map[uint64]string {
	out := map[uint64]string{}
	uniq := unique(ids)
	if len(uniq) == 0 {
		return out
	}
	var rows []struct {
		ID   uint64
		Name string
	}
	if err := db.DB.WithContext(ctx).
		Raw("SELECT id, "+col+" AS name FROM "+tbl+" WHERE id IN ?", uniq).Scan(&rows).Error; err != nil {
		return out
	}
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out
}

// KeyNames 解析 KEY 展示名（name 为空时退化为 key_prefix）。导出供门户导出复用。
func KeyNames(ctx context.Context, ids []uint64) map[uint64]string {
	out := map[uint64]string{}
	uniq := unique(ids)
	if len(uniq) == 0 {
		return out
	}
	var rows []struct {
		ID        uint64
		Name      string
		KeyPrefix string
	}
	if err := db.DB.WithContext(ctx).
		Raw("SELECT id, name, key_prefix FROM api_keys WHERE id IN ?", uniq).Scan(&rows).Error; err != nil {
		return out
	}
	for _, r := range rows {
		if r.Name != "" {
			out[r.ID] = r.Name
		} else {
			out[r.ID] = r.KeyPrefix
		}
	}
	return out
}

// taskPublicIDs 批量取对外任务号（内部 id → `task_xxx`）。
//
// 查不到的行（任务已被保留策略清理）不进 map：调用方按空串处理，
// 展示成"同步调用"而不是猜一个号出来。
func taskPublicIDs(ctx context.Context, ids []uint64) map[uint64]string {
	out := map[uint64]string{}
	uniq := unique(ids)
	if len(uniq) == 0 {
		return out
	}
	var rows []struct {
		ID       uint64
		PublicID string
	}
	if err := db.DB.WithContext(ctx).
		Raw("SELECT id, public_id FROM tasks WHERE id IN ?", uniq).Scan(&rows).Error; err != nil {
		return out
	}
	for _, r := range rows {
		out[r.ID] = r.PublicID
	}
	return out
}

func unique(ids []uint64) []uint64 {
	seen := make(map[uint64]struct{}, len(ids))
	out := make([]uint64, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// UsageIDOf 解析字符串 id（供控制器统一处理非法值，避免各处重复 strconv）。
func UsageIDOf(raw string) (uint64, bool) {
	n, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil || n == 0 {
		return 0, false
	}
	return n, true
}
