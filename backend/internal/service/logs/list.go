package logs

import (
	"context"
	"strings"

	"lingdong-api/internal/db"
	"lingdong-api/internal/service/appref"
	"lingdong-api/internal/service/iconindex"
	"lingdong-api/internal/service/iconref"
)

/* ------------------------------ 条件构造 ------------------------------ */

// table 返回查询表名（明细 / 归档）。
func table(scope string) string {
	if scope == ScopeArchive {
		return "usages_archive"
	}
	return "usages"
}

// where 构造 WHERE 子句（返回 " AND ..." 形式，空条件返回空串）。
func where(f Filter) (string, []any) {
	var sb strings.Builder
	args := make([]any, 0, 8)
	add := func(cond string, vs ...any) {
		sb.WriteString(" AND " + cond)
		args = append(args, vs...)
	}
	if f.UserID > 0 {
		add("user_id = ?", f.UserID)
	}
	if f.UsageID > 0 {
		add("id = ?", f.UsageID)
	}
	if f.Model != "" {
		add("model = ?", f.Model)
	}
	if f.ChannelID > 0 {
		add("channel_id = ?", f.ChannelID)
	}
	if f.AppScoped {
		// 归因链：usages.key_id → api_keys.app_id；归档表 usages_archive 列集相同，
		// 同一条条件两边通用。用子查询而不是 JOIN：
		// COUNT / SELECT / 导出三处都靠 `tbl` 拼表名，JOIN 要同时改三处表引用。
		add("key_id IN (SELECT id FROM api_keys WHERE app_id = ?)", f.AppID)
	}
	if f.ChannelKeyID != "" {
		add("channel_key_id = ?", f.ChannelKeyID)
	}
	if f.Modality != "" {
		add("modality = ?", f.Modality)
	}
	if f.CallKind != "" {
		add("call_kind = ?", f.CallKind)
	}
	if f.RequestID != "" {
		add("request_id = ?", f.RequestID)
	}
	if f.UpstreamRequestID != "" {
		add("upstream_request_id = ?", f.UpstreamRequestID)
	}
	if !f.From.IsZero() {
		add("created_at >= ?", f.From)
	}
	if !f.To.IsZero() {
		add("created_at < ?", f.To)
	}
	if c, ok := kindCond(f.Kind); ok {
		add(c)
	}
	if c, ok := statusCond(f.Status); ok {
		add(c)
	}
	return sb.String(), args
}

// kindCond 将派生事件类型映射为状态条件。
func kindCond(kind string) (string, bool) {
	switch kind {
	case "consume":
		return "status = 'settled'", true
	case "pending":
		return "status = 'pending'", true
	case "client_abort":
		return "status = 'released' AND http_status = 499", true
	case "upstream_error":
		return "status = 'released' AND (http_status >= 500 OR http_status = 0)", true
	case "error":
		return "status = 'released' AND http_status >= 400 AND http_status < 499", true
	// 预检失败（C1）：一次都没打到上游就被拒，与 released 语义完全不同
	// （released 是"打出去了但失败"，rejected 是"根本没发"）。
	case "rejected":
		return "status = 'rejected'", true
	// 业务码优先、状态码回落：历史行没有 error_code（空串），
	// 它们的语义就是旧的「402 = 余额不足」，按状态码判仍然正确。
	// 判据集中成三个片段，SQL 与 Go 两处派生共用同一份措辞。
	case "rate_limited":
		return "status = 'rejected' AND http_status = 429", true
	case "insufficient_balance":
		return "status = 'rejected' AND " + insufficientCond, true
	case "auth_error":
		return "status = 'rejected' AND http_status IN (401, 403) AND NOT " + insufficientCond, true
	case "invalid_request":
		return "status = 'rejected' AND http_status NOT IN (401, 402, 403, 429) AND NOT " + insufficientCond, true
	}
	return "", false
}

// statusCond 将状态分组映射为 HTTP 状态条件。
func statusCond(status string) (string, bool) {
	switch status {
	case "ok":
		return "http_status >= 200 AND http_status < 300", true
	case "429":
		return "http_status = 429", true
	case "err":
		return "http_status >= 400 AND http_status < 500 AND http_status <> 429", true
	case "5xx":
		return "http_status >= 500 OR http_status = 0", true
	}
	return "", false
}

// kindOf 派生单行事件类型（与 kindCond 口径一致）。
func kindOf(status string, httpStatus int, errorCode string) string {
	switch status {
	case "settled":
		return "consume"
	case "pending":
		return "pending"
	case "rejected":
		switch {
		case httpStatus == 429:
			return "rate_limited"
		case isInsufficient(errorCode, httpStatus):
			return "insufficient_balance"
		case httpStatus == 401 || httpStatus == 403:
			return "auth_error"
		default:
			return "invalid_request"
		}
	case "released":
		switch {
		case httpStatus == 499:
			return "client_abort"
		case httpStatus >= 500 || httpStatus == 0:
			return "upstream_error"
		default:
			return "error"
		}
	}
	return status
}

// isInsufficient 是 insufficientCond 的 Go 版本（同一份语义，两种载体）。
func isInsufficient(errorCode string, httpStatus int) bool {
	switch errorCode {
	case "insufficient_balance", "request_quota_exceeded":
		return true
	}
	return errorCode == "" && httpStatus == 402
}

// List 分页查询明细（scope=hot/archive），并解析用户/KEY/渠道展示名。
//
// base 是站点对外基址，只用于把图标 token 投影成可渲染地址。
func List(ctx context.Context, f Filter, page, size int, base string) ([]Item, int64, error) {
	tbl := table(f.Scope)
	cond, args := where(f)

	var total int64
	if err := db.DB.WithContext(ctx).
		Raw("SELECT COUNT(*) FROM "+tbl+" WHERE 1=1"+cond, args...).Scan(&total).Error; err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return []Item{}, 0, nil
	}

	var raw []RawRow
	q := "SELECT " + rawColumns + " FROM " + tbl + " WHERE 1=1" + cond + " ORDER BY id DESC LIMIT ? OFFSET ?"
	// 用 int64 算再夹紧：page 已在入口被 MaxPage 拦住，这里是第二道防线 ——
	// 负数 OFFSET 会让 PG 报 2201X，最终折成 500。
	offset := (int64(page) - 1) * int64(size)
	if offset < 0 {
		offset = 0
	}
	args = append(args, size, offset)
	if err := db.DB.WithContext(ctx).Raw(q, args...).Scan(&raw).Error; err != nil {
		return nil, 0, err
	}

	items := make([]Item, 0, len(raw))
	userIDs := make([]uint64, 0, len(raw))
	keyIDs := make([]uint64, 0, len(raw))
	chIDs := make([]uint64, 0, len(raw))
	modelIDs := make([]string, 0, len(raw))
	for _, r := range raw {
		userIDs = append(userIDs, r.UserID)
		keyIDs = append(keyIDs, r.KeyID)
		chIDs = append(chIDs, r.ChannelID)
		modelIDs = append(modelIDs, r.Model)
	}
	users := names(ctx, "users", "username", userIDs)
	keys := KeyNames(ctx, keyIDs)
	// 应用归属：整页一次 IN（appref 是唯一派生点）。补名失败只让该列空、不阻断列表 ——
	// 与上面三张名字表同一口径：一个展示字段的查询不该把整页（含门户投影）打成 500。
	apps, _ := appref.RefsOfKeys(ctx, db.DB, keyIDs)
	channels := names(ctx, "channels", "name", chIDs)
	// 图标和上面三张名字表在同一个位置补（见 iconindex 的包注释）：
	// 回落规则只在那里一份 —— 在 SQL 里再 JOIN 一次就是第二个派生点。
	icons := iconindex.Resolve(ctx, modelIDs, chIDs)
	// 对外任务号同批补：控制面只认 `task_` 串，下发内部自增 id 等于给一个
	// 「填进去必然 400」的值。放这里而不是 SQL 子查询里：调用记录页不依赖
	// tasks 表存在（归档/排障库、历史 schema 都可能有 usages 而没有 tasks）。
	for _, r := range raw {
		it := r.toItem()
		it.Username = users[r.UserID]
		it.KeyName = keys[r.KeyID]
		it.ChannelName = channels[r.ChannelID]
		if ref, ok := apps[r.KeyID]; ok {
			it.AppID, it.AppName = ref.ID, ref.Name
		}
		it.ModelIconURL = iconref.URL(base, icons.Model(r.Model))
		it.ChannelIconURL = iconref.URL(base, icons.Channel(r.ChannelID))
		items = append(items, it)
	}
	FillTaskPublicIDs(ctx, items)
	return items, total, nil
}

// FillTaskPublicIDs 批量补对外任务号（`task_` 串），原地修改。
//
// 这里曾经是**唯一**的补号点，但只服务 `List` —— 用户端调用记录
// （`/api/portal/usage`、`/v1/usage`）走 relay.usagePage 自己扫 usage 表，
// 于是那两处的 `task_id` 恒为空（omitempty 还会把键整个吞掉），
// 而同一个用户点进详情又能看到任务号：列表与详情不一致，且没有任何报错。
//
// 现在这个函数是两个列表的共同补号点：谁再写一条列表链路，调它一次即可；
// 不调的时候会在契约测试里以"列表缺 task_id"当场失败。
func FillTaskPublicIDs(ctx context.Context, items []Item) {
	ids := make([]uint64, 0, len(items))
	for i := range items {
		if items[i].TaskID != 0 {
			ids = append(ids, items[i].TaskID)
		}
	}
	if len(ids) == 0 {
		return
	}
	m := taskPublicIDs(ctx, ids)
	for i := range items {
		if items[i].TaskID == 0 {
			continue
		}
		items[i].TaskPublicID = m[items[i].TaskID]
	}
}

// Export 返回当前筛选下的导出行（上限 limit，按时间倒序）。
func Export(ctx context.Context, f Filter, limit int, base string) ([]Item, error) {
	items, _, err := List(ctx, f, 1, limit, base)
	return items, err
}
