package channel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/pagination"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/channelhealth"
	"lingdong-api/internal/service/channellimit"
	"lingdong-api/internal/service/iconindex"
	"lingdong-api/internal/service/iconref"
	"lingdong-api/internal/service/pricing"
)

// Groups 返回计费分组名（来源 system_config.group_discount，与 vendor 正交）。
//
// 分组键集只有一个读取点：pricing.GroupNames()。这里若自己解析一遍 JSON，
// 两边对「什么算合法分组」的判定就会漂移（例如 pricing 丢弃 0 值键、这里不丢）。
// CountByAdapter 返回每个适配器被多少条渠道引用（适配器页与渠道下拉的唯一计数来源）。
//
// 后端算而不是前端从渠道列表里数：适配器页的「内置」分组必须与「我的」分组
// （数字来自 adapter_specs 的统计）用同一套口径，前端各数一遍迟早对不上。
func CountByAdapter() (map[string]int64, error) {
	var rows []struct {
		AdapterID string
		N         int64
	}
	err := db.DB.Model(&model.Channel{}).
		Select("adapter_id, COUNT(*) AS n").
		Group("adapter_id").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.AdapterID] = r.N
	}
	return out, nil
}

func Groups() []string {
	return pricing.GroupNames()
}

// ErrInvalidSort 排序字段不在白名单。
var ErrInvalidSort = errors.New("channel: 排序字段不支持")

// sortableColumns 是服务端排序白名单（值直接拼进 ORDER BY，故必须走白名单映射，
// 绝不能用请求里的字符串——那是 SQL 注入面）。
var sortableColumns = map[string]string{
	"id":         "id",
	"name":       "name",
	"priority":   "priority",
	"weight":     "weight",
	"status":     "status",
	"created_at": "created_at",
}

// List 返回渠道列表与匹配总数（keyword 命中 name/adapter_id；status>0 时按状态过滤）。
func List(q ListQuery, base string) ([]Item, int64, error) {
	// 每次调用都重新构建条件链：GORM 的 *gorm.DB 带 statement 状态，
	// 「先 Count 再 Find 复用同一个 db」在部分版本会带上上一次的 Select/Offset，
	// 计数与取数分叉是最难察觉的一类分页 bug。
	scope := func() *gorm.DB {
		qy := db.DB.Model(&model.Channel{})
		if kw := strings.TrimSpace(q.Keyword); kw != "" {
			qy = qy.Where("name ILIKE ? OR adapter_id ILIKE ?", "%"+kw+"%", "%"+kw+"%")
		}
		if q.Status > 0 {
			qy = qy.Where("status = ?", q.Status)
		}
		return qy
	}

	var total int64
	if q.Page > 0 {
		if err := scope().Count(&total).Error; err != nil {
			return nil, 0, err
		}
	}

	order, err := orderClause(q.Sort, q.Order)
	if err != nil {
		return nil, 0, err
	}

	rows := make([]model.Channel, 0)
	sel := scope().Order(order)
	if q.Page > 0 {
		size := q.Size
		if size <= 0 {
			size = 20
		}
		if size > maxPageSize {
			size = maxPageSize
		}
		sel = sel.Offset(pagination.OffsetOf(q.Page, size)).Limit(size)
	} else {
		sel = sel.Limit(allPageSize)
	}
	if err := sel.Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	if q.Page == 0 {
		total = int64(len(rows))
	}

	ids := make([]uint64, 0, len(rows))
	for i := range rows {
		ids = append(ids, rows[i].ID)
	}
	bounds := boundModelsByChannel(db.DB, ids, base)
	items := make([]Item, 0, len(rows))
	for i := range rows {
		items = append(items, toItem(&rows[i], bounds[rows[i].ID], base))
	}
	// P2-22：附带熔断滑窗（真实流量口径），让「为什么还没熔断 / 为什么已熔断」可解释。
	ctx := q.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	wins := channelhealth.WindowStats(ctx, ids)
	for i := range items {
		if w, ok := wins[items[i].ID]; ok {
			win := w
			items[i].Window = &win
		}
	}
	return items, total, nil
}

// orderClause 把请求里的排序字段/方向翻译成 ORDER BY 片段（白名单 + 兜底 id ASC）。
func orderClause(field, dir string) (string, error) {
	field = strings.TrimSpace(field)
	if field == "" {
		return "id ASC", nil
	}
	col, ok := sortableColumns[field]
	if !ok {
		return "", fmt.Errorf("%w：%s", ErrInvalidSort, field)
	}
	if strings.EqualFold(strings.TrimSpace(dir), "desc") {
		return col + " DESC", nil
	}
	return col + " ASC", nil
}

func get(id uint64) (*model.Channel, error) { return getTx(db.DB, id) }

// getTx 在指定连接/事务上取渠道（tx 变体共用）。
func getTx(gdb *gorm.DB, id uint64) (*model.Channel, error) {
	var c model.Channel
	if err := gdb.Where("id = ?", id).First(&c).Error; err != nil {
		return nil, ErrNotFound
	}
	return &c, nil
}

func toItem(c *model.Channel, bounds []BoundModel, base string) Item {
	if bounds == nil {
		bounds = []BoundModel{}
	}
	// 并发占用：单副本读本机信号量，多副本读 Redis 共享计数（真值）。
	// 多副本下上限不在计数键里，由配置补 —— 否则列表页会显示 "12 / 0"。
	inflight, inflightLimit := channellimit.Inflight(c.ID)
	if inflightLimit == 0 {
		inflightLimit = c.MaxConcurrency
	}
	return Item{
		ID:              c.ID,
		Name:            c.Name,
		Icon:            c.Icon,
		IconURL:         iconref.URL(base, c.Icon),
		AdapterID:       c.AdapterID,
		BaseURL:         c.BaseURL,
		Website:         c.Website,
		WebsiteURL:      effectiveWebsite(c),
		MultiKeyMode:    c.MultiKeyMode,
		Groups:          decodeStrings(c.Groups),
		Weight:          c.Weight,
		Priority:        c.Priority,
		RPMLimit:        c.RPMLimit,
		MaxConcurrency:  c.MaxConcurrency,
		Inflight:        inflight,
		InflightLimit:   inflightLimit,
		Status:          int(c.Status),
		AutoBan:         c.AutoBan,
		BalanceCNY:      c.BalanceCNY,
		KeyCount:        keyCount(c.Keys),
		KeyEnabledCount: func() int { _, n, _ := keyStats(c); return n }(),
		SwitchKeyRetry:  c.SwitchKeyRetry,
		Version:         c.Version,
		Health:          decodeHealth(c.Health),
		// 解析失败给零值：脏数据不该让列表页整页 500（运行期由 DeclErr fail-closed）。
		AdapterConfig: func() relay.AdapterConfig {
			decl, _ := relay.ParseAdapterConfig([]byte(c.AdapterConfig))
			return decl
		}(),
		// 私有配置原样回显（不含密钥）：脏数据回 null，避免前端拿到半截 JSON 崩掉。
		AdapterOptions: func() json.RawMessage {
			raw := bytes.TrimSpace([]byte(c.AdapterOptions))
			if len(raw) == 0 || string(raw) == "null" || !json.Valid(raw) {
				return nil
			}
			return json.RawMessage(raw)
		}(),
		BoundModels: bounds,
	}
}

// boundModelsByChannel 按渠道 ID 批量取**全部绑定**（含停用；只查当前页，避免全表聚合）。
//
// gdb 必须由调用方传入而不是内部用 db.DB：本函数被 UpdateTx/SetStatusTx 在**事务内**
// 调用，走全局连接会读到事务外的旧值（表现为"保存成功但响应里的绑定是上一版"），
// 也会让不依赖全局 db 的单测直接 nil panic。
//
// 为什么不再过滤 enabled：删除渠道的拦截判据是「任意绑定（含停用）」，
// 只给启用绑定会让前端算出「0 个模型」却删不掉（后端 409），
// 且左栏「N 个模型」与右栏列表（含停用）口径不一致。启用数是前端从 Enabled 数的。
func boundModelsByChannel(gdb *gorm.DB, channelIDs []uint64, base string) map[uint64][]BoundModel {
	var rows []struct {
		ChannelID     uint64
		ModelID       string
		UpstreamModel string
		Weight        int
		Enabled       bool
	}
	out := map[uint64][]BoundModel{}
	if len(channelIDs) == 0 {
		return out
	}
	err := gdb.Model(&model.ModelBinding{}).
		Select("model_bindings.channel_id, model_bindings.model_id, model_bindings.upstream_model, model_bindings.weight, model_bindings.enabled").
		Where("model_bindings.channel_id IN ?", channelIDs).
		Order("model_bindings.channel_id ASC, model_bindings.model_id ASC").
		Scan(&rows).Error
	if err != nil {
		return out
	}
	modelIDs := make([]string, 0, len(rows))
	for _, r := range rows {
		out[r.ChannelID] = append(out[r.ChannelID], BoundModel{
			Model: r.ModelID, Alias: r.UpstreamModel, Weight: r.Weight, Enabled: r.Enabled,
		})
		modelIDs = append(modelIDs, r.ModelID)
	}
	// 图标走 iconindex 而不是在 SQL 里 JOIN models+vendors：回落规则只在那里一份。
	// 手写 JOIN 也能出图，但"模型没自设图标时显示供应商图标"这条一旦在第二处实现，
	// 两边的 COALESCE 条件迟早不一致，表现是"模型表格有图、渠道绑定行是首字"。
	// 这里没有 ctx 可传（本函数与三处调用点的既有签名一致），一次小 IN 查询不受影响。
	icons := iconindex.Resolve(context.Background(), modelIDs, nil)
	for ch, list := range out {
		for i := range list {
			list[i].IconURL = iconref.URL(base, icons.Model(list[i].Model))
		}
		out[ch] = list
	}
	return out
}

func keyCount(raw model.JSON) int {
	if len(raw) == 0 {
		return 0
	}
	var tokens []string
	if err := json.Unmarshal(raw, &tokens); err != nil {
		return 0
	}
	return len(tokens)
}

func decodeHealth(raw model.JSON) Health {
	h := Health{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &h)
	}
	return h
}

func decodeStrings(raw model.JSON) []string {
	if len(raw) == 0 {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return []string{}
	}
	return out
}

func trimAll(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, strings.TrimSpace(s))
	}
	return out
}

func dropEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func indexOf(list []string, v string) int {
	for i, x := range list {
		if x == v {
			return i
		}
	}
	return -1
}
