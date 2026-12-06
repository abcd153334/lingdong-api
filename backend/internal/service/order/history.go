package order

import (
	"context"
	"strings"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/service/payment"
)

// List 返回订单分页（UserID=0 时不过滤用户，供管理台使用）。
func (s *Service) List(ctx context.Context, f ListFilter) ([]View, int64, error) {
	scope := func() *gorm.DB {
		q := s.db.WithContext(ctx).Model(&model.Order{})
		if f.UserID != 0 {
			q = q.Where("user_id = ?", f.UserID)
		}
		if f.AppScoped || f.AppID != 0 {
			q = q.Where("app_id = ?", f.AppID)
		}
		if f.Status != "" {
			q = q.Where("status = ?", f.Status)
		}
		if f.PayChannelID != "" {
			q = q.Where("pay_channel_id = ?", f.PayChannelID)
		} else if f.PayChannel != "" {
			q = q.Where("pay_channel = ?", f.PayChannel)
		}
		if f.ClientOrderNo != "" {
			q = q.Where("client_order_no = ?", f.ClientOrderNo)
		}
		return q
	}
	var total int64
	if err := scope().Count(&total).Error; err != nil {
		return nil, 0, err
	}
	orderBy := f.OrderBy
	if orderBy == "" {
		// 显式回落：`Order("")` 在 GORM 里会拼出空的 ORDER BY 片段，
		// 是语法错误而不是"不排序"。默认值必须在这里给出，不能指望调用方。
		orderBy = "id DESC"
	}
	var rows []model.Order
	if err := scope().Order(orderBy).Offset(f.Offset).Limit(f.Limit).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	items := make([]View, 0, len(rows))
	for i := range rows {
		items = append(items, toView(&rows[i]))
	}
	return items, total, nil
}

// Transactions 返回本人资金流水（type 为空不过滤）。
//
// orderBy 是已校验的 ORDER BY 片段（空 = 历史默认 `id DESC`）。
// 流水表的同值行很多（同一秒的多笔扣费），因此默认也带 id 次序键。
func (s *Service) Transactions(ctx context.Context, userID uint64, txType string, offset, limit int, orderBy string) ([]TransactionView, int64, error) {
	return s.TransactionsScoped(ctx, userID, 0, txType, offset, limit, orderBy)
}

// TransactionsScoped 是带应用作用域的流水查询（appID=0 表示整账号）。
//
// 为什么要作用域：托管密钥是"应用后端代表某个用户"，它只应看到自己这个应用下
// 产生的资金流水。不加过滤时，A 应用能读到用户在 B 应用与平台直连的全部充值/消费
// （金额、类型、时间、订单关联）—— 与 keyScopeOf 在文件/任务/用量上已经执行的口径
// 直接矛盾。
//
// 过滤方式不新增列：orders 自带 app_id；usage 类流水经 usages.key_id → api_keys.app_id
// 反查（这条链本来就是用量归因的唯一路径）。`adjust`/`affiliate` 等账户级流水
// 仍然可见 —— 它们不属于任何应用，隐藏反而会让应用对不上账。
func (s *Service) TransactionsScoped(ctx context.Context, userID, appID uint64, txType string, offset, limit int, orderBy string) ([]TransactionView, int64, error) {
	return s.transactionsScoped(ctx, userID, appID, txType, offset, limit, orderBy, false)
}

// WalletTransactions 是用户侧“充值/退款”视图：排除 usage 冻结/结算内部流水。
func (s *Service) WalletTransactions(ctx context.Context, userID, appID uint64, txType string, offset, limit int, orderBy string) ([]TransactionView, int64, error) {
	return s.transactionsScoped(ctx, userID, appID, txType, offset, limit, orderBy, true)
}

func (s *Service) transactionsScoped(ctx context.Context, userID, appID uint64, txType string, offset, limit int, orderBy string, excludeUsage bool) ([]TransactionView, int64, error) {
	q := s.db.WithContext(ctx).Model(&model.Transaction{}).Where("user_id = ?", userID)
	if txType != "" {
		q = q.Where("type = ?", txType)
	}
	if excludeUsage {
		q = q.Where("ref_type <> ?", model.RefTypeUsage)
	}
	if appID > 0 {
		q = q.Where(`(ref_type NOT IN ('order','usage')
			OR (ref_type = 'order' AND ref_id IN (SELECT id::text FROM orders WHERE app_id = ?))
			OR (ref_type = 'usage' AND ref_id IN (
			      SELECT u.id::text FROM usages u JOIN api_keys k ON k.id = u.key_id WHERE k.app_id = ?)))`,
			appID, appID)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	if orderBy == "" {
		orderBy = "id DESC"
	}
	var rows []model.Transaction
	if err := q.Order(orderBy).Offset(offset).Limit(limit).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	items := make([]TransactionView, 0, len(rows))
	for _, t := range rows {
		items = append(items, TransactionView{
			ID: t.ID, Type: t.Type, Amount: t.Amount,
			BalanceAfter: t.BalanceAfter, Reason: t.Reason, CreatedAt: t.CreatedAt,
		})
	}
	return items, total, nil
}

// ConsumeTransactions 是用户侧“消费”视图：一条 settled usage 一行，金额为最终 charge。
// 不能依赖 settle 流水：charge==frozen 时没有 settle 行，freeze 行才是最终余额快照。
func (s *Service) ConsumeTransactions(ctx context.Context, userID, appID uint64, offset, limit int) ([]TransactionView, int64, error) {
	q := s.db.WithContext(ctx).Model(&model.Usage{}).
		Where("user_id = ? AND status = ? AND charge > 0", userID, model.UsageStatusSettled)
	if appID > 0 {
		q = q.Where("key_id IN (SELECT id FROM api_keys WHERE app_id = ?)", appID)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	type row struct {
		ID           uint64
		Model        string
		Charge       int64
		BalanceAfter int64
		CreatedAt    time.Time
	}
	var rows []row
	if err := q.Select(`usages.id, usages.model, usages.charge,
		COALESCE((SELECT t.balance_after FROM transactions t
			WHERE t.ref_type = 'usage' AND t.ref_id = usages.id::text
			ORDER BY t.id DESC LIMIT 1), 0) AS balance_after,
		usages.created_at`).
		Order("usages.created_at DESC, usages.id DESC").
		Offset(offset).Limit(limit).Scan(&rows).Error; err != nil {
		return nil, 0, err
	}
	items := make([]TransactionView, 0, len(rows))
	for _, r := range rows {
		items = append(items, TransactionView{
			ID: r.ID, Type: "consume", Amount: -r.Charge,
			BalanceAfter: r.BalanceAfter, Reason: "消费", Model: r.Model, CreatedAt: r.CreatedAt,
		})
	}
	return items, total, nil
}

// paymentInClause 生成 `?,?,?` 与对应的参数（协议名来自枚举常量，不拼字面量）。
func paymentInClause(ps []payment.Protocol) (string, []any) {
	ph := make([]string, len(ps))
	args := make([]any, len(ps))
	for i, p := range ps {
		ph[i] = "?"
		args[i] = string(p)
	}
	return strings.Join(ph, ","), args
}

func toView(o *model.Order) View {
	tradeNo := ""
	if o.TradeNo != nil {
		tradeNo = *o.TradeNo
	}
	return View{
		ID: o.ID, UserID: o.UserID, AppID: o.AppID, OutTradeNo: o.OutTradeNo, TradeNo: tradeNo,
		AmountCent: o.AmountCent, Credited: o.Credited,
		Currency: currencyOf(o),
		Status:   o.Status, PayChannel: o.PayChannel,
		PayChannelID: o.PayChannelID, PayMethod: o.PayMethod,
		PayMethodLabel: payment.MethodLabel(o.PayMethod), PayProtocol: o.PayProtocol,
		Subject: o.Subject, PackageID: o.PackageID, PayError: o.PayError, ExpireAt: o.ExpireAt,
		CreatedAt: o.CreatedAt, PaidAt: o.PaidAt,
		RefundStatus: o.RefundStatus, RefundMode: o.RefundMode, RefundNo: o.RefundNo,
		RefundAmountCent: o.RefundAmountCent, RefundCredited: o.RefundCredited,
		RefundReason: o.RefundReason,
		RefundError:  o.RefundError, RefundAt: o.RefundAt, RefundDoneAt: o.RefundDoneAt,
	}
}

// currencyOf 返回订单币种；空串（改造前的老订单 / 未回填）回落 CNY。
//
// 回落 CNY 不是「随便挑个默认值」：改造前系统只有人民币收款通道
// （recharge_ratio=69444，四个网关全收人民币），所以订单的历史币种就是 CNY。
// 美元订单必须显式写入 currency，绝不允许依赖回落 —— 那会让 ¥72 与 $72 混淆。
func currencyOf(o *model.Order) string {
	if o == nil {
		return conf.CurrencyCNY
	}
	if c, ok := conf.NormalizeCurrency(o.Currency); ok {
		return c
	}
	return conf.CurrencyCNY
}
