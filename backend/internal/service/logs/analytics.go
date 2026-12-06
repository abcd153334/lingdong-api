package logs

import (
	"context"
	"fmt"
	"strings"

	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/money"
)

// AnalyticsData 返回类型分布与错误排行（与筛选条件联动，不受分页影响）。
func AnalyticsData(ctx context.Context, f Filter) (*Analytics, error) {
	out := &Analytics{Kinds: []KindStat{}, Errors: []ErrorStat{}}

	// 类型分布：SQL 内派生事件类型（口径与 kindOf 一致）。
	// 分支顺序不能调整：rejected/429 必须先于通用的 released 判断，
	// 否则预检失败会被算成"客户端断开"（http_status 0 落进 upstream_error）。
	base, args := where(Filter{
		UserID: f.UserID, Model: f.Model, ChannelID: f.ChannelID, Modality: f.Modality,
		// 这里是**新字面量**而不是复用 f：只带统计口径需要的字段。
		// 每加一个筛选项都必须同步加进来，否则会出现「列表按应用筛了、图表还是全站」，
		// 数据自相矛盾且没有任何报错。
		Status: f.Status, From: f.From, To: f.To, CallKind: f.CallKind,
		AppID: f.AppID, AppScoped: f.AppScoped,
	})
	// 分支顺序与 kindOf 必须逐条一致（顺序即语义：429 要先于通用 rejected，
	// 额度不足要先于 401/403 的鉴权桶）。两处同源靠 insufficientCond 共用措辞，
	// 剩余顺序由 logs_test 的对拍用例守住。
	kindSQL := `SELECT CASE
		  WHEN status = 'settled' THEN 'consume'
		  WHEN status = 'pending' THEN 'pending'
		  WHEN status = 'rejected' AND http_status = 429 THEN 'rate_limited'
		  WHEN status = 'rejected' AND ` + insufficientCond + ` THEN 'insufficient_balance'
		  WHEN status = 'rejected' AND http_status IN (401, 403) THEN 'auth_error'
		  WHEN status = 'rejected' THEN 'invalid_request'
		  WHEN http_status = 499 THEN 'client_abort'
		  WHEN http_status >= 500 OR http_status = 0 THEN 'upstream_error'
		  ELSE 'error' END AS label, COUNT(*) AS value
	  FROM ` + table(f.Scope) + ` WHERE 1=1` + base + ` GROUP BY 1 ORDER BY value DESC`
	if err := db.DB.WithContext(ctx).Raw(kindSQL, args...).Scan(&out.Kinds).Error; err != nil {
		return nil, err
	}

	// 错误排行：仅失败行（4xx/5xx），label = 错误摘要
	errSQL := `SELECT COALESCE(NULLIF(LEFT(error_msg, 80), ''), 'HTTP ' || http_status::text) AS label,
	       COUNT(*) AS value
	  FROM ` + table(f.Scope) + ` WHERE 1=1` + base + ` AND http_status >= 400
	 GROUP BY 1 ORDER BY value DESC LIMIT 8`
	if err := db.DB.WithContext(ctx).Raw(errSQL, args...).Scan(&out.Errors).Error; err != nil {
		return nil, err
	}
	var sum int64
	for _, e := range out.Errors {
		sum += e.Value
	}
	if sum > 0 {
		for i := range out.Errors {
			out.Errors[i].Share = float64(out.Errors[i].Value) / float64(sum)
		}
	}
	return out, nil
}

// CSV 按冻结导出列契约（E5）生成 CSV 文本。
//
// 列数 25：原 23 列（时间…IP）+ 2026-11 追加的「应用ID/应用」。
// 追加只发生在**尾部**：按索引取列的旧对账脚本不受影响；插在中间就是静默错列。
//
// 金额列写成「十进制金额」而不是微：导出的文件是给人看、给脚本对账的，
// 微是内部单位，出现在对账表里只会让每一行都要再除一次 1e6。
func CSV(items []Item) string {
	var sb strings.Builder
	// 表头不带币种后缀，改由独立的「币种」列承载：
	// 一列金额在不同行可能是 ¥ 也可能是 $（多币种并存），
	// 表头写死 USD 等于让文件撒谎，对账脚本按表头取列会算错。
	sb.WriteString("时间,用户,密钥名,模型,模态,事件类型,状态,HTTP," +
		"输入tok,输出tok,缓存tok,图片tok,音频入tok,音频出tok," +
		"渠道,分组,耗时ms,费用,成本,币种,请求ID,上游请求ID,IP,应用ID,应用\n")
	for _, it := range items {
		// 币种逐行取，不取全局：一份导出里可能同时含人民币与美元时期的记录。
		cur := currencyOr(it.Currency)
		fmt.Fprintf(&sb, "%s,%s,%s,%s,%s,%s,%s,%d,%d,%d,%d,%d,%d,%d,%s,%s,%d,%s,%s,%s,%s,%s,%s,%d,%s\n",
			it.CreatedAt.Format("2006-01-02 15:04:05"),
			Esc(it.Username), Esc(it.KeyName), Esc(it.Model), Esc(it.Modality),
			Esc(it.Kind), Esc(statusText(it)), it.HTTPStatus,
			it.PromptTokens, it.CompletionTokens, it.CacheTokens, it.ImageTokens,
			it.AudioInputTokens, it.AudioOutputTokens,
			Esc(it.ChannelName), Esc(it.Group), it.LatencyMs,
			money.Format(it.Charge, 6), money.Format(it.Cost, 6), cur,
			Esc(it.RequestID), Esc(it.UpstreamRequestID), Esc(it.IP),
			it.AppID, Esc(appCell(it)))
	}
	return sb.String()
}

// appCell 返回应用列的文本：0 = 平台直连。
// 空白单元格在 Excel 里会被读成"这条数据缺字段"，而不是"这次调用没归属应用"。
func appCell(it Item) string {
	if it.AppID == 0 {
		return "平台直连"
	}
	return it.AppName
}

// Esc 做 CSV 转义：先按 RFC 4180 处理引号/逗号/换行，再对首字符为 = + - @ 或 Tab/CR 的单元格前置单引号，
// 防止表格软件把单元格当公式执行（CSV 公式注入防护，P2-11）。导出给其它导出面复用，避免重复实现。
func Esc(s string) string {
	if s != "" {
		switch s[0] {
		case '=', '+', '-', '@', '\t', '\r':
			s = "'" + s
		}
	}
	if strings.ContainsAny(s, ",\"\n\r") {
		return "\"" + strings.ReplaceAll(s, "\"", "\"\"") + "\""
	}
	return s
}

// statusText 返回状态列文案（派生类型中文）。
func statusText(it Item) string {
	switch it.Kind {
	case "consume":
		return "成功"
	case "client_abort":
		return "客户端断开"
	case "upstream_error":
		return "上游错误"
	case "pending":
		return "进行中"
	case "rate_limited":
		return "预检限流"
	case "auth_error":
		return "预检鉴权失败"
	case "insufficient_balance":
		return "余额不足"
	case "invalid_request":
		return "预检参数错误"
	default:
		if it.HTTPStatus > 0 {
			return fmt.Sprintf("失败(%d)", it.HTTPStatus)
		}
		return "失败"
	}
}
