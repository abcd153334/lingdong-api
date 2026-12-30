package relay

import (
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/stats"
)

// projectUsageRowCap 是单次项目统计最多读取的行数。
//
// 与桌面项目统计的 2 万行上限一致：项目页是低频只读页面，宁可截断并置
// `truncated=true`，也不做全表扫描或无界内存加载。
const projectUsageRowCap = 20000

// projectUsageRow 是项目统计的窄列投影（不加载 usages 的报文/快照等大字段）。
type projectUsageRow struct {
	CreatedAt        time.Time `gorm:"column:created_at"`
	UserID           uint64    `gorm:"column:user_id"`
	ActorUserID      uint64    `gorm:"column:actor_user_id"`
	Status           string    `gorm:"column:status"`
	HTTPStatus       int       `gorm:"column:http_status"`
	Currency         string    `gorm:"column:currency"`
	Charge           int64     `gorm:"column:charge"`
	Frozen           int64     `gorm:"column:frozen"`
	PromptTokens     int64     `gorm:"column:prompt_tokens"`
	CompletionTokens int64     `gorm:"column:completion_tokens"`
	Modality         string    `gorm:"column:modality"`
	Model            string    `gorm:"column:model"`
	UsageSource      string    `gorm:"column:usage_source"`
	ErrorMsg         string    `gorm:"column:error_msg"`
	ImageN           int64     `gorm:"column:image_n"`
	AudioDuration    int64     `gorm:"column:audio_duration_secs"`
	AudioChars       int64     `gorm:"column:audio_chars"`
	VideoSeconds     int64     `gorm:"column:video_seconds"`
	RerankDocs       int64     `gorm:"column:rerank_docs"`
}

type projectUsageCurrencyTotal struct {
	Currency string `json:"currency"`
	Micros   int64  `json:"micros"`
	Calls    int64  `json:"calls"`
}

type projectUsageSourceSummary struct {
	Calls             int64                       `json:"calls"`
	SuccessCalls      int64                       `json:"successCalls"`
	PartialCalls      int64                       `json:"partialCalls"`
	FailedCalls       int64                       `json:"failedCalls"`
	CancelledCalls    int64                       `json:"cancelledCalls"`
	PendingCalls      int64                       `json:"pendingCalls"`
	MayBeChargedCalls int64                       `json:"mayBeChargedCalls"`
	UnpricedCalls     int64                       `json:"unpricedCalls"`
	TotalTokens       int64                       `json:"totalTokens"`
	Units             map[string]int64            `json:"units"`
	ByCurrency        []projectUsageCurrencyTotal `json:"byCurrency"`
}

type projectUsagePeriod struct {
	Calls int64                     `json:"calls"`
	Local projectUsageSourceSummary `json:"local"`
	Cloud projectUsageSourceSummary `json:"cloud"`
}

type projectUsageCapabilityRow struct {
	Source           string           `json:"source"`
	Type             string           `json:"type"`
	Currency         string           `json:"currency"`
	Calls            int64            `json:"calls"`
	CostMicros       int64            `json:"costMicros"`
	CostKind         string           `json:"costKind"`
	PromptTokens     int64            `json:"promptTokens"`
	CompletionTokens int64            `json:"completionTokens"`
	TotalTokens      int64            `json:"totalTokens"`
	Units            map[string]int64 `json:"units"`
	PendingCalls     int64            `json:"pendingCalls"`
	UnpricedCalls    int64            `json:"unpricedCalls"`
}

type projectUsageModelRow struct {
	Key           string           `json:"key"`
	Source        string           `json:"source"`
	ModelID       string           `json:"modelId"`
	ModelName     string           `json:"modelName"`
	VendorName    string           `json:"vendorName"`
	Type          string           `json:"type"`
	Currency      string           `json:"currency"`
	Calls         int64            `json:"calls"`
	CostMicros    int64            `json:"costMicros"`
	CostKind      string           `json:"costKind"`
	TotalTokens   int64            `json:"totalTokens"`
	Units         map[string]int64 `json:"units"`
	PendingCalls  int64            `json:"pendingCalls"`
	UnpricedCalls int64            `json:"unpricedCalls"`
}

type projectUsageAttributionRow struct {
	UserID     uint64 `json:"userId"`
	Calls      int64  `json:"calls"`
	CostMicros int64  `json:"costMicros"`
}

type projectUsageDayPoint struct {
	Day             string `json:"day"`
	LocalCalls      int64  `json:"localCalls"`
	CloudCalls      int64  `json:"cloudCalls"`
	LocalCostMicros int64  `json:"localCostMicros"`
	CloudCostMicros int64  `json:"cloudCostMicros"`
	Currency        string `json:"currency"`
}

type projectUsageStats struct {
	GeneratedAt       int64                        `json:"generatedAt"`
	ProjectID         string                       `json:"projectId"`
	SelectedRange     string                       `json:"selectedRange"`
	Available         bool                         `json:"available"`
	Hint              string                       `json:"hint,omitempty"`
	CloudAvailable    bool                         `json:"cloudAvailable"`
	CloudHint         string                       `json:"cloudHint,omitempty"`
	All               projectUsagePeriod           `json:"all"`
	Month             projectUsagePeriod           `json:"month"`
	Today             projectUsagePeriod           `json:"today"`
	Selected          projectUsagePeriod           `json:"selected"`
	ByCapability      []projectUsageCapabilityRow  `json:"byCapability"`
	ByModel           []projectUsageModelRow       `json:"byModel"`
	ByActor           []projectUsageAttributionRow `json:"byActor"`
	ByPayer           []projectUsageAttributionRow `json:"byPayer"`
	Trend             []projectUsageDayPoint       `json:"trend"`
	TrendDays         int                          `json:"trendDays"`
	UnattributedCalls int64                        `json:"unattributedCalls"`
	Truncated         bool                         `json:"truncated"`
}

type projectUsageWindow struct {
	start    time.Time
	end      time.Time
	hasStart bool
}

func (w projectUsageWindow) contains(t time.Time) bool {
	if w.hasStart && t.Before(w.start) {
		return false
	}
	return !t.After(w.end)
}

func emptyProjectUsageSource() projectUsageSourceSummary {
	return projectUsageSourceSummary{
		Units:      map[string]int64{},
		ByCurrency: []projectUsageCurrencyTotal{},
	}
}

// PortalProjectUsage 处理 GET /api/portal/projects/:pid/usage?range=all|month|30d|7d。
//
// 作用域是项目整体：必须是项目成员（project_members 为唯一权限真相，CapRead 口径）。
// 只读 usages，不引入第二张聚合表；Web 没有本地账本，local 分区恒为空。
func PortalProjectUsage(c *gin.Context) {
	userID := c.GetUint64("user_id")
	if userID == 0 {
		response.FailDef(c, errs.Unauthorized)
		return
	}
	pid := strings.TrimSpace(c.Param("pid"))
	if pid == "" || len(pid) > 26 {
		response.FailDef(c, errs.NotFound)
		return
	}
	rangeKey, ok := normalizeProjectUsageRange(c.Query("range"))
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}

	var member int64
	if err := db.DB.Model(&model.ProjectMember{}).
		Where("project_id = ? AND user_id = ?", pid, userID).Count(&member).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if member == 0 {
		response.FailDef(c, errs.NotFound)
		return
	}

	now := time.Now().In(stats.Location())
	var rows []projectUsageRow
	err := db.DB.Model(&model.Usage{}).
		Select("created_at, user_id, actor_user_id, status, http_status, currency, charge, frozen, "+
			"prompt_tokens, completion_tokens, modality, model, usage_source, error_msg, "+
			"image_n, audio_duration_secs, audio_chars, video_seconds, rerank_docs").
		Where("project_id = ? AND created_at <= ?", pid, now).
		Order("created_at DESC").
		Limit(projectUsageRowCap + 1).
		Find(&rows).Error
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	truncated := len(rows) > projectUsageRowCap
	if truncated {
		rows = rows[:projectUsageRowCap]
	}

	response.OK(c, buildProjectUsageStats(pid, rangeKey, now, rows, truncated))
}

func normalizeProjectUsageRange(raw string) (string, bool) {
	switch strings.TrimSpace(raw) {
	case "", "all":
		return "all", true
	case "month":
		return "month", true
	case "30d":
		return "30d", true
	case "7d":
		return "7d", true
	default:
		return "", false
	}
}

func buildProjectUsageStats(
	pid, rangeKey string,
	now time.Time,
	rows []projectUsageRow,
	truncated bool,
) projectUsageStats {
	allW, monthW, todayW, selectedW, trendStart := projectUsageWindows(rangeKey, now)
	_, trendEnd := stats.DayRange(now)

	allSum := emptyProjectUsageSource()
	monthSum := emptyProjectUsageSource()
	todaySum := emptyProjectUsageSource()
	selectedSum := emptyProjectUsageSource()

	capMap := make(map[string]*projectUsageCapabilityRow)
	modelMap := make(map[string]*projectUsageModelRow)
	actorMap := make(map[uint64]*projectUsageAttributionRow)
	payerMap := make(map[uint64]*projectUsageAttributionRow)
	byokInAll := false

	for _, row := range rows {
		byok := row.UsageSource == "byok"
		if byok && allW.contains(row.CreatedAt) {
			byokInAll = true
		}
		if allW.contains(row.CreatedAt) {
			foldProjectSource(&allSum, row)
			actualCost := int64(0)
			if projectUsageActual(row) {
				actualCost = row.Charge
			}
			actorID := row.ActorUserID
			if actorID == 0 {
				actorID = row.UserID
			}
			foldProjectAttribution(actorMap, actorID, actualCost)
			foldProjectAttribution(payerMap, row.UserID, actualCost)
		}
		if monthW.contains(row.CreatedAt) {
			foldProjectSource(&monthSum, row)
		}
		if todayW.contains(row.CreatedAt) {
			foldProjectSource(&todaySum, row)
		}
		if !selectedW.contains(row.CreatedAt) {
			continue
		}
		foldProjectSource(&selectedSum, row)

		kind := projectUsageType(row.Modality)
		currency := projectUsageCurrency(row.Currency)
		actual := projectUsageActual(row)
		costKind := "none"
		if actual {
			costKind = "actual"
		}
		// 聚合键区分平台计费与 BYOK：两者在共享契约里都归 cloud 桶，
		// 但费用语义不同，不能把「0 费云端模型」和「自定义模型」合成一行。
		bucket := "cloud"
		if byok {
			bucket = "byok"
		}

		capKey := bucket + "|" + kind + "|" + currency + "|" + costKind
		cap := capMap[capKey]
		if cap == nil {
			cap = &projectUsageCapabilityRow{
				Source: "cloud", Type: kind, Currency: currency, CostKind: costKind,
				Units: map[string]int64{},
			}
			capMap[capKey] = cap
		}
		cap.Calls++
		if actual {
			cap.CostMicros += row.Charge
		}
		cap.PromptTokens += row.PromptTokens
		cap.CompletionTokens += row.CompletionTokens
		cap.TotalTokens += row.PromptTokens + row.CompletionTokens
		addProjectUnits(cap.Units, row, kind)
		if row.Status == model.UsageStatusPending {
			cap.PendingCalls++
		}

		modelID := strings.TrimSpace(row.Model)
		if modelID == "" {
			modelID = "unknown"
		}
		modelKey := bucket + "|" + modelID + "|" + currency + "|" + costKind
		m := modelMap[modelKey]
		if m == nil {
			vendor := "云端"
			if byok {
				vendor = "自定义"
			}
			m = &projectUsageModelRow{
				Key: modelKey, Source: "cloud", ModelID: modelID, ModelName: modelID,
				VendorName: vendor, Type: kind, Currency: currency, CostKind: costKind,
				Units: map[string]int64{},
			}
			modelMap[modelKey] = m
		}
		m.Calls++
		if actual {
			m.CostMicros += row.Charge
		}
		m.TotalTokens += row.PromptTokens + row.CompletionTokens
		addProjectUnits(m.Units, row, kind)
		if row.Status == model.UsageStatusPending {
			m.PendingCalls++
		}
	}

	sortProjectCurrencies(allSum.ByCurrency)
	sortProjectCurrencies(monthSum.ByCurrency)
	sortProjectCurrencies(todaySum.ByCurrency)
	sortProjectCurrencies(selectedSum.ByCurrency)

	primaryCurrency := "CNY"
	if len(selectedSum.ByCurrency) > 0 {
		primaryCurrency = selectedSum.ByCurrency[0].Currency
	}

	dayKeys := projectUsageDayKeys(trendStart, trendEnd)
	byDay := make(map[string]*projectUsageDayPoint, len(dayKeys))
	for _, day := range dayKeys {
		byDay[day] = &projectUsageDayPoint{Day: day, Currency: primaryCurrency}
	}
	for _, row := range rows {
		if !selectedW.contains(row.CreatedAt) {
			continue
		}
		point := byDay[stats.DayKey(row.CreatedAt)]
		if point == nil {
			continue
		}
		point.CloudCalls++
		if projectUsageActual(row) && projectUsageCurrency(row.Currency) == primaryCurrency {
			point.CloudCostMicros += row.Charge
		}
	}
	trend := make([]projectUsageDayPoint, 0, len(dayKeys))
	for _, day := range dayKeys {
		trend = append(trend, *byDay[day])
	}

	view := projectUsageStats{
		GeneratedAt:       now.UnixMilli(),
		ProjectID:         pid,
		SelectedRange:     rangeKey,
		Available:         true,
		Hint:              "Web 端仅展示服务端调用记录（无本地账本）",
		CloudAvailable:    true,
		All:               projectUsagePeriodOf(allSum),
		Month:             projectUsagePeriodOf(monthSum),
		Today:             projectUsagePeriodOf(todaySum),
		Selected:          projectUsagePeriodOf(selectedSum),
		ByCapability:      sortProjectCapabilities(capMap),
		ByModel:           sortProjectModels(modelMap),
		ByActor:           sortProjectAttribution(actorMap),
		ByPayer:           sortProjectAttribution(payerMap),
		Trend:             trend,
		TrendDays:         len(trend),
		UnattributedCalls: 0,
		Truncated:         truncated,
	}
	if byokInAll {
		view.CloudHint = "含自定义模型调用（不产生平台费用，按未计价展示）"
	}
	return view
}

// projectUsageWindows 返回四个固定口径窗口与趋势起点。
//
// 时间窗口只复用 service/stats 的业务日实现；`all` 的趋势与桌面一致取最近 30 天。
func projectUsageWindows(
	rangeKey string,
	now time.Time,
) (all, month, today, selected projectUsageWindow, trendStart time.Time) {
	all = projectUsageWindow{end: now}
	monthStart, monthEnd := stats.MonthRange(now)
	month = projectUsageWindow{start: monthStart, end: monthEnd, hasStart: true}
	dayStart, dayEnd := stats.DayRange(now)
	today = projectUsageWindow{start: dayStart, end: dayEnd, hasStart: true}

	switch rangeKey {
	case "month":
		selected = month
		trendStart = monthStart
	case "30d":
		start, end := stats.TrendWindow(now, 30)
		selected = projectUsageWindow{start: start, end: end, hasStart: true}
		trendStart = start
	case "7d":
		start, end := stats.TrendWindow(now, 7)
		selected = projectUsageWindow{start: start, end: end, hasStart: true}
		trendStart = start
	default:
		selected = all
		trendStart, _ = stats.TrendWindow(now, 30)
	}
	return all, month, today, selected, trendStart
}

func projectUsagePeriodOf(cloud projectUsageSourceSummary) projectUsagePeriod {
	return projectUsagePeriod{
		Calls: cloud.Calls,
		Local: emptyProjectUsageSource(),
		Cloud: cloud,
	}
}

func foldProjectSource(s *projectUsageSourceSummary, row projectUsageRow) {
	s.Calls++
	switch row.Status {
	case model.UsageStatusPending:
		s.PendingCalls++
	case model.UsageStatusSettled:
		if strings.TrimSpace(row.ErrorMsg) != "" {
			s.PartialCalls++
		} else if row.HTTPStatus >= 200 && row.HTTPStatus < 300 {
			s.SuccessCalls++
		} else {
			s.FailedCalls++
		}
	default:
		if strings.Contains(row.ErrorMsg, "取消") {
			s.CancelledCalls++
		} else {
			s.FailedCalls++
		}
	}
	s.TotalTokens += row.PromptTokens + row.CompletionTokens
	addProjectUnits(s.Units, row, projectUsageType(row.Modality))
	if projectUsageActual(row) {
		addProjectCurrency(&s.ByCurrency, projectUsageCurrency(row.Currency), row.Charge)
	}
}

func projectUsageActual(row projectUsageRow) bool {
	return row.UsageSource != "byok" &&
		row.Status != model.UsageStatusPending &&
		row.Charge > 0
}

func projectUsageCurrency(raw string) string {
	if code, ok := conf.NormalizeCurrency(raw); ok {
		return code
	}
	return conf.SiteCurrency()
}

// projectUsageType 与前端 `cloudModalityToCallLogType` 保持同一映射。
func projectUsageType(modality string) string {
	switch modality {
	case "chat":
		return "llm"
	case "image":
		return "image"
	case "video":
		return "video"
	case "audio", "asr", "audioCaption":
		return "tts"
	case "music":
		return "music"
	default:
		return "other"
	}
}

func addProjectCurrency(list *[]projectUsageCurrencyTotal, currency string, micros int64) {
	if micros <= 0 {
		return
	}
	for i := range *list {
		if (*list)[i].Currency == currency {
			(*list)[i].Micros += micros
			(*list)[i].Calls++
			return
		}
	}
	*list = append(*list, projectUsageCurrencyTotal{Currency: currency, Micros: micros, Calls: 1})
}

func sortProjectCurrencies(list []projectUsageCurrencyTotal) {
	sort.Slice(list, func(i, j int) bool { return list[i].Micros > list[j].Micros })
}

func addProjectUnits(units map[string]int64, row projectUsageRow, kind string) {
	switch kind {
	case "image":
		n := row.ImageN
		if n <= 0 {
			n = 1
		}
		units["images"] += n
	case "video":
		if row.VideoSeconds > 0 {
			units["seconds"] += row.VideoSeconds
		} else {
			units["videos"]++
		}
	case "tts":
		if row.AudioDuration > 0 {
			units["seconds"] += row.AudioDuration
		} else if row.AudioChars > 0 {
			units["chars"] += row.AudioChars
		} else {
			units["assets"]++
		}
	case "music":
		units["tracks"]++
	default:
		if row.RerankDocs > 0 {
			units["documents"] += row.RerankDocs
		}
	}
}

func sortProjectCapabilities(src map[string]*projectUsageCapabilityRow) []projectUsageCapabilityRow {
	out := make([]projectUsageCapabilityRow, 0, len(src))
	for _, row := range src {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CostMicros != out[j].CostMicros {
			return out[i].CostMicros > out[j].CostMicros
		}
		return out[i].Calls > out[j].Calls
	})
	return out
}

func foldProjectAttribution(src map[uint64]*projectUsageAttributionRow, userID uint64, cost int64) {
	row := src[userID]
	if row == nil {
		row = &projectUsageAttributionRow{UserID: userID}
		src[userID] = row
	}
	row.Calls++
	row.CostMicros += cost
}

func sortProjectAttribution(src map[uint64]*projectUsageAttributionRow) []projectUsageAttributionRow {
	out := make([]projectUsageAttributionRow, 0, len(src))
	for _, row := range src {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CostMicros != out[j].CostMicros {
			return out[i].CostMicros > out[j].CostMicros
		}
		return out[i].Calls > out[j].Calls
	})
	return out
}

func sortProjectModels(src map[string]*projectUsageModelRow) []projectUsageModelRow {
	out := make([]projectUsageModelRow, 0, len(src))
	for _, row := range src {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CostMicros != out[j].CostMicros {
			return out[i].CostMicros > out[j].CostMicros
		}
		return out[i].Calls > out[j].Calls
	})
	return out
}

func projectUsageDayKeys(start, end time.Time) []string {
	cursor := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, start.Location())
	keys := make([]string, 0, 40)
	for i := 0; i < 40 && cursor.Before(end); i++ {
		keys = append(keys, stats.DayKey(cursor))
		cursor = cursor.AddDate(0, 0, 1)
	}
	return keys
}
