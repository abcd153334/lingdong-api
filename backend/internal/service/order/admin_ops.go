package order

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/service/affiliate"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/grouptier"
	"lingdong-api/internal/service/payment"
)

// ManualCredit 人工入账（need_manual 丢单兜底）：人工核实支付凭据后补入账，与状态变更同事务。
//
// 「资金事实优先于状态机」：先看到账流水，再决定要不要加钱。
// 同时入账必须套嵌套事务（SAVEPOINT）——PostgreSQL 里 23505 会把整个事务置为
// aborted，之后任何语句都报 25P02。旧实现正是在 unique 冲突后继续 Updates，
// 于是"幂等成功"这条分支从来没生效过（refund.go 的 reclaimAffiliate 是正确范式）。
func (s *Service) ManualCredit(ctx context.Context, orderID uint64, reason string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var o model.Order
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&o, orderID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.OrderNotFound
			}
			return err
		}
		if o.Status != model.OrderNeedManual {
			return errs.OrderNotPaid
		}

		credited, err := creditedAlready(tx, o.ID)
		if err != nil {
			return err
		}
		if !credited {
			err = tx.Transaction(func(ntx *gorm.DB) error {
				return billing.CreditTx(ntx, billing.CreditInput{
					UserID: o.UserID, Amount: o.Credited, Type: model.TxnRecharge,
					RefType: "order", RefID: strconv.FormatUint(o.ID, 10), Reason: reason,
					Cap: s.balanceLimitByID(ctx, tx, o.UserID),
				})
			})
			switch {
			case err == nil:
				credited = true
			case errors.Is(err, billing.ErrBalanceLimitExceeded):
				return errs.BalanceLimitExceeded
			case pgerr.IsUnique(err):
				// 并发回调抢先入账：回到存档点即可继续，事务仍然可用。
				credited = true
			default:
				return err
			}
		}

		// 返利按「前 N 笔」发放，与回调同序同口径：计费基数是实付（amount_cent）。
		// 同样走「尽力发放」：补单是为了把额度给到用户，不能被营销副作用拖住。
		affiliate.RewardBestEffort(tx, affiliate.RewardInput{
			InviteeID: o.UserID, OrderID: o.ID, AmountCent: o.AmountCent,
		})
		// 带状态条件：已 paid 的订单不能被重写 paid_at（行锁 + 条件双保险）。
		if err := tx.Model(&model.Order{}).Where("id = ? AND status = ?", o.ID, "need_manual").
			Updates(map[string]any{"status": "paid", "paid_at": time.Now()}).Error; err != nil {
			return err
		}
		// 人工补账把订单推进到 paid：与正常回调同一口径参与累计与自动升档。
		grouptier.ApplyBestEffortTx(tx, o.UserID)
		return nil
	})
}

// ExpirePending 关闭超时未支付订单，返回关单数量。
//
// 两条规则，缺一不可：
//  1. **没有查单能力**的协议（易支付/空协议/历史数据）：到期即关；
//     expire_at 为 NULL 的老订单用 created_at 兜底（否则手工插入的行会永远 pending）。
//  2. **有查单能力**的协议（虎皮椒/微信/支付宝）：不在这里直接关 —— 先让查单 worker
//     确认未付；只有超过补查窗口（30 分钟）才强制关，且**已有到账流水的绝不关**
//     （最后一道防线：宁可不关，不能关掉已付款的单）。
//
// 协议集合只有一个真相源 `payment.QueryProtocols()`：它与 worker 的领取 SQL 共用，
// 两处不一致就会出现「不查单却也不关单」（永久 pending）或「查单还没跑完就被关掉」。
func (s *Service) ExpirePending(ctx context.Context) (int64, error) {
	var total int64

	queried := payment.QueryProtocols()
	if len(queried) == 0 {
		// 空集合会让 `IN ()` 变成 SQL 语法错误：宁可本轮不动作，也不能每轮报错。
		return 0, nil
	}
	inList, inArgs := paymentInClause(queried)

	// 第一条：**非查单协议**到期即关。
	// `pay_protocol IS NULL` 必须显式处理：`NULL NOT IN (...)` 求值为 NULL，
	// 行不会被匹配 → 这些订单会永远停在 pending（改造前靠 IS DISTINCT FROM 规避）。
	// `NOT EXISTS` 到账守卫两条都必须有：函数头承诺的「已有到账流水的绝不关」
	// 曾经只写在第二条上，于是「回调入账成功但状态更新失败」的订单（正是
	// reconcile 报 pending_but_credited 的那一类）会被这里直接过期 ——
	// 用户侧表现为丢单：额度到账了，订单显示未支付。
	res := s.db.WithContext(ctx).Exec(fmt.Sprintf(`
		UPDATE orders SET status = 'expired', updated_at = now()
		WHERE status = 'pending' AND deleted_at IS NULL
		  AND (pay_protocol IS NULL OR pay_protocol NOT IN (%s))
		  AND ((expire_at IS NOT NULL AND expire_at < now())
		       OR (expire_at IS NULL AND created_at < now() - interval '%d minutes'))
		  AND NOT EXISTS (
		        SELECT 1 FROM transactions t
		        WHERE t.ref_type = 'order' AND t.ref_id = orders.id::text AND t.type = 'recharge')`,
		inList, int(pendingTTL.Minutes())), inArgs...)
	if res.Error != nil {
		return 0, res.Error
	}
	total += res.RowsAffected

	// 第二条：**查单协议**超过补查窗口后强关，且要求没有任何到账流水。
	res2 := s.db.WithContext(ctx).Exec(fmt.Sprintf(`
		UPDATE orders SET status = 'expired', updated_at = now()
		WHERE status = 'pending' AND deleted_at IS NULL AND pay_protocol IN (%s)
		  AND expire_at < now() - interval '%d minutes'
		  AND NOT EXISTS (
		        SELECT 1 FROM transactions t
		        WHERE t.ref_type = 'order' AND t.ref_id = orders.id::text AND t.type = 'recharge')`,
		inList, int(querySettleWindow.Minutes())), inArgs...)
	if res2.Error != nil {
		return total, res2.Error
	}
	total += res2.RowsAffected

	return total, nil
}
