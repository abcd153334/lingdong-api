package relay

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/gateway"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/keyscope"
	"lingdong-api/internal/pkg/money"
	"lingdong-api/internal/pkg/pagination"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/siteurl"
	"lingdong-api/internal/pkg/sorting"
	"lingdong-api/internal/service/authcfg"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/logs"
	"lingdong-api/internal/service/pricing"
	"lingdong-api/internal/service/taskview"
)

// Account 处理 GET /v1/account：回显用户余额与当前 KEY 元信息（§4.3.9）。
func Account(c *gin.Context) {
	k := apiKeyOf(c)
	u := userOf(c)
	if k == nil || u == nil {
		gateway.FailDef(c, errs.InvalidAPIKey)
		return
	}
	// 顶层四个额度键也受 allow_user_quota_query 约束。
	//
	// 原先只有 user 子对象受控，顶层 balance/frozen/used 恒下发 —— 关掉开关的
	// 那把 KEY 照样能在这里读到余额，开关等于不存在（同一把 KEY 还能从
	// /dashboard/billing/subscription 拿到换算成美元的同一个数）。
	// key 子对象保留：它是"这把钥匙自己的用量"，不是账户余额。
	data := gin.H{
		"group": effectiveGroup(k, u),
		"key": gin.H{
			"id": k.ID, "name": k.Name, "key_prefix": k.KeyPrefix,
			"amount_limit": k.AmountLimit, "used": k.Used,
			"status": k.Status, "expired_at": k.ExpiredAt, "group": k.Group,
			"rpm_limit": k.RPMLimit, "concurrency_limit": k.ConcurrencyLimit,
		},
	}
	if k.AllowUserQuotaQuery {
		data["balance"] = u.Balance
		data["frozen"] = u.Frozen
		data["used"] = u.Used
		data["request_count"] = u.RequestCount
		data["user"] = gin.H{
			"username": u.Username, "balance": u.Balance, "used": u.Used,
			"request_count": u.RequestCount, "group": u.Group,
			// 回显**生效值**（用户级 > 0 优先，否则全局）。不能直接吐存储列：
			// 列的 0 表示「未单独设置」，原样下发会让调用方以为上限是 0。
			"balance_limit": conf.BalanceLimitFor(u.BalanceLimit),
		}
	}
	response.OK(c, data)
}

// usageFilter 是调用记录筛选条件的唯一实现（门户列表 / 门户导出 / /v1/usage 共用）。
type usageFilter struct {
	Start, End       time.Time
	KeyID            uint64
	Modality, Status string
	Model            string
}

// usageDefaultWindow 给「两端都没传时间」的查询补一个默认窗口。
//
// 为什么必须有：`/api/user/usage` 每次请求都要跑一次 `GROUP BY modality`
// 的全历史聚合（门户首屏默认也不传时间），老账号的一次刷新就是对全表扫一遍。
// 30 天足够覆盖"看最近消费"，要更早的数据显式传 start/end 即可。
//
// 只作用于 strict=true 的门户/用户面；`/v1/usage` 兼容端点不动
// （OpenAI 生态客户端不认这个隐式限制）。
func usageDefaultWindow(f usageFilter) usageFilter {
	if !f.Start.IsZero() || !f.End.IsZero() {
		return f
	}
	days := authcfg.UsageDefaultWindowDays()
	if days <= 0 {
		return f
	}
	f.Start = time.Now().AddDate(0, 0, -days)
	return f
}

// parseUsageFilter 解析 start/end(RFC3339)/modality/status/model/key_id。
// strict=true（门户）：日期不可解析或区间颠倒一律失败，禁止静默丢弃筛选条件；
// strict=false（/v1/usage 兼容端点）：非法日期按「未传」处理，保持既有宽松行为。
func parseUsageFilter(c *gin.Context, strict bool) (usageFilter, bool) {
	var f usageFilter
	parseAt := func(key string, dst *time.Time) bool {
		raw := strings.TrimSpace(c.Query(key))
		if raw == "" {
			return true
		}
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return !strict
		}
		*dst = t
		return true
	}
	if !parseAt("start", &f.Start) || !parseAt("end", &f.End) {
		return f, false
	}
	if !f.Start.IsZero() && !f.End.IsZero() && f.End.Before(f.Start) {
		return f, false
	}
	f.Modality, f.Status, f.Model = c.Query("modality"), c.Query("status"), c.Query("model")
	if raw := strings.TrimSpace(c.Query("key_id")); raw != "" {
		kid, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			// 与日期分支同一条规则：strict（门户）下非法筛选值一律失败。
			// 静默丢弃的表现是「筛了单个 KEY，返回全部 KEY 的本人记录」，
			// 用户会以为自己的账单少了/多了，而不是发现参数写错了。
			if strict {
				return f, false
			}
		} else {
			f.KeyID = kid
		}
	}
	return f, true
}

// apply 叠加筛选条件（列名对齐 usages 表；end 为闭区间上界）。
func (f usageFilter) apply(q *gorm.DB) *gorm.DB {
	if !f.Start.IsZero() {
		q = q.Where("created_at >= ?", f.Start)
	}
	if !f.End.IsZero() {
		q = q.Where("created_at <= ?", f.End)
	}
	if f.KeyID > 0 {
		q = q.Where("key_id = ?", f.KeyID)
	}
	if f.Modality != "" {
		q = q.Where("modality = ?", f.Modality)
	}
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.Model != "" {
		q = q.Where("model = ?", f.Model)
	}
	return q
}

// UsageQuery 处理 GET /v1/usage：按当前 KEY 查询调用记录（§4.3.9）。
func UsageQuery(c *gin.Context) {
	k := apiKeyOf(c)
	if k == nil {
		gateway.FailDef(c, errs.InvalidAPIKey)
		return
	}
	f, _ := parseUsageFilter(c, false)
	f.KeyID = 0 // 恒定按当前 KEY 作用域，忽略客户端传入的 key_id
	usageList(c, f.apply(db.DB.Model(&model.Usage{}).Where("key_id = ?", k.ID)))
}

// ModalityStat 是门户「类型分布」项：请求数 + 消耗额度。
type ModalityStat struct {
	Modality string `json:"modality"`
	Requests int64  `json:"requests"`
	Charge   int64  `json:"charge"`
}

// PortalUsage 处理 GET /api/portal/usage：门户（JWT）按本人维度查询调用记录。
// 支持 key_id 二次过滤（Usage 页按 KEY 筛选）并返回与明细同源同口径的类型分布。
func PortalUsage(c *gin.Context) {
	userID := c.GetUint64("user_id")
	if userID == 0 {
		response.FailDef(c, errs.Unauthorized)
		return
	}
	f, ok := parseUsageFilter(c, true)
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	f = usageDefaultWindow(f)
	// 托管密钥只能看自己这把 KEY 产生的调用记录。
	// 覆盖而不是"默认值"：查询参数里的 key_id 是给门户筛选用途，对托管密钥无效。
	if s, _ := keyscope.Of(c); s.Hosted {
		f.KeyID = s.KeyID
	}
	// sort 只在这条端点解析（/v1/usage 兼容端点不认它，见 usagePage 注释）。
	order, ok := sorting.Query(c, usageSortColumns)
	if !ok {
		return
	}
	pg, perr := pagination.Parse(c)
	if perr != nil {
		response.FailDefMsg(c, errs.InvalidParam, perr.Error())
		return
	}
	base := f.apply(db.DB.Model(&model.Usage{}).Where("user_id = ?", userID))
	items, total, page, size, err := usagePage(c, base, order, pg)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	dist, err := modalityDist(c.Request.Context(), f, userID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	currencyDist, err := currencyDist(c.Request.Context(), f, userID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{
		"total": total, "items": items, "page": page, "page_size": size,
		"modality_dist": dist,
		"currency_dist": currencyDist,
	})
}

// PortalUsageDetail 处理 GET /api/portal/usage/:id：本人单条调用记录详情。
//
// 门户版是 logs.PortalDetailView（白名单投影）：不含渠道/适配器/IP/上游单号/上游 usage
// 原文/计费快照/报文原文/上游媒体直链；保留扣费解释、耗时、产物入口与「输出文本」摘要。
// 报文原文只在管理台可见（/api/admin/logs/:id）。
// usageBelongsToKey 判断一条调用记录是否由指定 KEY 产生。
//
// 只用于托管密钥的详情/产物读取：存在性本身不返回给调用方（一律 404），
// 所以这里不需要区分"没有这条"与"不是你这条"。
func usageBelongsToKey(ctx context.Context, usageID, keyID uint64) bool {
	var n int64
	if err := db.DB.WithContext(ctx).Model(&model.Usage{}).
		Where("id = ? AND key_id = ?", usageID, keyID).Count(&n).Error; err != nil {
		return false
	}
	return n > 0
}

func PortalUsageDetail(c *gin.Context) {
	userID := c.GetUint64("user_id")
	if userID == 0 {
		response.FailDef(c, errs.Unauthorized)
		return
	}
	id, err := strconv.ParseUint(strings.TrimSpace(c.Param("id")), 10, 64)
	if err != nil || id == 0 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if s, _ := keyscope.Of(c); s.Hosted {
		if !usageBelongsToKey(c.Request.Context(), id, s.KeyID) {
			// 与「不存在」同码：托管密钥不该知道别的应用/平台直连下有没有这条记录。
			response.FailDef(c, errs.NotFound)
			return
		}
	}
	// 产物链接必须给**绝对地址**：调用方不在我们的 origin 上。
	// 前缀走 taskview.ContentBaseFor（与门户/应用/管理台同一判据），
	// origin 走 siteurl.Base。这里曾硬拼 taskview.PathGateway，而协议面的产物
	// 路径已改成 /artifacts 且只认 API KEY —— 门户页上那个链接必然 404。
	d, err := logs.DetailByIDForUser(c.Request.Context(), id, userID,
		siteurl.Base(c), siteurl.Base(c)+taskview.ContentBaseFor(c.FullPath()))
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if d == nil {
		// 不存在与"不是你的"统一 404：回 403 等于告诉对方这条 id 存在。
		response.FailDef(c, errs.NotFound)
		return
	}
	response.OK(c, logs.PortalDetail(d))
}

// modalityDist 按当前筛选条件在 usages 上实时聚合类型分布（与下方明细完全同源，
// 不做 usage_daily 二次口径，避免同一页面出现两套数字）。
func modalityDist(ctx context.Context, f usageFilter, userID uint64) ([]ModalityStat, error) {
	out := make([]ModalityStat, 0, 4)
	err := f.apply(db.DB.WithContext(ctx).Model(&model.Usage{}).Where("user_id = ?", userID)).
		Select("modality, COUNT(*) AS requests, COALESCE(SUM(charge), 0) AS charge").
		Group("modality").Order("charge DESC").Scan(&out).Error
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CurrencyStat 是「按币种聚合」项：请求数 + 已结算扣费 + 进行中冻结。
//
// 为什么必须按币种分组：`usages.charge` 是「微」的绝对金额，但币种按行快照；
// 把 USD 与 CNY 直接相加会得到一张错误账单。桌面的费用统计标签直接消费它。
type CurrencyStat struct {
	Currency string `json:"currency"`
	Requests int64  `json:"requests"`
	Charge   int64  `json:"charge"`
	Frozen   int64  `json:"frozen"`
}

// currencyDist 在 usages 上按当前筛选条件实时聚合币种分布（与详情/明细同源）。
//
// charge 只统计非 pending 行：pending 的金额还在冻结里，提前算进实收会让
// 「进行中」看起来已经扣过钱；frozen 只统计 pending 行。
func currencyDist(ctx context.Context, f usageFilter, userID uint64) ([]CurrencyStat, error) {
	out := make([]CurrencyStat, 0, 3)
	err := f.apply(db.DB.WithContext(ctx).Model(&model.Usage{}).Where("user_id = ?", userID)).
		Select("CASE WHEN currency = '' THEN 'CNY' ELSE currency END AS currency, " +
			"COUNT(*) AS requests, " +
			"COALESCE(SUM(CASE WHEN status = 'pending' THEN 0 ELSE charge END), 0) AS charge, " +
			"COALESCE(SUM(CASE WHEN status = 'pending' THEN frozen ELSE 0 END), 0) AS frozen").
		Group("CASE WHEN currency = '' THEN 'CNY' ELSE currency END").
		Order("currency ASC").
		Scan(&out).Error
	if err != nil {
		return nil, err
	}
	return out, nil
}

// portalUsageExportLimit 是门户导出单次最大行数（与后台日志导出一致量级）。
const portalUsageExportLimit = 10000

// PortalUsageExport 处理 GET /api/portal/usage/export：按当前筛选导出本人调用记录 CSV。
// 作用域恒为当前 JWT 用户，输出不含上游渠道等内部信息。
func PortalUsageExport(c *gin.Context) {
	userID := c.GetUint64("user_id")
	if userID == 0 {
		response.FailDef(c, errs.Unauthorized)
		return
	}
	f, ok := parseUsageFilter(c, true)
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	f = usageDefaultWindow(f)
	// 托管密钥只能看自己这把 KEY 产生的调用记录。
	// 覆盖而不是"默认值"：查询参数里的 key_id 是给门户筛选用途，对托管密钥无效。
	if s, _ := keyscope.Of(c); s.Hosted {
		f.KeyID = s.KeyID
	}
	var rows []model.Usage
	err := f.apply(db.DB.Model(&model.Usage{}).Where("user_id = ?", userID)).
		Order("id DESC").Limit(portalUsageExportLimit).Find(&rows).Error
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	body := usageCSV(rows, logs.KeyNames(c.Request.Context(), usageKeyIDs(rows)))
	name := "usage-" + time.Now().Format("20060102-150405") + ".csv"
	c.Header("Content-Disposition", "attachment; filename="+name)
	c.Data(http.StatusOK, "text/csv; charset=utf-8", append([]byte{0xEF, 0xBB, 0xBF}, []byte(body)...))
}

// usageKeyIDs 收集去重后的 KEY id（用于批量解析展示名）。
func usageKeyIDs(rows []model.Usage) []uint64 {
	seen := make(map[uint64]struct{}, len(rows))
	ids := make([]uint64, 0, len(rows))
	for _, r := range rows {
		if _, ok := seen[r.KeyID]; ok {
			continue
		}
		seen[r.KeyID] = struct{}{}
		ids = append(ids, r.KeyID)
	}
	return ids
}

// usageCSV 生成门户维度的调用记录 CSV。
//
// 金额列**逐行**带币种：同一份导出里可能同时含人民币与美元时期（切币种前后）的记录，
// 表头写死「美元」会把人民币金额标错 —— 用户拿 CSV 对账时会直接认为系统记错账。
func usageCSV(rows []model.Usage, keyNames map[uint64]string) string {
	var sb strings.Builder
	// 门户导出**不沿用管理台的 E5 表头**：E5 带「渠道」「成本USD」「IP」「上游请求ID」，
	// 那几列属于供应链与内部拓扑，不能给终端用户。这里给的是用户自查需要的全集：
	// 各 token 通道（解释金额）、三种耗时（自查"是我这边慢还是服务慢"）、请求号（报障用）。
	// 金额直接输出十进制（微 → 字符串在导出边界做，CSV 里不出现内部单位）。
	// 缓存写入两列必须单列出来：Anthropic 语义下 cache_write 的单价是普通输入的
	// 1.25–2 倍，合并进「缓存tok」会让用户拿 CSV 永远算不平金额。
	sb.WriteString("时间,模型,类型,密钥,状态,HTTP,输入tok,输出tok,缓存tok,缓存写5mtok,缓存写1htok," +
		"图片tok,音频入tok,音频出tok," +
		"金额,币种,总耗时ms,服务耗时ms,首字ms,请求ID,错误\n")
	for _, r := range rows {
		key := keyNames[r.KeyID]
		if key == "" {
			key = strconv.FormatUint(r.KeyID, 10)
		}
		// 币种回落规则与列表/详情一致：记录自带币种优先，否则取当前结算币种。
		cur := r.Currency
		if code, ok := conf.NormalizeCurrency(cur); ok {
			cur = code
		} else {
			cur = conf.SiteCurrency()
		}
		fmt.Fprintf(&sb, "%s,%s,%s,%s,%s,%d,%d,%d,%d,%d,%d,%d,%d,%d,%s,%s,%d,%d,%d,%s,%s\n",
			r.CreatedAt.Format("2006-01-02 15:04:05"), logs.Esc(r.Model), logs.Esc(r.Modality), logs.Esc(key),
			usageStatusText(r.Status, r.HTTPStatus), r.HTTPStatus,
			r.PromptTokens, r.CompletionTokens, r.CacheTokens,
			r.CacheWrite5mTokens, r.CacheWrite1hTokens,
			r.ImageTokens,
			r.AudioInputTokens, r.AudioOutputTokens,
			money.Format(r.Charge, 6), cur,
			r.LatencyMs, r.UpstreamMs, r.FirstTokenMs,
			logs.Esc(r.RequestID), logs.Esc(logs.PortalErrorSummary(r.Status, r.HTTPStatus, false)))
	}
	return sb.String()
}

// usageStatusText 把计费会话态转为门户状态文案（与 Usage 页状态标签一致）。
func usageStatusText(status string, httpStatus int) string {
	switch status {
	case "settled":
		return "已成功"
	case "pending":
		return "进行中"
	}
	if httpStatus > 0 {
		return fmt.Sprintf("失败(%d)", httpStatus)
	}
	return "失败"
}

// usageList 输出调用记录的统一分页响应（/v1/usage 兼容端点）。
func usageList(c *gin.Context, q *gorm.DB) {
	// 零值 Order = 不排序（`id DESC`）：/v1/usage 的契约在 internal/apidoc，
	// 没有 sort 参数，这里不能凭"函数顺手"多给一个能力。
	pg, perr := pagination.Parse(c)
	if perr != nil {
		response.FailDefMsg(c, errs.InvalidParam, perr.Error())
		return
	}
	items, total, page, size, err := usagePage(c, q, sorting.Order{}, pg)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{"total": total, "items": items, "page": page, "page_size": size})
}

// Handle 处理 /v1 下**没有注册**的路径：404 `Invalid URL (METHOD /path)`。
//
// 为什么不是 501：兼容协议把它答成 404，而 501 会让 SDK 认定「服务端不支持这个
// 能力」并放弃重试/降级；真实原因通常只是路径拼错（把别家的端点贴过来了）。
// 「地址存在但能力没开」走 gateway.FailDef(errs.NotImplemented)（例如灰度关闭的 /v1/messages），
// 状态 501 而不是 404 —— 地址没错、只是能力没开。
//
// NoRoute 不在 /v1 路由组里，ingress 中间件不会跑，所以这里按**请求路径**自行判定线格式：
// 否则 Claude 客户端会收到 OpenAI 形状，只显示"未知错误"。
func Handle(c *gin.Context) {
	if c != nil && c.Request != nil {
		gateway.SetFormat(c, apidoc.ProtocolOfRequestPath(c.Request.URL.Path))
	}
	gateway.NotFoundRoute(c)
}

// —— 以下为 S7（异步任务）复用的导出包装，内部实现与同步转发保持同一真相源 ——

// BuildSnapshot 由定价目录项构造 pricing_snapshot（Open 时冻结）。
func BuildSnapshot(item *pricing.ModelItem, discount int64) billing.Snapshot {
	return buildSnapshot(item, discount)
}

// FindModel 在定价目录中定位模型（未命中返回 nil）。
func FindModel(cat *pricing.Snapshot, id string) *pricing.ModelItem { return findModel(cat, id) }

// GroupRatioOf 返回调用分组倍率（未配置分组回落 1.0）。
func GroupDiscountOf(cat *pricing.Snapshot, group string) int64 { return groupDiscount(cat, group) }

// EffectiveGroup 返回调用分组：KEY 分组优先，未设置时用用户分组。
func EffectiveGroup(k *model.APIKey, u *model.User) string { return effectiveGroup(k, u) }

// APIKeyOf 取 TokenAuth 注入的 API KEY 记录（未鉴权返回 nil；异步任务控制器复用）。
func APIKeyOf(c *gin.Context) *model.APIKey { return apiKeyOf(c) }

// UserOf 取 TokenAuth 注入的用户记录（未鉴权返回 nil；异步任务控制器复用）。
func UserOf(c *gin.Context) *model.User { return userOf(c) }
