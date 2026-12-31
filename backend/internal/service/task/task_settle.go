package task

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/pkg/textx"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/callio"
)

func succeedWith(ctx context.Context, t *model.Task, st *relay.TaskStatus, from []string, late bool) error {
	if t == nil || t.ID == 0 {
		return ErrNotFound
	}
	// ① 并发锁：worker 与「用户主动查任务」两条路径都可能进来，
	// 而本函数包含「下载产物 + 结算」，并发进来会重复下载并撞唯一索引。
	unlock, ok := lockSucceed(ctx, t.ID)
	if !ok {
		// 另一路正在收尾：直接返回，由那一轮负责落终态。
		return nil
	}
	defer unlock()

	// ② 重新加载：调用方可能持有一份过期视图（manifest 已经写过一轮）。
	// 用库里的最新值，避免把「上一轮已转存的 f」当成 0 又下了一遍。
	var fresh model.Task
	if err := db.DB.WithContext(ctx).Where("id = ?", t.ID).First(&fresh).Error; err == nil {
		// 只覆盖本函数会用到的字段，其余（如调用方补的 Status）保持不动。
		t.ArtifactManifest = fresh.ArtifactManifest
		t.ArtifactCount = fresh.ArtifactCount
		t.ResultFileID = fresh.ResultFileID
		t.Frozen = fresh.Frozen
		t.UsageID = fresh.UsageID
		t.ChannelID = fresh.ChannelID
		t.Platform = fresh.Platform
		t.RequestParams = fresh.RequestParams
		t.PricingSnapshot = fresh.PricingSnapshot
		t.UserID = fresh.UserID
		t.KeyID = fresh.KeyID
	}

	// ③ 归一上游产物并合并清单（按 URL 复用已转存条目，不重下）。
	urls := artifactURLs(st)
	txt := strings.TrimSpace(st.ResultText)
	man := mergeArtifactManifest(parseArtifactManifest(t.ArtifactManifest), urls, txt)

	// ④ 逐条补转存：f>0 直接跳过；失败保留 f=0 供下一轮补。
	// 注意这里**绝不删除已存在的对象**——已转存的产物是用户已经拿到的事实。
	//
	// 并发上限 4（各写各的下标，不存在数据竞争）：单件可达 512MiB 且超时 10 分钟，
	// 串行时 4 件产物要 40 分钟，全压在同一次 Succeed 里（它还持着分布式锁）。
	// 每件独立超时也在这里体现：共用外层 ctx 会让第 5 件继承前 4 件的耗时。
	var wg sync.WaitGroup
	sem := make(chan struct{}, artifactTransferConcurrency)
	for i := range man {
		if man[i].FileID > 0 || man[i].State == artifactStatePermanent {
			continue
		}
		entry := &man[i]
		// 文本产物（歌词）没有网络下载，直接落盘，不值得占并发槽。
		if entry.Text {
			deliverArtifactEntry(ctx, t, entry)
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(e *artifactEntry) {
			defer wg.Done()
			defer func() { <-sem }()
			deliverArtifactEntry(ctx, t, e)
		}(entry)
	}
	wg.Wait()

	// ⑤ 立即落清单（独立 UPDATE，不参与结算事务）——
	// 这是 P0-07 的根因修复：账务失败也不能丢「产物已转存」这个事实。
	_ = persistArtifactManifest(ctx, t.ID, man)
	mainID, okCount := manifestStats(man)
	t.ArtifactManifest = marshalArtifactManifest(man)
	t.ArtifactCount = okCount
	if mainID > 0 {
		id := mainID
		t.ResultFileID = &id
	}

	// ⑤.5 调用记录：只补上游用量原文。
	//
	// 为什么不再写 call_io.media：
	//  1. 产物已经由 files 表承载，调用详情按 (task_id, files) 实时查 task.contents；
	//     再往 call_io 写一份快照就是第二个真相源 —— 产物过期后 files 被过滤，
	//     快照却按 call_io 自己的保留期继续存在，界面会列出点开即 410 的条目。
	//  2. call_io.media 从此只承载**同步调用**的媒体（上游直链 / 内联数据的元信息），
	//     异步任务的产物入口只有 /tasks/{id}/contents/{i} 一套。
	//
	// Patch=true 必须保留：提交时已写过 req_raw，全量覆盖会把它清空（P0-4）。
	// 放在 ⑥ 之前是刻意的：产物全部转存失败时 ⑥ 会走 Fail，
	// 而 Fail 只补 resp_error（Patch），不会删掉这里已经写好的用量原文。
	rec := callio.Rec{UsageID: t.UsageID, UserID: t.UserID, Patch: true, RespSource: "usage"}
	if st != nil {
		if raw, jerr := json.Marshal(st.Usage); jerr == nil {
			rec.RespRaw = raw
		}
	}
	callio.Store(context.WithoutCancel(ctx), rec)

	// ⑥ 全失败闸门：上游声称有产物、但一个都没转存成功 → 判失败并全额释放。
	// 不拦的后果：用户看到「已完成」却下载不到任何东西，平台还照常收钱。
	//
	// 迟到路径**不能再走 Fail**：任务已经是 expired/failed，Fail 的 CAS 起点是
	// advanceFrom，必然命中 0 行 —— 等于什么都没做，还多一条误导性日志。
	// 正确处置是「什么都不改、按退避再试」：上游签名链接暂时不可达是常见情形，
	// 几分钟后往往就恢复了，而窗口还开着。
	// 按条计费的音乐即便**一条产物都没解析出来**也必须走失败全额释放：
	// 上游明确回成功、但没有任何可交付的音频时，按 2 条收费无法向用户解释。
	// 图片不能套这条：`len(man)==0` 在图片侧意味着"没有产物清单"，由 3× 冻结与
	// 单张保底处理，改动会牵动既有口径。
	snapForPay, _ := snapshotOf(t)
	zeroDelivery := okCount == 0 && (len(man) > 0 || billing.IsPerClip(snapForPay.SpecPrice))
	if zeroDelivery {
		if late {
			logger.L().Warn("迟到复查：上游声称成功但产物全部转存失败，按退避重试",
				zap.Bool("task_recheck_artifacts_lost", true),
				zap.Uint64("task_id", t.ID), zap.Int("artifacts", len(man)))
			return ErrArtifactsLost
		}
		retryable := hasRetryableArtifacts(man)
		if retryable {
			logger.L().Warn("任务产物转存暂不可用，保持运行等待下一轮重试",
				zap.Bool("task_artifacts_retryable", true),
				zap.Uint64("task_id", t.ID), zap.Int("artifacts", len(man)))
			return ErrArtifactsRetryable
		}
		logger.L().Warn("任务产物全部转存失败，按失败处理",
			zap.Bool("all_artifacts_failed", true),
			zap.Uint64("task_id", t.ID), zap.Int("artifacts", len(man)))
		if len(man) == 0 {
			// 文案要区分"有产物但下载失败"与"根本没有交付"：前者让用户重试，
			// 后者重试也不会更糟，但必须让用户知道这次没扣钱。
			return Fail(ctx, t, "没有拿到任何可交付的产物，本次不计费")
		}
		return Fail(ctx, t, "上游产物已失效或无法获取，请重新生成")
	}

	extra := map[string]any{"artifact_count": okCount}
	if mainID > 0 {
		extra["result_file_id"] = mainID
	}
	// 歌词正文随成功一起落库（/suno/fetch 要原样返回 text）。
	//
	// 存正文而不是"每次去对象存储读"：批量查询最多 100 条，逐条读存储会把
	// 一次查询变成 100 次 IO；正文本身很小（上游限 2000 字符）。
	if st != nil && strings.TrimSpace(st.ResultText) != "" {
		extra["result_text"] = textx.TruncateRunes(strings.TrimSpace(st.ResultText), 8192)
	}

	// ⑦ 用量：请求参数 → 合并上游实际值 → 按成功转存数修正图像张数。
	p := parseParams(t.RequestParams)
	usage := usageOf(t)
	var anomalies []string
	if st != nil {
		persistUpstreamUsage(ctx, t.ID, st.Usage)
		var more []string
		usage, more = mergeUpstreamUsage(usage, st.Usage, p)
		anomalies = append(anomalies, more...)
	}
	usage = applyArtifactActuals(usage, okCount, p, snapForPay)

	if late {
		return settleLate(ctx, t, st, from, extra, usage, anomalies)
	}

	sess, err := billing.New(db.DB).Reopen(ctx, t.UsageID)
	if err != nil {
		if errors.Is(err, billing.ErrSessionClosed) {
			// 迟到结果：账务已由超时/取消路径释放。M2：按快照重算补收（上限=原冻结额），
			// 不再白送 —— 平台已真实消耗上游成本，迟到成功不能免费交付。
			charge, lerr := billing.New(db.DB).LateSettle(ctx, t.UsageID, usage)
			if lerr != nil {
				// 补收失败（快照损坏/用户或账目已不存在）：退回「仅推进状态」的旧行为，
				// 留痕供对账，不因补收失败丢产物。
				logger.L().Warn("任务迟到成功但补收失败（按免费交付，需对账）",
					zap.Bool("task_late_success", true),
					zap.Uint64("task_id", t.ID), zap.Uint64("usage_id", t.UsageID),
					zap.Error(lerr))
				settleLateCAS(ctx, t.ID, from, extra, t.UsageID, 0)
				return nil
			}
			extra["settled"] = charge
			settleLateCAS(ctx, t.ID, from, extra, t.UsageID, charge)
			return nil
		}
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// usage 行已归档：钱无处可记，但产物已经转存好了，必须照常交付。
			logger.L().Warn("任务成功但计费记录已归档：不记账，仅交付产物",
				zap.Bool("late_success_usage_archived", true),
				zap.Uint64("task_id", t.ID), zap.Uint64("usage_id", t.UsageID))
			settleLateCAS(ctx, t.ID, from, extra, t.UsageID, 0)
			return nil
		}
		return err
	}
	// settled_quota 必须用 Settle 的**实际入账额**，不能自己再算一遍：
	// Settle 内部还有两道降额（全局截顶 / 余额下限），自己算的结果会让
	// 任务详情与调用记录永久对不上（500 vs 250），对账时无法判断哪个是真的。
	res, err := billing.New(db.DB).Settle(ctx, sess, settleInputOf(t, st, usage, anomalies))
	if err != nil {
		return err
	}
	// 上游用量与实际请求不一致的标记由 Settle 一次写入，这里补对应的指标：
	// 没有它，看板上只能看到「有一条异常」，看不到「哪一类异常在变多」。
	incAnomalyMetrics(anomalies)
	extra["settled"] = res.Charge
	updated, cerr := cas(ctx, t.ID, from, StatusSucceeded, extra)
	if cerr != nil {
		return cerr
	}
	if !updated {
		// 资金已结算但状态未推进（并发推进/状态已被改写）：留痕供对账定位。
		logger.L().Error("任务结算后状态推进失败（资金已动，状态未落）",
			zap.Bool("task_settle_cas_miss", true),
			zap.Uint64("task_id", t.ID), zap.Uint64("usage_id", t.UsageID),
			zap.Int64("settled", res.Charge))
	}
	return nil
}

// settleLate 是迟到成功的账务收尾：**先 CAS、后记账**（与正常路径恰好相反）。
//
// 为什么顺序必须反过来（这是本函数最容易被「顺手统一成一致」改错的地方）：
//   - 迟到路径的竞争源是**用户主动 Retry**（`UPDATE tasks SET status=queued
//     WHERE status='failed'`），概率不低，用户就是看着"失败"才点的重试。
//   - 先记账后 CAS：CAS 输掉时钱已经补扣了，而任务已被重试 → **用户被收两次**
//     （旧任务补收 + 新任务冻结），且两条记录单看都完全正常，事后极难发现。
//   - 先 CAS 后记账：CAS 输掉时一分未扣，代价只是一次白下载产物。
//
// 资金安全优先级：宁可少收，不可多收。少收由对账判据 T4
// （tasks.succeeded 但 usages.released）兜底可见，多收没有任何地方能发现。
func settleLate(ctx context.Context, t *model.Task, st *relay.TaskStatus,
	from []string, extra map[string]any, usage billing.Usage, anomalies []string) error {

	extra2 := make(map[string]any, len(extra)+3)
	for k, v := range extra {
		extra2[k] = v
	}
	for k, v := range closeRecheckWindow() {
		extra2[k] = v
	}
	// error_msg 必须清空：它此刻还写着「任务超时未完成」，而状态马上变成 succeeded。
	// 留着会造出「已完成（任务超时未完成）」这种自相矛盾的详情页。
	extra2["error_msg"] = ""

	updated, cerr := cas(ctx, t.ID, from, StatusSucceeded, extra2)
	if cerr != nil {
		return cerr
	}
	if !updated {
		// 用户抢先重试、或任务已被别的路径改判。钱一分未动，只白下载了一次产物。
		logger.L().Warn("迟到成功状态推进失败（任务已被重试或改判），不记账",
			zap.Bool("late_success_race_lost", true),
			zap.Uint64("task_id", t.ID), zap.Uint64("usage_id", t.UsageID))
		appendUsageAnomaly(ctx, t.UsageID, model.AnomalyLateSuccessRaceLost)
		return nil
	}

	// 状态与产物已经落定，从这里开始只会「少收」，不会再「多收」。
	//
	// 先覆盖调用记录里的失败文案：那一条此刻还写着「任务超时未完成」（由
	// releaseFrozenMarked 在判失败时写的），而用户点开调用记录会看到
	// 「已完成的任务」配一段「超时未完成」的错误 —— 自相矛盾。
	// Patch=true：提交时已写过 req_raw，全量覆盖会把它清空。
	callio.Store(context.WithoutCancel(ctx), callio.Rec{
		UsageID: t.UsageID, UserID: t.UserID, Patch: true,
		RespError: []byte("late_success: 上游迟到成功，产物已交付"),
	})

	bill := billing.New(db.DB)
	state, serr := bill.UsageStateOf(ctx, t.UsageID)
	if serr != nil {
		if errors.Is(serr, billing.ErrUsageGone) {
			// 账目已归档：扣款无从谈起（也没有 PricingSnapshot 可依），但产物必须交出去。
			logger.L().Warn("迟到成功但计费记录已归档：不补收，产物照常交付",
				zap.Bool("late_success_usage_archived", true),
				zap.Uint64("task_id", t.ID), zap.Uint64("usage_id", t.UsageID))
			markLateNote(ctx, t.ID, "late_success: 计费记录已归档，未补收")
			return nil
		}
		return serr
	}

	switch state.Status {
	case model.UsageStatusPending:
		// 释放没跑成功、冻结还在账上 → 走**正常结算**。
		// 比 LateSettle 准：Settle 会算差额并把多冻的部分退回去，
		// 而 LateSettle 只会上限到原冻结额（多冻的一分不退，等于多收）。
		sess, rerr := bill.Reopen(ctx, t.UsageID)
		if rerr != nil {
			if errors.Is(rerr, billing.ErrSessionClosed) {
				// UsageStateOf 与 Reopen 之间被别处结算了：不再动账。
				logger.L().Warn("迟到结算竞态：复查期间账目已被别处结清，本次不动账",
					zap.Bool("late_settle_race", true), zap.Uint64("task_id", t.ID))
				return nil
			}
			return rerr
		}
		res, err := bill.Settle(ctx, sess, settleInputOf(t, st, usage, anomalies))
		if err != nil {
			return err
		}
		incAnomalyMetrics(anomalies)
		markTaskSettled(ctx, t.ID, res.Charge)
		return nil

	case model.UsageStatusReleased:
		// 已退款：按快照补收，上限 = 原冻结额。
		charge, lerr := bill.LateSettle(ctx, t.UsageID, usage)
		switch {
		case lerr == nil:
			markTaskSettled(ctx, t.ID, charge)
			metrics.Inc(metrics.NameTaskRecheckTotal, "result", "settled")
			if charge > 0 {
				metrics.Add(metrics.NameTaskRecheckCharge, float64(charge))
			}
			logger.L().Info("迟到成功已补收",
				zap.Bool("late_success", true),
				zap.Uint64("task_id", t.ID), zap.Uint64("usage_id", t.UsageID),
				zap.Int64("charge", charge), zap.Int64("frozen", t.Frozen))
			return nil

		case errors.Is(lerr, billing.ErrAlreadySettled):
			// 另一路已经补收完成（并发/上一轮成功但状态没读到）。
			// **不重复扣**，只把实际入账额回填到任务上，否则任务详情会显示 0。
			if again, e2 := bill.UsageStateOf(ctx, t.UsageID); e2 == nil &&
				again.Status == model.UsageStatusSettled {
				markTaskSettled(ctx, t.ID, again.Charge)
			}
			logger.L().Warn("迟到补收：该笔已由别处结算，本次不动账",
				zap.Bool("late_success_already_settled", true), zap.Uint64("task_id", t.ID))
			return nil

		case errors.Is(lerr, billing.ErrUserGone):
			// 用户行物理不存在：钱无处可记。产物已交付，只能留痕。
			logger.L().Warn("迟到成功但用户记录已不存在：不补收，产物照常交付",
				zap.Bool("late_success_user_gone", true),
				zap.Uint64("task_id", t.ID), zap.Uint64("usage_id", t.UsageID))
			appendUsageAnomaly(ctx, t.UsageID, model.AnomalyLateSuccessUserGone)
			markLateNote(ctx, t.ID, "late_success: 用户记录已不存在，未补收")
			return nil

		case errors.Is(lerr, billing.ErrUsageGone):
			// 复核与补收之间账目被归档：不补收、不报错。
			logger.L().Warn("迟到补收时计费记录已归档：不补收",
				zap.Bool("late_success_usage_archived", true), zap.Uint64("task_id", t.ID))
			markLateNote(ctx, t.ID, "late_success: 计费记录已归档，未补收")
			return nil

		default:
			// 真·异常（DB 抖动等）：本金未动，上抛让 Job 记 error 指标并按退避重试。
			// 重试时任务已是 succeeded，CAS 会 miss → 记 race_lost，不会重复扣款。
			return lerr
		}

	case model.UsageStatusSettled:
		// 已被回收 worker（ReclaimSettle）收过：只回填金额，绝不重复扣。
		appendUsageAnomaly(ctx, t.UsageID, model.AnomalyLateSuccessAfterReclaim)
		markTaskSettled(ctx, t.ID, state.Charge)
		logger.L().Info("迟到成功：该笔已被回收任务结算过，仅回填金额",
			zap.Bool("late_success_after_reclaim", true),
			zap.Uint64("task_id", t.ID), zap.Uint64("usage_id", t.UsageID),
			zap.Int64("charge", state.Charge))
		return nil

	default:
		// rejected（或将来新增的终态）：不扣款，照常交付。
		// 这里**不写**「按冻结额硬扣」的兜底：那条路绕过 PricingSnapshot，
		// 扣多少全凭一个已经不生效的历史数字，是凭空扣款。
		logger.L().Warn("迟到成功但账目状态不允许补收，按免费交付",
			zap.Bool("late_success_not_billable", true),
			zap.Uint64("task_id", t.ID), zap.String("usage_status", state.Status))
		markLateNote(ctx, t.ID, "late_success: 账目状态不允许补收（"+state.Status+"），未扣款")
		return nil
	}
}

// markTaskSettled 把实际入账额回填到 tasks.settled。
//
// 条件带 `status='succeeded'`：只有真的交付了才把金额挂上去。少了这个条件，
// 会出现「任务已失败但 settled>0」——对账判据 T5（charged_but_failed）必然命中，
// 而它命中的其实是我们自己写坏的数。
func markTaskSettled(ctx context.Context, taskID uint64, charge int64) {
	res := db.DB.WithContext(ctx).Model(&model.Task{}).
		Where("id = ? AND status = ?", taskID, StatusSucceeded).
		Updates(map[string]any{"settled": charge})
	if res.Error != nil {
		logger.L().Error("回填任务结算额失败（资金已动，任务金额未落）",
			zap.Bool("task_settle_cas_miss", true),
			zap.Uint64("task_id", taskID), zap.Int64("settled", charge), zap.Error(res.Error))
		return
	}
	if res.RowsAffected == 0 {
		logger.L().Warn("回填任务结算额时状态已变（不影响资金，仅详情页金额为 0）",
			zap.Bool("task_settle_cas_miss", true),
			zap.Uint64("task_id", taskID), zap.Int64("settled", charge))
	}
}

// markLateNote 给「迟到成功但没补收」的任务写一句人话原因。
//
// 为什么写进 tasks.error_msg 而不是只打日志：用户会在任务详情里看到「已完成」
// 却不理解为什么账单没扣钱（或者反过来）；运营排查时也需要一眼看到处置结果，
// 而不是去翻一周前的日志。只在状态仍为 succeeded 时写，不覆盖别人已落的终态原因。
func markLateNote(ctx context.Context, taskID uint64, note string) {
	if err := db.DB.WithContext(ctx).Model(&model.Task{}).
		Where("id = ? AND status = ?", taskID, StatusSucceeded).
		Update("error_msg", textx.TruncateRunes(note, 500)).Error; err != nil {
		logger.L().Warn("写迟到成功说明失败", zap.Uint64("task_id", taskID), zap.Error(err))
	}
}

// settleLateCAS 推进「迟到成功」的终态，并把 CAS 未命中留痕。
//
// 未命中不是"幂等成功"：它意味着 Expire / FailTimeout / Cancel 已经抢到了这一行，
// 而那一刻钱可能已经补扣过（迟到路径是「先 CAS 后记账」，但补收失败的兜底分支
// 与归档分支都发生在钱之后）。"钱动了、状态没动"必须能被对账定位 ——
// 以前这里 `_, _ = cas(...)` 直接丢结果，于是「扣了钱、任务显示失败、日志空白」。
func settleLateCAS(ctx context.Context, taskID uint64, from []string, extra map[string]any, usageID uint64, settled int64) {
	ok, err := cas(ctx, taskID, from, StatusSucceeded, extra)
	if err != nil {
		logger.L().Error("迟到成功：状态推进失败",
			zap.Bool("task_late_settle_cas_error", true),
			zap.Uint64("task_id", taskID), zap.Uint64("usage_id", usageID), zap.Error(err))
		return
	}
	if !ok {
		logger.L().Warn("迟到成功：状态已被其它路径改写（资金已动，状态未落）",
			zap.Bool("task_late_settle_cas_miss", true),
			zap.Uint64("task_id", taskID), zap.Uint64("usage_id", usageID),
			zap.Int64("settled", settled))
	}
}

// settleInputOf 组装正常结算（Settle）的入参。
//
// 抽成一处只为一件事：这些字段的口径一旦分散在多处手抄，
// 将来加一个新字段必然漏抄一处，而漏抄的表现是「某类渠道少记一项」——
// 账单看起来正常，只有对账能发现。
func settleInputOf(t *model.Task, st *relay.TaskStatus, usage billing.Usage, anomalies []string) billing.SettleInput {
	return billing.SettleInput{
		StatusCode: 200, ChannelID: t.ChannelID, AdapterID: t.Platform, Usage: usage,
		UsageSource: usageSourceOf(st),
		// 提交期的标记（档位未配价、未传时长…）必须一起落账：
		// 参数不再被拦截后，"平台按兜底口径计费"只能靠它留证。
		Anomaly: strings.Join(append(
			strings.Split(parseParams(t.RequestParams).Anomaly, ","), anomalies...), ","),
		// 上游 usage 原文。tasks.upstream_usage 保留完整原文（完整存证），
		// usages.raw_usage 是同一份内容的截断视图（billing 侧的 4000 字业务上限），
		// 用于调用记录里直接展示 —— 两份同源、用途不同，不是两个真相。
		RawUsage:           upstreamUsageRaw(t, st),
		CallKind:           billing.CallKindAsync,
		Attempts:           1,
		TaskID:             t.ID,
		VideoSecondsSource: videoSecondsSourceOf(st),
	}
}

// incAnomalyMetrics 为本次结算产生的每个 anomaly 打一个计数。
func incAnomalyMetrics(anomalies []string) {
	for _, a := range anomalies {
		if a = strings.TrimSpace(a); a != "" {
			metrics.Inc(metrics.NameUsageAnomaly, "kind", a)
		}
	}
}

// usageSourceOf 判定本次结算的用量来源（对外映射 unknown/upstream/mixed/estimated）。
//
// 为什么必须准确：对账时要能区分「按上游真实用量收的」与「按请求参数估的」。
// 两者的偏差允许范围完全不同——前者不该有偏差，后者天然可能差 20%。
func usageSourceOf(st *relay.TaskStatus) string {
	// 返回值必须落在 billing.normalizeSource 的枚举内（upstream/mixed/estimated/none），
	// 否则会被归一成空串、对外显示 unknown，对账时看不出「这笔是按什么收的」。
	// 按请求参数计费属于「估算」语义 → estimated。
	const estimated = "estimated"
	if st == nil {
		return estimated
	}
	hasUpstream := st.Usage.OutputSeconds > 0 || st.Usage.InputSeconds > 0 ||
		st.Usage.ImageCount > 0 || st.Usage.AudioSeconds > 0
	if !hasUpstream {
		return estimated
	}
	return "upstream"
}

// upstreamUsageRaw 取本次结算要写进 usages.raw_usage 的上游 usage 原文。
//
// **优先本次轮询刚拿到的 `st.Usage.Raw`，而不是 `t.UpstreamUsage`**：`t` 是这一轮
// 开始时从库里读出来的快照，`persistUpstreamUsage` 写的是库里的行、不会回填内存，
// 所以直接读 `t.UpstreamUsage` 拿到的是「上一轮的原文」或者空串 —— 而这条记录恰恰是
// 用来回答「这次到底按什么算的」。库里那份只作兜底（persist 失败时原文仍在内存里）。
func upstreamUsageRaw(t *model.Task, st *relay.TaskStatus) string {
	if st != nil && len(st.Usage.Raw) > 0 {
		return string(st.Usage.Raw)
	}
	if t == nil {
		return ""
	}
	return rawUsageText(t.UpstreamUsage)
}

// rawUsageText 把 tasks.upstream_usage（jsonb）转成 usages.raw_usage 需要的原文。
//
// 空值返回空串：raw_usage 列 NOT NULL DEFAULT ”，传 "null" 反而会被当成
// 「上游确实回了一个 null」，与"没上报"混为一谈。
func rawUsageText(raw model.JSON) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	return string(raw)
}

// videoSecondsSourceOf 说明视频秒数的来源，用于解释"为什么按 N 秒收"。
//
//   - upstream：上游自报秒数（结算口径可信度最高）；
//   - request：上游没报，按请求参数计（可能有偏差，对账时优先怀疑这一档）。
func videoSecondsSourceOf(st *relay.TaskStatus) string {
	if st != nil && st.Usage.OutputSeconds > 0 {
		return "upstream"
	}
	return "request"
}

// retryResetFields 返回「重试时必须重置的列」。
//
// 单独提出来的理由：这些字段漏清任何一个都不会报错，只会静默算错：
//   - artifact_manifest / artifact_count / result_file_id 漏清 → 上一轮的产物冒充这一轮的结果，
//     全失败闸门被旧产物绕过（「这轮什么也没转存成功，却按成功结算」）；
//   - upstream_usage 漏清 → 上一轮上游报的秒数被当成本轮用量；
//   - channel_id / platform / upstream_task_id / subtask_kind 漏清 → 轮询会去查上一轮的上游任务；
//   - kind 必须写回**原模态**（否则图像/音乐任务重试一次就变回 video，管理台分类全部错位）。
//
// artifact_count 用 0、result_file_id 用 nil：GORM 的 map 更新不会被 default 回填干扰，
// 这两个值能按原样落库（结构体更新则会丢零值）。
// retryResetFields 是重试时要把任务恢复成「全新一次提交」所需的全部字段。
//
// **这个函数漏清一个字段不会报错，只会静默算错**，所以每加一个与任务生命周期
// 相关的列，都必须回来问一句「重试后它还成立吗」：
//   - recheck_until / recheck_at：新提交会重新拿到 deadline，旧窗口的终点毫无意义；
//     不清会在重试后又失败时让两个窗口重叠，复查频率翻倍。
//   - recheck_count：新周期从第 0 档退避开始，否则直接跳到 60m 档白丢一段窗口。
func retryResetFields(modality string, deadline time.Time) map[string]any {
	return map[string]any{
		"error_msg": "", "kind": modality, "deadline_at": deadline,
		"channel_id": uint64(0), "platform": "", "upstream_task_id": "", "subtask_kind": "",
		"artifact_manifest": nil, "artifact_count": 0, "result_file_id": nil, "upstream_usage": nil,
		"recheck_until": nil, "recheck_at": nil, "recheck_count": 0,
	}
}
