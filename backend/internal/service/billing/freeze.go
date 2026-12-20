package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/textx"
	"lingdong-api/internal/service/apikey"
	"lingdong-api/internal/service/authevent"
)

// Freeze 两级原子预扣：扣用户余额 + 占 KEY 限额 + 建 usages pending 行 + 写 freeze 流水。
// 任一步不满足则整体回滚，session 未开启（不产生任何半态）。
//
// 入口守卫（修历史缺陷）：
//   - 负金额显式拒绝：旧实现只判 `Amount > 0`，负数会写进 frozen 并导致结算多扣、
//     释放跳过回退，负冻结永久留在账上。此前"不可达"只是因为 Estimate 恰好把负数
//     钳成了 0 —— 用另一个函数的巧合保护自己，属结构性缺陷。
//   - 超上限拒绝：预扣前就报错，不让一次异常请求冻结出天文数字。
//
// Freeze 预扣余额并建立计费会话（幂等入口）。
//
// 幂等是**冻结这一层**的职责，不是适配器或控制器的：重复键要在动钱之前就判掉，
// 否则"先冻再查"仍会多出一条冻结流水（逆序退回又是一次多余的对账噪声）。
func (s *Service) Freeze(ctx context.Context, in FreezeInput) (*Session, error) {
	if strings.TrimSpace(in.IdemKey) != "" {
		if id, ok := s.findIdemUsage(ctx, in); ok {
			return nil, &ErrIdemReplay{UsageID: id}
		}
	}
	sess, err := s.freezeOnce(ctx, in)
	if err != nil && strings.TrimSpace(in.IdemKey) != "" && pgerr.IsUnique(err) {
		// 并发同键：两个请求同时通过预查，唯一索引只放行一个。
		// 输的那个事务已整体回滚（钱没动），补一次查询把首次的记录号带回去。
		if id, ok := s.findIdemUsage(ctx, in); ok {
			return nil, &ErrIdemReplay{UsageID: id}
		}
	}
	return sess, err
}

// findIdemUsage 查这个幂等键是否已经建立过计费记录。
func (s *Service) findIdemUsage(ctx context.Context, in FreezeInput) (uint64, bool) {
	var row struct{ ID uint64 }
	err := s.db.WithContext(ctx).Model(&model.Usage{}).
		Select("id").
		Where("key_id = ? AND idem_scope = ? AND idem_key = ?", in.KeyID, in.IdemScope, strings.TrimSpace(in.IdemKey)).
		Limit(1).Scan(&row).Error
	if err != nil || row.ID == 0 {
		return 0, false
	}
	return row.ID, true
}

func (s *Service) freezeOnce(ctx context.Context, in FreezeInput) (*Session, error) {
	if in.UserID == 0 || in.KeyID == 0 {
		return nil, ErrInvalidAmount
	}
	if in.Amount < 0 {
		return nil, ErrInvalidAmount
	}
	if in.Amount > maxCharge() {
		return nil, ErrChargeOverLimit
	}
	snap, err := model.NewJSON(in.Snapshot)
	if err != nil {
		return nil, fmt.Errorf("billing: 快照序列化失败: %w", err)
	}
	sess := &Session{UserID: in.UserID, KeyID: in.KeyID, Frozen: in.Amount}
	var limitRaisedTo int64 // 事务内 raiseLimit 的提额结果；>0 = 本次发生了自动提额
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var u model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, in.UserID).Error; err != nil {
			return err
		}
		var k model.APIKey
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&k, in.KeyID).Error; err != nil {
			return err
		}

		// raiseLimit 是托管密钥顶额时的自动提额（唯一实现，仅 hosted）：
		// 把 amount_limit 上调到 max(need, floor)，硬顶 = max(用户当前余额, floor)
		// ——敞口不超过余额本身，与签发承诺一致；充值后下一请求自动恢复。
		// 自建 KEY 绝不自动提额（用户自己的限额自己改）。
		// 前置：k 行已 FOR UPDATE，同 KEY 并发天然串行，无需条件谓词。
		// 事件在事务提交后记（见函数尾部）：authevent 硬规则是"只在确定结果后入队"。
		raiseLimit := func(need int64) error {
			pol := apikey.HostedKeyPolicy()
			if !k.IsHosted() || !pol.AllowAutoRaise {
				return ErrInsufficientQuota
			}
			newLimit := max(need, pol.AmountLimitFloor)
			if newLimit > max(u.Balance, pol.AmountLimitFloor) {
				return ErrKeyLimitBalanceCap
			}
			if err := tx.Model(&model.APIKey{}).Where("id = ?", k.ID).
				Updates(map[string]any{"amount_limit": newLimit, "updated_at": time.Now()}).Error; err != nil {
				return err
			}
			k.AmountLimit = newLimit
			limitRaisedTo = newLimit
			return nil
		}
		if in.Amount > 0 {
			if u.Balance < in.Amount {
				return ErrInsufficientQuota
			}
			// 限额判定用加法而不是减法：旧写法 `limit - used < amount` 在 used 变负时
			// 会因 int64 溢出得到负数，判定恒真 —— 该 KEY 永久无法冻结。
			if k.AmountLimit > 0 && k.Used+in.Amount > k.AmountLimit {
				if err := raiseLimit(k.Used + in.Amount); err != nil {
					return err
				}
			}
		} else if k.AmountLimit > 0 && k.Used > k.AmountLimit {
			// 免费模型也要判一次：否则"0 元冻结"完全绕过 KEY 限额。
			// hosted 同样走自动提额（0 元请求被旧顶额卡死一样是断供）。
			if err := raiseLimit(k.Used); err != nil {
				return err
			}
		}

		newBalance, newFrozen := u.Balance, u.Frozen
		if in.Amount > 0 {
			newBalance = u.Balance - in.Amount
			newFrozen = u.Frozen + in.Amount
			if err := tx.Model(&model.User{}).Where("id = ?", in.UserID).
				Updates(map[string]any{"balance": newBalance, "frozen": newFrozen}).Error; err != nil {
				return err
			}
			if err := keyUsageDelta(tx, in.KeyID, in.Amount); err != nil {
				return err
			}
		}

		startedAt := in.StartedAt
		if startedAt.IsZero() {
			startedAt = time.Now()
		}
		usage := model.Usage{
			UserID: in.UserID, KeyID: in.KeyID, ProjectID: normalizeProjectID(in.ProjectID),
			ActorUserID: in.ActorUserID, CanvasOperationID: textx.TruncateRunes(strings.TrimSpace(in.CanvasOperationID), 64),
			Model: in.Model, Modality: in.Modality,
			Kind: "relay", Status: model.UsageStatusPending, Group: in.Group,
			IP: in.IP, RequestID: in.RequestID, IsStream: in.IsStream,
			PricingSnapshot: snap,
			// Currency 单独落一列（不从快照反解）：列表页要按行内币种展示金额，
			// 每行都去解一次 jsonb 会让分页查询多一次反序列化。
			Currency:        in.Snapshot.CurrencyValue(),
			EstPromptTokens: in.PromptEst, EstCompletionTokens: in.CompletionEst,
			StartedAt: &startedAt,
			Frozen:    in.Amount,
			CallKind:  normalizeCallKind(in.CallKind),
			// 计费维度在冻结期就落库：回收/补结没有第二份来源，见 FreezeInput.Estimate。
			ImageSpec:         textx.TruncateRunes(in.Estimate.ImageSpec, 32),
			ImageRatio:        textx.TruncateRunes(in.Estimate.ImageRatio, 16),
			ImageQuality:      textx.TruncateRunes(in.Estimate.ImageQuality, 16),
			ImageN:            in.Estimate.ImageN,
			ImageSpecSource:   textx.TruncateRunes(in.Estimate.ImageSpecSource, 16),
			AudioDurationSecs: in.Estimate.AudioDurationSecs,
			AudioChars:        in.Estimate.AudioChars,
			RerankDocs:        in.Estimate.RerankDocs,
			VideoResolution:   in.Estimate.VideoResolution,
			VideoSeconds:      in.Estimate.VideoSeconds,
			RefImages:         in.Estimate.RefImages,
			RefVideos:         in.Estimate.RefVideos,
			RefAudios:         in.Estimate.RefAudios,
			RefVideoSeconds:   in.Estimate.RefVideoSeconds,
			// 幂等键与记录同事务写入：唯一索引在这里拦下并发重复。
			IdemKey:   strings.TrimSpace(in.IdemKey),
			IdemScope: strings.TrimSpace(in.IdemScope),
		}
		if err := tx.Create(&usage).Error; err != nil {
			return err
		}
		sess.UsageID = usage.ID

		if in.Amount > 0 {
			return tx.Create(&model.Transaction{
				UserID: in.UserID, Type: model.TxnFreeze, Amount: -in.Amount,
				BalanceAfter: newBalance, FrozenAfter: newFrozen,
				RefType: model.RefTypeUsage, RefID: strconv.FormatUint(usage.ID, 10), Reason: "计费预扣",
			}).Error
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// 事务已提交，自动提额落地成功：留痕（authevent 异步队列，不阻塞热路径）。
	// 必须在提交后——事务回滚时记事件等于伪造一条没发生的提额。
	if limitRaisedTo > 0 {
		authevent.Record(ctx, authevent.Event{
			UID: in.UserID, Event: authevent.EventKeyLimitRaised, Result: authevent.ResultSuccess,
			Detail: map[string]any{"key_id": in.KeyID, "new_limit": limitRaisedTo, "user_id": in.UserID},
		})
	}
	return sess, nil
}

// amountOf 是结算金额的**唯一**取值点：算得出就用公式，算不出就按冻结额入账。
//
// 三条路径（Settle / LateSettle / ReclaimSettle）都从这里取金额，差别只有两处：
//   - 入参 u 的来源：正常结算用上游实测用量，回收只能用 usages 行上的估算列
//     （usageOfRow，再按实际交付张数下调）；
//   - capFrozen：回收为 true（只少收，不得制造超过冻结额的新欠费），
//     正常结算为 false（Settle 自己做两级降额：3×冻结额 / 余额下限）。
//
// 铁律：结算期不能因为「算不出金额」而返回 error。返回 error 的后果是三重的：
//  1. `usages` 停在 pending → 同步请求的冻结**永不归还**；
//  2. 异步任务卡到 deadline → 全额退款，但产物已经交付（白送 + 白付上游）；
//  3. 回收 worker 每 5 分钟重试同一个必败运算，日志被刷满而钱一分没动。
//
// 所以公式类错误（快照损坏 / 价目缺失 / 档位不匹配 / 金额溢出）在这里被**吞掉**，
// 换成「按预扣冻结额入账 + charge_calc_failed 标记」；只有 DB/事务错误才由调用方上抛。
//
// allowZero 用于区分「0 元是算不出」与「0 元是事实」：只有调用方能证明
// 「确实一条都没交付」（per_clip 的 known-zero）时才传 true。不传的话，
// 回收期的 0 会被当成脏行回落到冻结额 —— 那正是 per_clip 免单规则失效的第二层原因。
//
// 为什么按冻结额而不是按 0（退款）：冻结额是用户下单时已经看到并同意的金额，
// 也是平台唯一可信的数字；按 0 入账等于对一次真实消耗的上游调用完全免费。
// 多收/少收的差额靠 anomaly 标记 + 对账人工复核，而不是靠「卡住不落账」。
func amountOf(raw model.JSON, u Usage, frozen int64, scope string, capFrozen, allowZero bool) (snap Snapshot, charge, uncapped int64, flags []string) {
	if err := json.Unmarshal(raw, &snap); err != nil {
		logCalcFallback(scope, err, frozen)
		return Snapshot{}, frozen, frozen, []string{model.AnomalyChargeCalcFailed}
	}
	charged, err := ChargeDetailed(snap, u)
	// 回收期的 0 元默认视为「算不出」：pending 行没有实测列，算出 0 只可能是脏行
	// （档位/秒数缺失被当成 0），按 0 入账等于白送一次真实的上游调用。
	// 例外是调用方明确声明「0 是事实」（allowZero，per_clip 确定零交付）：
	// 这时 0 是合法的应收额，必须免单，而不是回落成冻结额。
	// 正常结算的 0 元本来就是合法结果（免费模型 / 真的没用 token），不能兜底。
	if err != nil || (capFrozen && !allowZero && charged.Amount <= 0) {
		logCalcFallback(scope, err, frozen)
		return snap, frozen, frozen, []string{model.AnomalyChargeCalcFailed}
	}
	if capFrozen && charged.Amount > frozen {
		// 只压金额，不压「本来该收多少」这个事实：charge_before_cap 仍记真实应收。
		return snap, frozen, charged.Uncapped, charged.Flags
	}
	return snap, charged.Amount, charged.Uncapped, charged.Flags
}

// logCalcFallback 记录「按冻结额兜底入账」——这是必须被人看见的资金事件，一律 ERROR。
func logCalcFallback(scope string, err error, frozen int64) {
	logger.L().Error("结算公式失败，已按预扣冻结额入账（需对账复核）",
		zap.Bool("charge_calc_failed", true),
		zap.String("scope", scope),
		zap.Int64("frozen", frozen),
		zap.Error(err))
	metrics.Inc(metrics.NameTaskSettleFailures, "stage", scope+"_fallback")
}
