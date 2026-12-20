package billing

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/pkg/money"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/textx"
)

// Settle 结算：按快照复核实际用量 → 计算 charge → 差额 UPDATE + usages 终态 + settle 流水。
// diff == 0 时不写差额流水。允许多扣至余额下限（默认 0，不透支）。
// MarkDelivery 在 Settle 前留下“上游已经交付”的证据。
//
// settle 事务失败时 upstream_request_id 会随事务回滚；回收任务只能看到
// pending + 空 upstream id，从而按“无证据孤儿”退款。这里用独立短事务先落
// 证据，只更新 pending 行，不改状态/不写流水，失败也不影响主流程。
func (s *Service) MarkDelivery(ctx context.Context, usageID uint64, upstreamID, source string, status int) error {
	if usageID == 0 || strings.TrimSpace(upstreamID) == "" {
		return nil
	}
	return s.db.WithContext(ctx).Model(&model.Usage{}).
		Where("id = ? AND status = ?", usageID, model.UsageStatusPending).
		Updates(map[string]any{
			"upstream_request_id": upstreamID,
			"usage_source":        normalizeSource(source),
			"http_status":         status,
		}).Error
}

func (s *Service) Settle(ctx context.Context, sess *Session, in SettleInput) (SettleResult, error) {
	if sess == nil || sess.closed {
		return SettleResult{}, ErrSessionClosed
	}
	// 账务写操作必须与请求生命周期解耦：客户端断开后请求 ctx 已取消，
	// 若直接用于事务会导致结算失败、冻结永久滞留。
	ctx, cancel := dbCtx(ctx)
	defer cancel()
	var negativeBalanceAfter, settledCharge, beforeCap int64
	var capReason, finalAnomaly string
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var usage model.Usage
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&usage, sess.UsageID).Error; err != nil {
			return err
		}
		if usage.Status != model.UsageStatusPending {
			return ErrSessionClosed
		}
		// 上游交付了更高的档 → 先按交付档抬计费（只升不降），再走统一计费。
		// 必须在 amountOf 之前：金额一旦算完，补收就变成了第二次扣款。
		var preSnap Snapshot
		_ = json.Unmarshal(usage.PricingSnapshot, &preSnap)
		var upFlag string
		in.Usage, upFlag = UpgradeDeliveredTier(preSnap.SpecPrice, in.Usage, in.UpstreamSpec)

		var snap Snapshot
		var calcCharge, uncapped int64
		var calcFlags []string
		if in.FixedCharge != nil {
			snap = preSnap
			calcCharge = *in.FixedCharge
			uncapped = calcCharge
		} else {
			snap, calcCharge, uncapped, calcFlags = amountOf(usage.PricingSnapshot, in.Usage, sess.Frozen, "settle", false, false)
		}
		charge := calcCharge
		// before_cap 记录**两级降额之前**的应收额：否则"冻结额 3 倍截顶"在账单里不可见。
		beforeCap = uncapped
		// **必须并上 usage.Anomaly**：提交期已经写进这一列（appendUsageAnomaly 的
		// weak_param_pricing_conflict / submit_orphaned 等），结算时整列覆盖会把它抹掉。
		// 以前只有 ReclaimSettle / LateSettle 这样做，Settle 与 Release 是覆盖写 ——
		// 于是"为什么这单按兜底口径收"在账单上再也查不到。
		anomaly := joinFlagsLocal(append(append([]string{usage.Anomaly}, in.Anomaly, upFlag), calcFlags...))

		// 第一道降额：上限 = max(3×冻结额, 配置允许的最坏金额)。
		//
		// 只按 3×冻结额会削掉合法金额：ASR 冻结期不知道时长（冻结 0），
		// 图片上游多出图也天然超过冻结额。ceiling 是「这一单按价目最多能收多少」，
		// 只在模型显式配置了 max_seconds / max_n 时才有值——没有配置就退回 3×冻结，
		// 绝不用引擎上限（3600 秒 / 128 张）给上游谎报开口子。
		ceiling, ceilingReason := ChargeCeiling(snap, in.Usage)
		if capped, reason, overflow := chargeCapFor(sess.Frozen, ceiling); charge > capped {
			charge = capped
			capReason = reason
			anomaly = prependFlags(anomaly, model.AnomalyChargeCapped)
			if overflow {
				anomaly = prependFlags(anomaly, model.AnomalyCapOverflow)
			}
			// 指标：截顶是「少收」的直接来源，只有 ERROR 日志时没人能回答
			// 「这个月因截顶少收了多少」。带上 cap_reason 与计费口径，
			// 让「为什么被截」一眼可判（冻结估算偏低 vs 上游谎报 vs 公式错）。
			metrics.Inc(metrics.NameUsageAnomaly, "kind", model.AnomalyChargeCapped)
			logger.L().Error("结算金额被截顶",
				zap.Bool("charge_capped", true),
				zap.Uint64("usage_id", usage.ID),
				zap.Uint64("user_id", sess.UserID),
				zap.Int64("frozen", sess.Frozen),
				zap.Int64("cap", capped),
				zap.String("cap_reason", reason),
				zap.Int64("ceiling", ceiling),
				zap.String("ceiling_reason", ceilingReason),
				zap.String("billing_mode", snap.BillingMode),
				zap.String("usage_source", in.UsageSource),
				zap.Int64("prompt_tokens", in.Usage.PromptTokens),
				zap.Int64("completion_tokens", in.Usage.CompletionTokens),
				zap.Int64("charge_before_cap", uncapped))
		}

		// 兜底入账必须可判：`charge == frozen` 且 cap_reason 为空时，账单上完全
		// 分不清「公式算不出、按冻结额兜底」与「本来就该收这么多」。
		if capReason == "" && model.HasAnomaly(anomaly, model.AnomalyChargeCalcFailed) {
			capReason = "calc_failed"
			metrics.Inc(metrics.NameUsageOverCharge, "reason", "calc_failed")
		}

		var u model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&u, sess.UserID).Error; err != nil {
			return err
		}

		// 第二道降额：余额下限（默认 0 = 不透支）。
		diff := charge - sess.Frozen
		newBalance := u.Balance - diff
		// 只在**加扣**（diff > 0）时降额。diff < 0 是退款，它只会把余额往上抬，
		// 永远不可能击穿下限；若不判断，用户在透支线下时（人工改库／调低 LD_NEGATIVE_LIMIT）
		// allowedDiff 会被钳成 0，charge 反而被抬回冻结额，退款被静默吞成全额扣费。
		if limit := negativeLimit(); diff > 0 && newBalance < -limit {
			allowedDiff := u.Balance + limit
			if allowedDiff < 0 {
				allowedDiff = 0
			}
			charge = sess.Frozen + allowedDiff
			if charge < 0 {
				charge = 0
			}
			diff = charge - sess.Frozen
			newBalance = u.Balance - diff
			anomaly = prependFlags(anomaly, model.AnomalyNegativeBalanceBlocked)
			// 两个降额原因都要留：只留 balance 会让人以为截顶没生效。
			if capReason == "" {
				capReason = "balance"
			} else {
				capReason += ",balance"
			}
			logger.L().Error("结算会击穿余额下限，已按上限扣减",
				zap.Bool("negative_balance_blocked", true),
				zap.Uint64("usage_id", usage.ID),
				zap.Uint64("user_id", sess.UserID),
				zap.Int64("balance", u.Balance),
				zap.Int64("limit", limit))
		}
		// 退款不得超出用户**实际**冻结额（与 Release 同一条规则，修"凭空造钱"）。
		//
		// 会话记的冻结额是权威值，它是"应该退多少"；`users.frozen` 是"实际冻了多少"。
		// 漂移时（人工改库/历史脏数据）只看前者就会把从没冻过的钱退给用户。
		// 这里必须同时反映到 newBalance 与 newFrozen 上，两条路径的账才对得上。
		if refundWant := sess.Frozen - charge; refundWant > u.Frozen {
			frozenDriftWarn(sess.UserID, sess.KeyID, usage.ID, u.Frozen, refundWant)
			anomaly = prependFlags(anomaly, model.AnomalyFrozenDrift)
			diff = charge - u.Frozen
			newBalance = u.Balance - diff
		}
		settledCharge = charge
		newFrozen := u.Frozen - sess.Frozen
		if newFrozen < 0 {
			// 账务漂移（人工改库/历史脏数据）：钳 0 保证不出现负冻结，但必须留痕。
			frozenDriftWarn(sess.UserID, sess.KeyID, usage.ID, u.Frozen, sess.Frozen)
			newFrozen = 0
			anomaly = prependFlags(anomaly, model.AnomalyFrozenDrift)
		}
		if newBalance < 0 {
			negativeBalanceAfter = newBalance
		}
		if err := tx.Model(&model.User{}).Where("id = ?", sess.UserID).Updates(map[string]any{
			"balance":       newBalance,
			"frozen":        newFrozen,
			"used":          u.Used + charge,
			"request_count": u.RequestCount + 1,
		}).Error; err != nil {
			return err
		}
		if err := keyUsageDelta(tx, sess.KeyID, diff); err != nil {
			return err
		}

		// 耗时与档位：总耗时用「入口时刻 → 现在」；上游耗时由调用方传入。
		finishedAt := time.Now()
		startedAt := usage.CreatedAt
		if usage.StartedAt != nil {
			startedAt = *usage.StartedAt
		}
		tierUnit, tierSource := TierInfo(snap, in.Usage)

		// 上游实际尺寸与计费档位不一致 → 只留痕、不改价。
		//
		// 金额本身完全正常（按请求档位收），所以任何金额校验都发现不了
		// 「按 4K 收、按 2K 交」；这条标记是对账唯一的入口。
		//
		// 只在用户**显式指定**尺寸时比对：没传 size / auto 的请求由上游自己挑档，
		// 拿它去比「上游实际档 vs 平台默认档」会让每一条 auto 请求都变假告警。
		upstreamSpec, specFlags := normalizeUpstreamSpec(in.UpstreamSpec)
		if len(specFlags) > 0 {
			anomaly = prependFlags(anomaly, specFlags...)
		}
		if upstreamSpec != "" && in.Usage.ImageSpecExplicit && in.Usage.ImageSpec != "" {
			if tier, ok := upstreamTier(snap.SpecPrice, upstreamSpec); ok && tier != in.Usage.ImageSpec {
				anomaly = prependFlags(anomaly, model.AnomalyTierMismatch)
			}
			if want := strings.TrimSpace(in.Usage.ImageRatio); want != "" {
				if got := upstreamRatio(upstreamSpec); got != "" && !ratioClose(got, want) {
					anomaly = prependFlags(anomaly, model.AnomalyImageRatioMismatch)
				}
			}
		}

		updates := map[string]any{
			"status": model.UsageStatusSettled, "http_status": in.StatusCode,
			"channel_id": in.ChannelID, "adapter_id": in.AdapterID,
			"prompt_tokens": in.Usage.PromptTokens, "completion_tokens": in.Usage.CompletionTokens,
			// 计费值与实测值同源：正常结算拿到的就是上游实测。
			"bill_prompt_tokens": in.Usage.PromptTokens, "bill_completion_tokens": in.Usage.CompletionTokens,
			"cache_tokens": in.Usage.CacheTokens, "cache_write5m_tokens": in.Usage.CacheWrite5mTokens,
			"cache_write1h_tokens": in.Usage.CacheWrite1hTokens, "image_tokens": in.Usage.ImageTokens,
			"audio_input_tokens": in.Usage.AudioInputTokens, "audio_output_tokens": in.Usage.AudioOutputTokens,
			"image_spec": textx.TruncateRunes(in.Usage.ImageSpec, 32), "image_ratio": textx.TruncateRunes(in.Usage.ImageRatio, 16),
			"image_quality": textx.TruncateRunes(in.Usage.ImageQuality, 16), "image_n": in.Usage.ImageN,
			"image_spec_source":   textx.TruncateRunes(in.Usage.ImageSpecSource, 16),
			"upstream_spec":       upstreamSpec,
			"audio_duration_secs": in.Usage.AudioDurationSecs, "audio_chars": in.Usage.AudioChars,
			"rerank_docs": in.Usage.RerankDocs,
			"cost":        in.Cost, "charge": charge,
			"error_msg":           textx.TruncateRunes(in.ErrorMsg, 500),
			"upstream_request_id": textx.TruncateRunes(in.UpstreamRequestID, 128), "request_digest": in.RequestDigest,
			"usage_source": normalizeSource(in.UsageSource),
			"raw_usage":    textx.TruncateRunes(in.RawUsage, rawUsageMaxLen),
			// 必须用本地 anomaly（含截顶/透支/漂移标记与 ChargeDetailed 的口径标记），
			// 不能用 in.Anomaly —— 否则降额标记全部丢失，事后只能看到"少扣了但不知道为什么"。
			"anomaly": textx.TruncateRunes(anomaly, anomalyMaxLen),

			"video_resolution":     in.Usage.VideoResolution,
			"video_seconds":        nonNeg(in.Usage.VideoSeconds),
			"video_seconds_source": textx.TruncateRunes(in.VideoSecondsSource, 16),
			"ref_images":           nonNeg(in.Usage.RefImages),
			"ref_videos":           nonNeg(in.Usage.RefVideos),
			"ref_audios":           nonNeg(in.Usage.RefAudios),
			"ref_video_seconds":    nonNeg(in.Usage.RefVideoSeconds),
			"usage_semantic":       normalizeSemantic(in.Usage.Semantic),
			"tier_price":           tierUnit,
			"tier_source":          tierSource,
			"charge_before_cap":    beforeCap,
			"cap_reason":           textx.TruncateRunes(capReason, 32),
			"frozen":               sess.Frozen,
			"finished_at":          finishedAt,
			"latency_ms":           spanMs(startedAt, finishedAt),
			"upstream_ms":          nonNegInt(in.UpstreamMs),
			"first_token_ms":       nonNegInt(in.FirstTokenMs),
			"attempts":             nonNegInt(in.Attempts),
		}
		// 只有真的知道走了哪把 key 才写：迟到补结/回收重算拿不到当次 key，
		// 写空串会把首次结算记下的归属抹掉。
		if id := strings.TrimSpace(in.ChannelKeyID); id != "" {
			updates["channel_key_id"] = id
		}
		if k := normalizeCallKind(in.CallKind); k != "" {
			updates["call_kind"] = k
		}
		// task_id 只在调用方明确给出时回填：同步调用传 0，
		// 若无条件写 0 会把任务提交时已绑定的 task_id 清掉。
		if in.TaskID > 0 {
			updates["task_id"] = in.TaskID
		}
		if err := tx.Model(&model.Usage{}).Where("id = ?", usage.ID).Updates(updates).Error; err != nil {
			return err
		}
		finalAnomaly = anomaly

		if diff != 0 {
			return tx.Create(&model.Transaction{
				UserID: sess.UserID, Type: model.TxnSettle, Amount: -diff,
				BalanceAfter: newBalance, FrozenAfter: newFrozen,
				RefType: model.RefTypeUsage, RefID: strconv.FormatUint(usage.ID, 10), Reason: "计费结算",
			}).Error
		}
		return nil
	})
	if err != nil {
		// 唯一流水索引兜底：并发/重复结算时第二次会命中 23505。
		// 仅当该 usage 已进入终态才视为幂等成功，其它冲突照常上抛。
		if pgerr.IsUnique(err) && s.usageTerminal(ctx, sess.UsageID) {
			sess.closed = true
			return s.resultOf(ctx, sess), nil
		}
		return SettleResult{}, err
	}
	if negativeBalanceAfter < 0 {
		quotaNegativeWarn(sess.UserID, sess.KeyID, sess.UsageID, settledCharge, sess.Frozen, negativeBalanceAfter)
	}
	sess.closed = true
	return SettleResult{
		Charge:    settledCharge,
		BeforeCap: beforeCap,
		CapReason: capReason,
		Frozen:    sess.Frozen,
		Diff:      settledCharge - sess.Frozen,
		Anomaly:   finalAnomaly,
	}, nil
}

// resultOf 从已终态的 usages 行读回结算结果（重复结算的幂等返回路径）。
// 读失败时只回冻结额：调用方拿到 0 会把展示字段写坏。
func (s *Service) resultOf(ctx context.Context, sess *Session) SettleResult {
	out := SettleResult{Frozen: sess.Frozen}
	var row struct {
		Charge          int64
		ChargeBeforeCap int64
		CapReason       string
		Anomaly         string
	}
	// 显式列名会随列重命名漂移（旧实现硬编码 charge 等 4 列，改名后静默读到 0）。
	if err := s.db.WithContext(ctx).Model(&model.Usage{}).
		Select("charge, charge_before_cap, cap_reason, anomaly").
		Where("id = ?", sess.UsageID).Scan(&row).Error; err != nil {
		out.Charge = sess.Frozen
		return out
	}
	out.Charge, out.BeforeCap = row.Charge, row.ChargeBeforeCap
	out.CapReason, out.Anomaly = row.CapReason, row.Anomaly
	out.Diff = out.Charge - sess.Frozen
	return out
}

// settleDBTimeout 是账务写操作的独立超时（与请求生命周期解耦后仍需上限，避免锁等待无限挂起）。
func settleDBTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv("LD_SETTLE_DB_TIMEOUT"))
	if raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 && n <= 60 {
			return time.Duration(n) * time.Second
		}
	}
	return 5 * time.Second
}

// dbCtx 把任意上下文转换为「不受取消影响 + 有超时」的账务上下文。
// 用途：客户端断开（流式中断/超时）时，结算与释放仍必须落库。
func dbCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), settleDBTimeout())
}

// normalizeSource 归一计费来源；空值保持空串（对外映射 unknown）。
func normalizeSource(s string) string {
	switch s {
	case "upstream", "mixed", "estimated", "none":
		return s
	default:
		return ""
	}
}

// normalizeCallKind 归一调用分类；未知值回落 sync。
func normalizeCallKind(s string) string {
	switch s {
	case CallKindSync, CallKindAsync, CallKindPlugin, CallKindPrecheck:
		return s
	default:
		return CallKindSync
	}
}

// normalizeSemantic 归一 token 语义（空值按 unknown 落库，而不是 openai ——
// 存 unknown 才能区分「确实是 OpenAI 语义」与「当时没识别出来」）。
func normalizeSemantic(s Semantic) string {
	switch s {
	case SemanticOpenAI:
		return string(SemanticOpenAI)
	case SemanticAnthropic:
		return string(SemanticAnthropic)
	default:
		return string(SemanticUnknown)
	}
}

// spanMs 返回两个时刻之间的毫秒数（负值钳 0：系统时钟回拨时不能让耗时变负）。
func spanMs(start, end time.Time) int {
	if start.IsZero() || end.IsZero() || end.Before(start) {
		return 0
	}
	return int(end.Sub(start).Milliseconds())
}

// nonNegInt 把负数归零（耗时/次数列不允许负值）。
func nonNegInt(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

// frozenDriftWarn 输出「冻结额扣减为负」的结构化告警（钳 0 后仍须可追溯）。
var frozenDriftWarn = func(userID, keyID, usageID uint64, frozenBefore, deduct int64) {
	logger.L().Warn("冻结额出现负值，已钳 0（账务漂移）",
		zap.Bool("frozen_drift", true),
		zap.Uint64("user_id", userID),
		zap.Uint64("key_id", keyID),
		zap.Uint64("usage_id", usageID),
		zap.Int64("frozen_before", frozenBefore),
		zap.Int64("deduct", deduct),
	)
}

// keyDriftWarn 输出「KEY 已用额回退为负」的结构化告警（钳 0 后仍须可追溯）。
var keyDriftWarn = func(userID, keyID, usageID uint64, usedBefore, deduct int64) {
	logger.L().Warn("KEY 已用额回退出现负值，已钳 0（账务漂移）",
		zap.Bool("key_used_drift", true),
		zap.Uint64("user_id", userID),
		zap.Uint64("key_id", keyID),
		zap.Uint64("usage_id", usageID),
		zap.Int64("used_before", usedBefore),
		zap.Int64("deduct", deduct),
	)
}

// quotaNegativeWarn 输出「结算后余额为负」的结构化告警（允许负额时须强制告警）。
var quotaNegativeWarn = func(userID, keyID, usageID uint64, settled, frozen, balanceAfter int64) {
	logger.L().Warn("结算后余额为负",
		zap.Bool("balance_negative", true),
		zap.Uint64("user_id", userID),
		zap.Uint64("key_id", keyID),
		zap.Uint64("usage_id", usageID),
		zap.Int64("settled", settled),
		zap.Int64("frozen", frozen),
		zap.Int64("balance_after", balanceAfter),
	)
}

// keyUsageDelta 是 api_keys.used 的**唯一**变更入口。
//
// 历史缺陷：同一条"补差"语义在 5 处各写一遍，符号还互相矛盾
// （Settle 是 +diff、Reclaim 是 -diff、LateSettle 完全不动），
// 于是 used 会变成负数，而负 used 让 `limit - used < amount` 恒成立
// → 该 KEY 永久无法冻结，限额被系统性绕过。
//
// 现在统一为「加法 + 钳 0 + 溢出检查」。加法在 Go 里做（要拿到钳位前的值才能
// 区分"正常减到 0"与"被钳到 0"），读的那步带 `FOR UPDATE`，因此仍是事务内的
// 串行读-改-写，不存在丢失更新。
func keyUsageDelta(tx *gorm.DB, keyID uint64, delta int64) error {
	if keyID == 0 || delta == 0 {
		return nil
	}
	var before int64
	if err := tx.Raw(`SELECT used FROM api_keys WHERE id = ? FOR UPDATE`, keyID).
		Scan(&before).Error; err != nil {
		return err
	}
	raw, err := money.Sum(before, delta)
	if err != nil {
		return ErrAmountTooLarge
	}
	after := raw
	if after < 0 {
		after = 0
	}
	if after > money.MaxAmount {
		return ErrAmountTooLarge
	}
	if err := tx.Exec(`UPDATE api_keys SET used = ? WHERE id = ?`, after, keyID).Error; err != nil {
		return err
	}
	if raw < 0 {
		// 钳位发生过：used 本来就不够扣（账务漂移），留痕便于对账。
		//
		// 判据必须是"钳位前的值 < 0"而不是"钳位后的值 == 0"：一次正常调用
		// （冻结 +F、释放 −F）之后 used 必然回到 0，用后者的写法会让**每一次
		// 正常释放**都打一条漂移告警，真正的漂移反而被淹没在噪声里。
		// usedBefore 必须是钳位前的真实值、deduct 必须是本次增量：
		// 曾经两个参数都传 -raw，日志里会显示「used_before=-5, deduct=-5」，
		// 排障时会读成"多扣了 5"，而这是漂移的唯一线索。
		keyDriftWarn(0, keyID, 0, before, delta)
	}
	return nil
}
