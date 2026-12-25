package affiliate

import (
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/affcfg"
	"lingdong-api/internal/pkg/money"
)

// MissingRewardWhere 是「按当前生效规则应发返利、却一行返利都没有」的订单 SQL 判据，
// 供对账 checkAffiliate 与补发 BackfillMissing 共用（调用方须以 FROM orders o 为表别名）。
//
// 判据必须与 RewardTx 的跳过规则逐项对齐，否则会把「正常不发」误报成欠款缺口：
//   - 开关关闭 / 配置降级 / 比例与赠金双 0：本来就不发，ok=false，不存在应发缺口；
//   - 订单未软删、status=paid、未退款、amount_cent>0 且有 recharge 入账流水；
//   - 无任何返利行（与 RewardTx 的 dup 预查一致，不按 voided 过滤）；
//   - 被邀请人存在且未软删、绑定邀请人且非自邀请；
//   - 未作废返利订单数 < MaxRewards（前 N 笔上限）；
//   - 至少一侧金额能落行：RewardTx 用 money.MulDiv 四舍五入（远离零），
//     邀请人腿进位到 ≥1 微的条件是 2*base*rate >= MaxRate（用乘法比较不做除法，numeric 零舍入误差）；
//     被邀请人腿 inviteeAmt=min(InviteeAmount, base)，在 amount_cent>=1 时 base>=10000 微，
//     故 InviteeAmount>0 必有行。
//
// 注意：本函数只判定「订单当前是否属于应发未发缺口」；一切历史金额统计仍只读返利行快照。
func MissingRewardWhere(cfg Config) (where string, args []any, ok bool) {
	if cfg.Degraded || !cfg.Enabled || (cfg.InviterRate == 0 && cfg.InviteeAmount == 0) {
		return "", nil, false
	}
	where = `o.status = ?
		AND (o.refund_status IS NULL OR o.refund_status = '')
		AND o.deleted_at IS NULL
		AND o.amount_cent > 0
		AND EXISTS (SELECT 1 FROM transactions t
		             WHERE t.ref_type = 'order' AND t.ref_id = o.id::text AND t.type = ?)
		AND NOT EXISTS (SELECT 1 FROM affiliate_rewards r WHERE r.order_id = o.id)
		AND EXISTS (SELECT 1 FROM users u
		             WHERE u.id = o.user_id AND u.deleted_at IS NULL
		               AND u.inviter_id IS NOT NULL AND u.inviter_id <> o.user_id)
		AND (SELECT COUNT(DISTINCT r2.order_id) FROM affiliate_rewards r2
		      WHERE r2.invitee_id = o.user_id AND NOT r2.voided) < ?
		AND (o.amount_cent::numeric * ? * ? * 2 >= ? OR ?::bigint > 0)`
	args = []any{
		model.OrderPaid, model.TxnRecharge, cfg.MaxRewards,
		money.MicroPerCent, cfg.InviterRate, affcfg.MaxRate, cfg.InviteeAmount,
	}
	return where, args, true
}
