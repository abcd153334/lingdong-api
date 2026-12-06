package billing

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/textx"
)

// 唯一索引冲突（transactions 的 usage 级部分唯一索引）判据见 pkg/pgerr。

// usageTerminal 判断 usage 是否已进入终态（用于重复结算的幂等判定）。
func (s *Service) usageTerminal(ctx context.Context, usageID uint64) bool {
	var status string
	if err := s.db.WithContext(ctx).Model(&model.Usage{}).
		Select("status").Where("id = ?", usageID).Scan(&status).Error; err != nil {
		return false
	}
	return status == model.UsageStatusSettled || status == model.UsageStatusReleased
}

// Release 释放（失败/取消/超时/路由空转）：冻结全额回退、charge=0、终态 released + release 流水。
func (s *Service) Release(ctx context.Context, sess *Session, in SettleInput) error {
	if sess == nil || sess.closed {
		return ErrSessionClosed
	}
	ctx, cancel := dbCtx(ctx)
	defer cancel()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var usage model.Usage
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&usage, sess.UsageID).Error; err != nil {
			return err
		}
		if usage.Status != model.UsageStatusPending {
			return ErrSessionClosed
		}

		var u model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, sess.UserID).Error; err != nil {
			return err
		}
		// 同 Settle：提交期写入的标记不能被释放动作清空（失败/取消时 in.Anomaly 常为空串）。
		anomaly := joinFlagsLocal([]string{usage.Anomaly, in.Anomaly})
		newBalance, newFrozen := u.Balance, u.Frozen
		refund := sess.Frozen
		if refund > 0 {
			// 漂移防护（修"凭空造钱"）：实际冻结不足以回补时，只按实际值回补，
			// 并把 usage.frozen 改写成实际值，让对账能收敛。
			if u.Frozen < refund {
				frozenDriftWarn(sess.UserID, sess.KeyID, usage.ID, u.Frozen, refund)
				anomaly = prependFlags(anomaly, model.AnomalyFrozenDrift)
				refund = u.Frozen
			}
			newBalance = u.Balance + refund
			newFrozen = u.Frozen - refund
			if err := tx.Model(&model.User{}).Where("id = ?", sess.UserID).
				Updates(map[string]any{"balance": newBalance, "frozen": newFrozen}).Error; err != nil {
				return err
			}
			// KEY 侧必须按**实际退款额**回退，不能按名义冻结额：
			// 漂移时退款已被钳到 u.Frozen，而 KEY 若按 sess.Frozen 多退，
			// 差额会让该 KEY 的 used 偏小 —— 限额被永久放宽，用户白拿额度。
			if err := keyUsageDelta(tx, sess.KeyID, -refund); err != nil {
				return err
			}
		}

		finishedAt := time.Now()
		startedAt := usage.CreatedAt
		if usage.StartedAt != nil {
			startedAt = *usage.StartedAt
		}
		updates := map[string]any{
			"status": model.UsageStatusReleased, "http_status": in.StatusCode,
			"channel_id": in.ChannelID, "adapter_id": in.AdapterID,
			"charge": 0, "cost": 0,
			"error_msg":    textx.TruncateRunes(in.ErrorMsg, 500),
			"usage_source": normalizeSource(in.UsageSource),
			"anomaly":      textx.TruncateRunes(anomaly, anomalyMaxLen),
			// 失败/取消的行同样是"有终态的实际调用"：没有耗时的话，
			// 排障时无法回答「这个 502 是秒回还是跑了 60 秒才超时」。
			"finished_at":    finishedAt,
			"latency_ms":     spanMs(startedAt, finishedAt),
			"upstream_ms":    nonNegInt(in.UpstreamMs),
			"first_token_ms": nonNegInt(in.FirstTokenMs),
			"attempts":       nonNegInt(in.Attempts),
			"frozen":         refund,
			// 释放必须**交还幂等键**：这次调用一分钱没扣（charge=0），
			// 用户修好参数后用同一个 Key 重试是合法的第二次尝试，不是重复提交。
			//
			// 不交还的后果是实测过的：带 Idempotency-Key 发一次 `size=99999x99999`
			// 被上游 400、全额退款，随后改对 size 用同一个键重试，得到 409
			// 「该键已用于上一次相同请求」—— 一个从未产生任何费用的失败请求，
			// 把客户端永久钉在"必须换键"上，而换键就会失去幂等保护。
			//
			// 键只在**真的收过钱**（settled）时占位：那种情况下重试确实会二次扣费，
			// 必须拦。部分交付（reclaim 结算）同理保留键。
			"idem_key":   "",
			"idem_scope": "",
		}
		// 失败行同样要记"哪把 key 失败了"：只记成功的那些等于排障时少一半线索。
		if id := strings.TrimSpace(in.ChannelKeyID); id != "" {
			updates["channel_key_id"] = id
		}
		if k := normalizeCallKind(in.CallKind); k != "" {
			updates["call_kind"] = k
		}
		if in.TaskID > 0 {
			updates["task_id"] = in.TaskID
		}
		// 释放路径同样要落上游单号：这是「上游已经出图、平台却没能交付」的唯一凭据。
		// 仅非空才写，避免把 pending 行上已有的单号误清空。
		if up := strings.TrimSpace(in.UpstreamRequestID); up != "" {
			updates["upstream_request_id"] = textx.TruncateRunes(up, 128)
		}
		if err := tx.Model(&model.Usage{}).Where("id = ?", usage.ID).Updates(updates).Error; err != nil {
			return err
		}

		if refund > 0 {
			return tx.Create(&model.Transaction{
				UserID: sess.UserID, Type: model.TxnRelease, Amount: refund,
				BalanceAfter: newBalance, FrozenAfter: newFrozen,
				RefType: model.RefTypeUsage, RefID: strconv.FormatUint(usage.ID, 10), Reason: "预扣释放",
			}).Error
		}
		return nil
	})
	if err != nil {
		if pgerr.IsUnique(err) && s.usageTerminal(ctx, sess.UsageID) {
			sess.closed = true
			return nil
		}
		return err
	}
	sess.closed = true
	return nil
}

// ReleaseByUsageID 是「按 usage_id 释放」的唯一出口。
//
// 语义约定（调用方不需要再写错误分支）：
//   - released=true          —— 本次真的退了一笔冻结；
//   - released=false, err=nil —— 这笔早已终态/行不存在（幂等，未动任何账）；
//   - err != nil             —— 只有 DB/事务错误。
//
// 为什么不让调用方用自己手里的 Session：Session 是内存对象，可能在调用前
// 已被别的路径（结算/回收/另一个 goroutine）关闭；而冻结额的正确来源是
// freeze 流水（Reopen → frozenOf），用它才能保证"退的是账上真实冻结的那笔"。
//
// 这同时把历史缺陷收敛掉：软删用户（Settle/Release 默认作用域查不到）在
// Reopen 之后仍然走同一条路径，不会再出现"永远 pending"。
func (s *Service) ReleaseByUsageID(ctx context.Context, usageID uint64, in SettleInput) (bool, error) {
	if usageID == 0 {
		return false, nil
	}
	sess, err := s.Reopen(ctx, usageID)
	if err != nil {
		if errors.Is(err, ErrSessionClosed) || errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	if err := s.Release(ctx, sess, in); err != nil {
		if errors.Is(err, ErrSessionClosed) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// ReleasePendingByTask 释放某个任务名下所有仍 pending 的计费会话（keepUsageID 除外）。
//
// 唯一调用方是 task.Retry：重试会新建一个会话并把 tasks.usage_id 指过去，
// 而旧会话如果因为"失败路径释放没跑成"仍是 pending，用户就被冻结了两份钱。
//
// 失败策略交给调用方：返回 err 时调用方必须中止重试（此时还没冻结，钱没动）。
// 已释放的保持已释放 —— 重试可重入。
func (s *Service) ReleasePendingByTask(ctx context.Context, taskID, keepUsageID uint64, in SettleInput) (int, error) {
	if taskID == 0 {
		return 0, nil
	}
	q := s.db.WithContext(ctx).Model(&model.Usage{}).
		Where("task_id = ? AND status = ?", taskID, model.UsageStatusPending)
	if keepUsageID > 0 {
		q = q.Where("id <> ?", keepUsageID)
	}
	var ids []uint64
	if err := q.Order("id").Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	released := 0
	for _, id := range ids {
		ok, err := s.ReleaseByUsageID(ctx, id, in)
		if err != nil {
			return released, err
		}
		if ok {
			released++
		}
	}
	return released, nil
}

// Reopen 按 usage_id 重建计费会话（异步任务：Worker 在任意时刻恢复结算/释放）。
//
// Session 是内存对象不可跨时间持有，故冻结额从 usages 关联的 freeze 流水读回（唯一真相源）。
// 行已终态返回 ErrSessionClosed —— 已结算/已释放的任务不再重复动账。
func (s *Service) Reopen(ctx context.Context, usageID uint64) (*Session, error) {
	if usageID == 0 {
		return nil, ErrSessionClosed
	}
	// 账务读不该被客户端取消带走：请求断开会留下「冻结了但读不到冻结额」的错觉。
	ctx, cancel := dbCtx(ctx)
	defer cancel()
	var usage model.Usage
	if err := s.db.WithContext(ctx).First(&usage, usageID).Error; err != nil {
		return nil, err
	}
	if usage.Status != model.UsageStatusPending {
		return nil, ErrSessionClosed
	}
	frozen, err := s.frozenOf(s.db.WithContext(ctx), usageID)
	if err != nil {
		return nil, err
	}
	return &Session{UsageID: usage.ID, UserID: usage.UserID, KeyID: usage.KeyID, Frozen: frozen}, nil
}

// UsageStateOf 查一次账务现状。行已归档（物理删除）→ ErrUsageGone。
//
// 为什么不能复用 Reopen：Reopen 只把「非 pending」折成 ErrSessionClosed，
// 调用方于是分不清「已释放（该补收）」「已结算（不该重复扣）」「行没了（不能扣）」。
// 迟到成功恰好需要把这三者区分开 —— 合成一个错误就会写成一刀切的错账。
func (s *Service) UsageStateOf(ctx context.Context, usageID uint64) (UsageState, error) {
	if usageID == 0 {
		return UsageState{}, ErrUsageGone
	}
	var usage model.Usage
	err := s.db.WithContext(ctx).
		Select("id", "status", "charge", "user_id", "key_id").
		First(&usage, usageID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return UsageState{}, ErrUsageGone
	}
	if err != nil {
		return UsageState{}, err
	}
	return UsageState{
		Status: usage.Status, Charge: usage.Charge,
		UserID: usage.UserID, KeyID: usage.KeyID,
	}, nil
}
