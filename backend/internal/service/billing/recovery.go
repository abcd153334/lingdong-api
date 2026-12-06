package billing

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/textx"
)

// BindTask 把已存在的 usages 行绑定到异步任务（提交成功后调用）。
//
// 为什么要单独一步而不是在 Freeze 时传：任务行是在 Freeze **之后**才创建的主键。
func (s *Service) BindTask(ctx context.Context, usageID, taskID uint64) error {
	if usageID == 0 || taskID == 0 {
		return nil
	}
	return s.db.WithContext(ctx).Model(&model.Usage{}).Where("id = ?", usageID).
		Updates(map[string]any{"task_id": taskID, "call_kind": CallKindAsync}).Error
}

// ReclaimSettle 回收卡在 pending 的会话（结算失败/进程崩溃/客户端断流后未落账）。
//
// 口径（资金正确性关键）：
//   - 按次：预扣额 F 即精确金额（Estimate==Charge），C=F；
//   - 按规格：用 usages 行上的归一列重算，再按实际交付张数下调（只降不升）；
//   - 按量：按估算 token 计费，且 C 不得超过 F（无上游证据时不制造新欠费）。
//
// 资金动作：终态 settled、charge=C、anomaly 追加 reclaimed；退还差额 F−C（一条 release 流水），
// 等式 余额 + (F−C) = 原余额 − C；KEY 已用额同步回退 F−C。
// ReclaimSettle 按估算用量回收结算（上限=冻结额，只少收不多收）。
//
// extraAnomaly 是回收**原因**的标记（孤账 / 成功后补结），与固定的 reclaimed、
// completion_unmeasured 一起落库：只写 reclaimed 的话，事后无法区分
// 「任务成功但结算失败」和「任务行都不见了」——这两种处置完全不同。
//
// actualImageN 是**实际成功落地的产物数**（tasks.artifact_count），只用来**下调**
// 计费数量。类型是有符号的，因为它同时承载「事实」与「没有事实」：
//   - `>= 0`：确实交付了这么多（0 = 确定零交付 → per_clip 免单、per_image 保持意图）；
//   - `< 0`（约定传 -1）：回收期拿不到交付证据（孤儿单 / 清单缺失）→ 保持意图，
//     按冻结额入账，与改造前逐字一致。这是回滚开关。
//
// 曾经用 0 表示「未知」，与 per_clip 的「0 条 = 免单」直接冲突：同一个 0 在
// 结算路径免单、在回收路径按 max_n 收费，用户可举证。
func (s *Service) ReclaimSettle(ctx context.Context, usageID uint64, extraAnomaly string, actualImageN int64) (int64, error) {
	ctx, cancel := dbCtx(ctx)
	defer cancel()
	var charge int64
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var usage model.Usage
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&usage, usageID).Error; err != nil {
			return err
		}
		if usage.Status != model.UsageStatusPending {
			return ErrSessionClosed
		}
		frozen, ferr := s.frozenOf(tx, usageID)
		if ferr != nil {
			// 事务回滚 → usage 保持 pending → 下一轮回收重试。
			// 绝不允许折成 0 继续算：那会把整单当免费，且不留任何异常标记。
			return ferr
		}
		// 公式失败一律按冻结额入账（见 amountOf 的注释），绝不 return err ——
		// 否则这条 usage 永远 pending，回收 worker 每 5 分钟重试同一个必败运算。
		calcUsage := usageOfRow(&usage)
		// 条数口径与结算同源（唯一实现见 BillableCount）。入参是一个**有符号**的事实：
		//   >=0 = 确实交付了这么多；<0 = 拿不到交付证据（孤儿单/清单缺失）。
		// 为什么不能沿用「0 = 未知」：per_clip 的既定语义是「0 条 = 免单」，
		// 同一个 0 若还表示未知，回收路径就会在「上游明确没给音频」时按 max_n 收 2 条。
		var preSnap Snapshot
		_ = json.Unmarshal(usage.PricingSnapshot, &preSnap)
		calcUsage.ImageN = BillableCount(preSnap.SpecPrice, calcUsage.ImageN, actualImageN, actualImageN >= 0)
		// allowZero 只在「0 是事实」时开：per_clip 确定零交付必须真的免单，
		// 而不是被当成脏行回落到冻结额（那是同一个 0 承载两种含义的老问题）。
		snap, calcCharge, calcUncapped, calcFlags := amountOf(usage.PricingSnapshot, calcUsage, frozen, "reclaim", true, actualImageN == 0)
		charge = calcCharge
		uncapped := calcUncapped

		var u model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, usage.UserID).Error; err != nil {
			return err
		}

		anomaly := appendFlag(usage.Anomaly, model.AnomalyReclaimed, model.AnomalyCompletionUnmeasured)
		if extraAnomaly != "" {
			anomaly = appendFlag(anomaly, extraAnomaly)
		}
		for _, f := range calcFlags {
			anomaly = prependFlags(anomaly, f)
		}
		// 漂移时以「用户实际被冻结的额度」为准，三条口径必须来自同一个数：
		// 余额退还 refund、users.frozen 减 actualFrozen、KEY 增量 charge-actualFrozen。
		// 以前退款钳到 u.Frozen 而 frozen 列与 KEY 仍按名义值 ——
		// 差额既没退给用户也没落任何科目（钱蒸发），同时该 KEY 的限额被永久放宽。
		actualFrozen := frozen
		if actualFrozen > u.Frozen {
			frozenDriftWarn(usage.UserID, usage.KeyID, usageID, u.Frozen, frozen)
			anomaly = prependFlags(anomaly, model.AnomalyFrozenDrift)
			actualFrozen = u.Frozen
		}
		// 可收额同样不能超过实际冻结：否则回收会把用户没冻到的部分也扣走。
		if calcCharge > actualFrozen {
			calcCharge = actualFrozen
			charge = actualFrozen
			uncapped = actualFrozen
		}
		refund := actualFrozen - calcCharge
		newBalance := u.Balance + refund
		newFrozen := u.Frozen - actualFrozen
		if err := tx.Model(&model.User{}).Where("id = ?", usage.UserID).Updates(map[string]any{
			"balance": newBalance, "frozen": newFrozen,
			"used": u.Used + charge, "request_count": u.RequestCount + 1,
		}).Error; err != nil {
			return err
		}
		// KEY 已用额回到实际消费额：delta = charge − actualFrozen（与退款口径同一个数）。
		if err := keyUsageDelta(tx, usage.KeyID, charge-actualFrozen); err != nil {
			return err
		}

		source := "estimated"
		if snap.BillingMode != model.BillingModeTokens {
			source = "none"
		}
		// 回收场景的耗时是**下界**：会话卡在 pending 直到被回收任务捞起来，
		// 真实结束时刻不可知。落 now() 并打 reclaimed 标记，前端据此显示「≥ 10m」。
		reclaimAt := time.Now()
		startedAt := usage.CreatedAt
		if usage.StartedAt != nil {
			startedAt = *usage.StartedAt
		}
		// 只写 bill_*，**绝不写实测列**：prompt_tokens/completion_tokens 是上游实测口径，
		// stats 的 usage_daily 直接 SUM 它们。把估算值写进去会让当日 token 统计
		// 被放大一个数量级，而且 rollup 一旦跑过就不可逆。
		billPrompt := int64(0)
		if snap.BillingMode == model.BillingModeTokens {
			billPrompt = nonNeg(usage.EstPromptTokens)
		}
		if err := tx.Model(&model.Usage{}).Where("id = ?", usage.ID).Updates(map[string]any{
			"status": model.UsageStatusSettled, "charge": charge,
			"charge_before_cap":  uncapped,
			"bill_prompt_tokens": billPrompt, "bill_completion_tokens": int64(0),
			"usage_source": source,
			"anomaly":      textx.TruncateRunes(anomaly, anomalyMaxLen),
			"error_msg":    textx.TruncateRunes("reclaimed: 会话未能正常结算，按估算补收并释放差额", 500),
			"finished_at":  reclaimAt,
			"latency_ms":   spanMs(startedAt, reclaimAt),
		}).Error; err != nil {
			return err
		}
		if refund != 0 {
			return tx.Create(&model.Transaction{
				UserID: usage.UserID, Type: model.TxnRelease, Amount: refund,
				BalanceAfter: newBalance, FrozenAfter: newFrozen,
				RefType: model.RefTypeUsage, RefID: strconv.FormatUint(usage.ID, 10), Reason: "回收释放差额",
			}).Error
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return charge, nil
}

// frozenOf 从 freeze 流水读回冻结额（唯一真相源）。
//
// 只有「根本没有 freeze 流水」（免费模型 / 0 元冻结）才返回 (0, nil)；
// 其余错误**必须上抛**。折成 0 是最坏的安静失败：调用方会把整单当成免费，
// 既不出 anomaly（算的是 0 不是错误），也没有任何日志可追溯。
func (s *Service) frozenOf(tx *gorm.DB, usageID uint64) (int64, error) {
	var txn model.Transaction
	err := tx.Where("ref_type = ? AND ref_id = ? AND type = ?", model.RefTypeUsage,
		strconv.FormatUint(usageID, 10), model.TxnFreeze).Order("id ASC").First(&txn).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if txn.Amount >= 0 {
		return 0, nil
	}
	return -txn.Amount, nil
}

// LateSettle 对「已被释放的会话」补收：异步任务超时/取消后上游迟到成功，
// 冻结已退回给用户，但平台已真实消耗上游成本。这里按快照重算 charge 并补扣。
//
// 资金口径（保守、不制造新欠费）：
//   - charge 上限 = 原冻结额（从 freeze 流水读回）；
//   - charge 受余额下限约束，击穿时降到可扣额度（少收 + 告警）；
//   - charge == 0（免费模型或余额已耗尽）时只推进状态，不写流水。
//
// 幂等：仅 released 状态可补收；settled/rejected 一律 ErrSessionClosed。
//
// 四个边界的口径（每一个都对应一种「钱与状态不一致」的真实情形）：
//   - usages 行已归档 → ErrUsageGone，调用方**不扣款但照常交付产物**。
//     绝不能写「usage 不在就按冻结额硬扣」：那绕过 PricingSnapshot，
//     扣多少全凭一个已经不存在的历史数字，是凭空扣款。
//   - 用户软删 → 用 Unscoped 读出来**照常扣**。账要平，软删只是隐藏账号，
//     不是免除债务；不扣会让「删号」变成一条免费的逃单路径。
//   - 用户物理不存在 → ErrUserGone，不扣款、照常交付（钱已无处可记）。
//   - 流水唯一冲突（uq_transactions_usage_ref）→ ErrAlreadySettled。
//     说明另一次补收抢先完成，本次不再动账；当成普通错误处理会让调用方
//     每轮重试一个必败动作，直到复查窗口耗尽。
func (s *Service) LateSettle(ctx context.Context, usageID uint64, u Usage) (int64, error) {
	ctx, cancel := dbCtx(ctx)
	defer cancel()
	var charge int64
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var usage model.Usage
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&usage, usageID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUsageGone
			}
			return err
		}
		if usage.Status != model.UsageStatusReleased {
			return ErrSessionClosed
		}
		frozen, ferr := s.frozenOf(tx, usageID)
		if ferr != nil {
			// 与 ReclaimSettle 同口径：读不到冻结额就整笔回滚，让调用方下一轮重试。
			// 折成 0 会让「补收上限 = 0」→ 一分不扣但状态照常推进 → 上游成本白送。
			return ferr
		}
		// 公式失败按冻结额补收（此时冻结已退给用户，补收等于把预扣额重新扣回来），
		// 不 return err：迟到结算的调用方是任务收尾，报错只会让这笔钱永远不落账。
		var preSnap Snapshot
		_ = json.Unmarshal(usage.PricingSnapshot, &preSnap)
		// 迟到结算同样按交付档补收（标记已在主路径落过，这里不重复）。
		u, _ = UpgradeDeliveredTier(preSnap.SpecPrice, u, usage.UpstreamSpec)

		_, calcCharge, calcUncapped, calcFlags := amountOf(usage.PricingSnapshot, u, frozen, "late_settle", false, false)
		charge = calcCharge
		if charge > frozen {
			charge = frozen // 不制造超过原冻结额的新欠费
		}
		uncapped := calcUncapped

		var user model.User
		// Unscoped：软删的用户也要读到（账照平）。只有物理不存在才会 NotFound。
		if err := tx.Unscoped().Clauses(clause.Locking{Strength: "UPDATE"}).
			First(&user, usage.UserID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUserGone
			}
			return err
		}
		anomaly := appendFlag(usage.Anomaly, model.AnomalyLateSuccessCharged)
		if charge <= 0 {
			// 「已补收」这个标记在 charge=0 时是误导：账上确实一分钱没进来。
			// 补一个 free 标记，让对账能把「交付了但没收钱」单独筛出来。
			anomaly = appendFlag(anomaly, model.AnomalyLateSuccessFree)
		}
		if user.DeletedAt.Valid {
			// 用户已软删但账照平：这个标记是「删号逃单未遂」的唯一线索。
			anomaly = appendFlag(anomaly, model.AnomalyLateSuccessUserDeleted)
		}
		for _, f := range calcFlags {
			anomaly = prependFlags(anomaly, f)
		}
		newBalance := user.Balance - charge
		if limit := negativeLimit(); newBalance < -limit {
			allowed := user.Balance + limit
			if allowed < 0 {
				allowed = 0
			}
			if allowed < charge {
				charge = allowed
			}
			newBalance = user.Balance - charge
			anomaly = prependFlags(anomaly, model.AnomalyNegativeBalanceBlocked)
			logger.L().Warn("迟到结算会击穿余额下限，已按上限扣减",
				zap.Bool("late_settle_capped", true),
				zap.Uint64("usage_id", usageID),
				zap.Uint64("user_id", usage.UserID),
				zap.Int64("balance", user.Balance),
				zap.Int64("limit", limit))
		}

		if err := tx.Model(&model.User{}).Where("id = ?", usage.UserID).
			Updates(map[string]any{"balance": newBalance, "used": user.Used + charge}).Error; err != nil {
			return err
		}
		// 补写 KEY 已用额：旧实现完全不动这一列，导致该 usage 在 KEY 上净额是 -frozen
		// （Release 退过头）→ used 变负 → 该 KEY 永久无法冻结。
		if err := keyUsageDelta(tx, usage.KeyID, charge); err != nil {
			return err
		}
		finishedAt := time.Now()
		startedAt := usage.CreatedAt
		if usage.StartedAt != nil {
			startedAt = *usage.StartedAt
		}
		if err := tx.Model(&model.Usage{}).Where("id = ?", usage.ID).Updates(map[string]any{
			"status": model.UsageStatusSettled, "charge": charge, "charge_before_cap": uncapped,
			"prompt_tokens":      nonNeg(u.PromptTokens),
			"completion_tokens":  nonNeg(u.CompletionTokens),
			"bill_prompt_tokens": nonNeg(u.PromptTokens), "bill_completion_tokens": nonNeg(u.CompletionTokens),
			"anomaly":     textx.TruncateRunes(anomaly, anomalyMaxLen),
			"error_msg":   textx.TruncateRunes("late_success: 会话已释放后上游迟到成功，按快照补收", 500),
			"finished_at": finishedAt,
			"latency_ms":  spanMs(startedAt, finishedAt),
		}).Error; err != nil {
			return err
		}
		if charge > 0 {
			return tx.Create(&model.Transaction{
				UserID: usage.UserID, Type: model.TxnSettle, Amount: -charge,
				BalanceAfter: newBalance, FrozenAfter: user.Frozen,
				RefType: model.RefTypeUsage, RefID: strconv.FormatUint(usage.ID, 10), Reason: "迟到成功补收",
			}).Error
		}
		return nil
	})
	if err != nil {
		// 唯一流水已存在：另一次补收抢先完成（并发 / 重试 / 上一轮已成功但状态没读到）。
		// 折成哨兵错误而不是原样返回：调用方要能区分「我该重试」与「这件事已经有人做完了」。
		if pgerr.IsUnique(err) {
			return 0, ErrAlreadySettled
		}
		return 0, err
	}
	return charge, nil
}
