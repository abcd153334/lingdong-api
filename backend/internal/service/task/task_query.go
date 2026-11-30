package task

import (
	"context"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

// Get 按 id + 归属范围取任务（不存在/越权一律 ErrNotFound，不泄露存在性）。
func Get(ctx context.Context, id uint64, scope Scope) (*model.Task, error) {
	if err := rejectEmptyScope("get", scope, id); err != nil {
		return nil, err
	}
	var t model.Task
	q := scope.applyScope(db.DB.WithContext(ctx).Where("id = ?", id))
	if err := q.First(&t).Error; err != nil {
		return nil, ErrNotFound
	}
	return &t, nil
}

// IsPublicID 判断一个字符串是否是合法的对外任务号。
//
// 只认 `task_` + 26 位：ULID 是 Crockford base32 的 26 字符，迁移回填的
// 十六进制串也是 26 位。**不解析内容**（不把号反解成 id）—— 号是不透明的，
// 反解只会给未来换算法留下一个隐式约束。
func IsPublicID(raw string) bool {
	s := strings.TrimSpace(raw)
	return len(s) == len(model.PublicIDPrefix)+26 && strings.HasPrefix(s, model.PublicIDPrefix)
}

// GetByRef 按对外任务号取任务（归属由 scope 限定，越权与不存在同码）。
//
// 所有 HTTP 入口都走这一个函数：路径参数、游标、再生成源任务号都是同一套号，
// 各自写一份 WHERE 就一定会有一处忘了带 scope —— 那就是越权读别人的产物。
func GetByRef(ctx context.Context, ref string, scope Scope) (*model.Task, error) {
	if !IsPublicID(ref) {
		return nil, ErrNotFound
	}
	if err := rejectEmptyScope("get_by_ref", scope, 0); err != nil {
		return nil, err
	}
	var t model.Task
	q := scope.applyScope(db.DB.WithContext(ctx).Where("public_id = ?", ref))
	if err := q.First(&t).Error; err != nil {
		return nil, ErrNotFound
	}
	return &t, nil
}

// ListByRefs 按一组对外任务号批量取任务（保持入参顺序，去重）。
//
// 为什么必须一条 SQL：`/suno/fetch` 最多收 100 个 id，逐条 GetByRef 就是 100 次
// 往返 + 100 次越权判定；而批量查询有明确的性能承诺（客户端每 2 秒轮一次）。
//
// 语义与 GetByRef 一致：**任一条**不存在或越权 → 整批 ErrNotFound。
// 不做"能取几条给几条"：那样调用方无法区分"某条还在排队"与"某条根本不是我的"。
func ListByRefs(ctx context.Context, refs []string, scope Scope) ([]model.Task, error) {
	if len(refs) == 0 {
		return nil, ErrNotFound
	}
	seen := make(map[string]bool, len(refs))
	keys := make([]string, 0, len(refs))
	for _, r := range refs {
		k := strings.TrimSpace(r)
		if k == "" || seen[k] {
			continue
		}
		if !IsPublicID(k) {
			return nil, ErrNotFound
		}
		seen[k] = true
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil, ErrNotFound
	}
	if err := rejectEmptyScope("list_by_refs", scope, 0); err != nil {
		return nil, err
	}
	var rows []model.Task
	q := scope.applyScope(db.DB.WithContext(ctx).Where("public_id IN ?", keys))
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) != len(keys) {
		// 差了任何一条都判整批不可取：调用方据此认为"输入里有非法号"。
		return nil, ErrNotFound
	}
	byKey := make(map[string]model.Task, len(rows))
	for _, r := range rows {
		byKey[r.PublicID] = r
	}
	out := make([]model.Task, 0, len(keys))
	for _, k := range keys {
		out = append(out, byKey[k])
	}
	return out, nil
}

// ResolveRef 把对外任务号换成内部数值 id（只用于「必须用 id 的地方」，如列表游标）。
func ResolveRef(ctx context.Context, ref string) (uint64, error) {
	if !IsPublicID(ref) {
		return 0, ErrNotFound
	}
	var id uint64
	if err := db.DB.WithContext(ctx).Model(&model.Task{}).
		Where("public_id = ?", ref).Select("id").Scan(&id).Error; err != nil {
		return 0, err
	}
	if id == 0 {
		return 0, ErrNotFound
	}
	return id, nil
}

// List 返回任务列表与总数（scope 限定归属，filter 叠加筛选；按 id 倒序）。
//
// 「先 Count 再 Find」必须各建一条链：GORM 的 *gorm.DB 在 Count 后会被复用
// （statement 已带上 COUNT 的 select/order），沿用同一条链第二次查询会拿到错结果。
func List(ctx context.Context, scope Scope, f ListFilter) ([]model.Task, int64, error) {
	if err := rejectEmptyScope("list", scope, 0); err != nil {
		return nil, 0, err
	}
	build := func() *gorm.DB {
		q := scope.applyScope(db.DB.WithContext(ctx).Model(&model.Task{}))
		if f.UserID != 0 {
			q = q.Where("user_id = ?", f.UserID)
		}
		if f.AppScoped {
			// 归因链 tasks.key_id → api_keys.app_id。子查询而不是 JOIN：
			// Count 与 Find 共用 build()，JOIN 会让两者都要多一份去重顾虑。
			q = q.Where("key_id IN (SELECT id FROM api_keys WHERE app_id = ?)", f.AppID)
		}
		if f.Status != "" {
			q = q.Where("status = ?", f.Status)
		}
		if f.Model != "" {
			q = q.Where("model = ?", f.Model)
		}
		if f.Modality != "" {
			q = q.Where("modality = ?", f.Modality)
		}
		if f.After != 0 {
			q = q.Where("id < ?", f.After)
		}
		return q
	}

	var total int64
	if err := build().Count(&total).Error; err != nil {
		return nil, 0, err
	}
	size := f.PageSize
	page := f.Page
	if size <= 0 {
		page, size = normalizePage(f.Page, f.PageSize)
	}
	// 显式回落：`Order("")` 在 GORM 里会拼出空的 ORDER BY 片段，是语法错误
	// 而不是"不排序"。默认值必须在这里给出，不能指望每个调用方都传。
	orderBy := f.OrderBy
	if orderBy == "" {
		orderBy = "id DESC"
	}
	q := build()
	if f.After != 0 {
		// 游标分页：不再偏移，直接取 after 之后的 size 条。
		//
		// 这里**强制 id DESC 并忽略 f.OrderBy**：`id < after` 这个游标条件只有在
		// "按 id 单调倒序"下才成立，换成 created_at 就会漏行/重复行。
		// 该分支只由 /v1/tasks 兼容端点使用，那个端点不声明 sort。
		q = q.Order("id DESC").Limit(size)
	} else {
		if page < 1 {
			page = 1
		}
		q = q.Order(orderBy).Offset((page - 1) * size).Limit(size)
	}
	var rows []model.Task
	if err := q.Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// cas 是状态推进的唯一实现（§4.7.1）：UPDATE ... WHERE id=? AND status IN (from)，返回是否命中。
func cas(ctx context.Context, id uint64, from []string, to string, extra map[string]any) (bool, error) {
	updates := map[string]any{"status": to}
	for k, v := range extra {
		updates[k] = v
	}
	res := db.DB.WithContext(ctx).Model(&model.Task{}).Where("id = ? AND status IN ?", id, from).Updates(updates)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}
