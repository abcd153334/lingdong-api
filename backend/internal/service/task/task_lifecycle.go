package task

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/mediaprobe"
	"lingdong-api/internal/pkg/netguard"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/callio"
	"lingdong-api/internal/service/channellimit"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/pricing"
)

// Cancel 取消任务（§4.7.3）：仅 queued 且未提交上游可取消 → CAS canceled + 全额释放。
//
// **运行中的任务不支持取消**（上游已建单）。为什么不做「本地标取消」：上游仍在生成并计费，
// 平台却已退款并停止轮询 —— 结果是钱付了、产物也没人去取，与 submit_ambiguous
// 的取舍正好相反（那里是宁可等也不丢）。要真取消必须逐家上游有 cancel 契约，
// 现在拿不到；与其伪造功能，不如把这个边界写进对外文档（见 /v1/tasks/{id} 的 DELETE）。
//
// 真正的闸门是下面那条 CAS：`WHERE id=? AND status='queued'`，RowsAffected=0 即 409 且**不退款**。
// 前面的状态预检只是快速路径（省一次 UPDATE + 一次 release 重建）；
// 去掉 CAS 只留预检就会出现「读到 queued，写之前被提交线程推到 running」→ 已在上游跑的任务被退款。
func Cancel(ctx context.Context, taskID uint64, scope Scope) error {
	t, err := Get(ctx, taskID, scope)
	if err != nil {
		return err
	}
	if t.Status != StatusQueued || t.UpstreamTaskID != "" {
		return ErrNotCancelable
	}
	updated, err := cas(ctx, t.ID, []string{StatusQueued}, StatusCanceled, map[string]any{"error_msg": "任务已取消"})
	if err != nil {
		return err
	}
	if !updated {
		return ErrNotCancelable
	}
	releaseFrozen(ctx, t, statusClientClosed, "任务已取消")
	// 竞态兜底：上面读到的 t 可能还没单号，但提交线程此刻可能刚写好。
	// CAS 成功之后重读一次，有单号就开复查窗口（否则「钱退了、上游还在跑」
	// 的产物永远无人认领）。
	openRecheckAfterCancel(ctx, t.ID)
	return nil
}

// openRecheckAfterCancel 在取消成功后补开复查窗口（无上游单号时什么都不做）。
//
// 为什么不在 CAS 之前用 withRecheckWindow：那个函数虽然会重查 DB，但此刻单号
// 往往还没写入（提交线程与本函数并发），开不出来；必须放在 CAS 成功之后。
func openRecheckAfterCancel(ctx context.Context, taskID uint64) {
	var t model.Task
	if err := db.DB.WithContext(ctx).Select("id", "upstream_task_id").First(&t, taskID).Error; err != nil {
		return
	}
	extra := withRecheckWindow(ctx, &t, nil)
	if len(extra) == 0 {
		return
	}
	if err := db.DB.WithContext(ctx).Model(&model.Task{}).Where("id = ?", taskID).Updates(extra).Error; err != nil {
		logger.L().Warn("取消后开复查窗口失败（该单的上游产物可能无法追回）",
			zap.Uint64("task_id", taskID), zap.Error(err))
	}
}

// RetryReport 是重试结果的摘要（供控制器写审计）。
//
// 为什么要回传而不是在服务层直接写审计：admin_audit 的写入依赖「谁在操作」（adminID），
// 服务层拿不到；而且审计动作枚举只允许控制器使用（见 service/audit 的权威清单）。
type RetryReport struct {
	TaskID uint64
	// Resnapshot 为 true 表示本次重试**按当前价目重新快照**，且价目与创建时不同。
	Resnapshot bool
	// BeforeFrozen / AfterFrozen 是重快照前后的预扣额（Resnapshot=false 时两者相同）。
	BeforeFrozen int64
	AfterFrozen  int64
}

// Retry 重试失败/超时任务（§4.7.3，管理台）：仅 failed（kind=video 失败 / kind=timeout 超时）可重试，
// 其余状态（queued/running/succeeded/expired/canceled）一律 ErrNotRetryable（控制器映射 409，重复重试幂等）。
// 流程：CAS failed→queued 抢占重试权 → 重新 Freeze（余额/KEY 额度不足则回滚状态且不动账）
// → 同步重新提交上游。必须同步重提交：轮询 Worker 跳过无上游任务 ID 的任务，只改状态不会自动接手（必然缺陷）。
func Retry(ctx context.Context, taskID uint64, scope Scope) (*RetryReport, error) {
	t, err := Get(ctx, taskID, scope)
	if err != nil {
		return nil, err
	}
	if t.Status != StatusFailed {
		return nil, ErrNotRetryable
	}
	// 重试必须能**完整复原**上游请求，否则会出现「按素材计费、只发一段文本」的错账：
	//   - 含内联素材（data:）的任务：内联体不落库，重放必然丢素材；
	//   - v2 之前创建的任务：request_params 里只有 kind/sha256/size，没有链接与 type。
	// 两类都必须在 CAS 与重新冻结**之前**拦掉（否则会先占额度再退，白白制造资金波动）。
	p := parseParams(t.RequestParams)
	if p.HasInline || (len(p.References) > 0 && len(p.InputRef) == 0) {
		return nil, fmt.Errorf("%w：该任务包含无法重放的素材（内联上传或旧版本创建），请重新提交", ErrNotRetryable)
	}
	// 原生参数（Ark 的 content[]）无法重放：params 只存平台规范字段，厂商原生体不在其中。
	// 把原始 body 落库会造出与 InputRef 并存的第二份请求真相源（同一件事两个出处），
	// 所以选择「禁重试」而不是「再存一份」——fail-closed 且没有歧义。
	//
	// 判据必须读 **tasks.subtask_kind 这一列**，不能读 params.SubKind：
	// 子协议是适配器在 SubmitTask 里回写、由 Submit 落库的，而 request_params 在
	// 任务行插入时就已序列化完毕 —— params 里的那个副本永远是空串（恒定放行）。
	// 是否存在"不可重放的子协议"由适配器声明（relay.UnreplayableSupplier），
	// 任务层硬比 "ark.native" 就是把这句知识复制一份，改适配器时必然漏改。
	if !relay.TaskReplayable(t.Platform, t.SubTaskKind) {
		return nil, fmt.Errorf("%w：该任务使用了厂商原生参数（content[]），无法重放，请重新提交", ErrNotRetryable)
	}
	// 模型下架校验（B4-3）：重试是**真实出站 + 真实上游成本**，不能对着一个已经下线的模型重放。
	//
	// 只查 tasks.model 字符串看不出「下架」——下架的方式是 models.enabled=false 或整行删除，
	// 两种都必须回定价目录才能发现。少了这道校验，运营下线一个高成本模型后，
	// 在途的失败任务仍能被反复重试，把下线的意图完全绕过。
	cat, err := pricing.Get()
	if err != nil {
		return nil, err
	}
	item := relay.FindModel(cat, t.Model)
	if item == nil {
		return nil, fmt.Errorf("%w：模型 %s 已不存在，无法重试", ErrNotRetryable, t.Model)
	}
	if !item.Enabled {
		return nil, fmt.Errorf("%w：模型 %s 已下架，无法重试", ErrNotRetryable, t.Model)
	}
	// 旧任务（升级前创建）没有 ref_video_seconds：直接重放会按 0 秒计费（少收）。
	// 只在「价目里参考视频非免费 + 素材里确有视频 + 不是再生成」时补探一次，仍在 CAS 与冻结之前。
	if err := ensureRetryRefVideoSeconds(ctx, t); err != nil {
		return nil, err
	}
	// CAS failed→queued 抢占重试权；未命中说明已被并发重试/推进 → 幂等拒绝。
	//
	// kind 必须写回**原模态**而不是恒写 "video"：图像/音乐任务重试一次就会变回 video，
	// 管理台详情抽屉的"常规"标签与排障分类全部错位（FailTimeout 会把 kind 改成 timeout，
	// 不在这儿复原就再也回不去了）。subtask_kind 一并清空，由重新提交回写新值。
	modality := t.Modality
	if modality == "" {
		modality = KindVideo
	}
	queued, err := cas(ctx, t.ID, []string{StatusFailed}, StatusQueued, retryResetFields(modality, time.Now().Add(TaskTimeout)))
	if err != nil {
		return nil, err
	}
	if !queued {
		return nil, ErrNotRetryable
	}

	// 旧会话必须先退掉，再冻结新会话。
	//
	// 失败路径的释放是独立事务，可能在 CAS 之后、Release 之前崩溃（或 DB 抖动），
	// 于是旧 usage 仍是 pending。此时直接 Freeze 会让用户被冻结**两份**钱，
	// 且旧的那份只能等回收任务 20 分钟后才退。
	//
	// 放在 CAS 之后：CAS 是并发重试的唯一互斥点，先释放再 CAS 失败会多造一次
	// 无谓的资金往返（虽然幂等）。释放失败必须中止 —— 否则就回到二次冻结。
	if _, err := billing.New(db.DB).ReleasePendingByTask(ctx, t.ID, 0, billing.SettleInput{
		CallKind:    billing.CallKindAsync,
		TaskID:      t.ID,
		StatusCode:  409,
		ErrorMsg:    "retry_superseded: 旧会话被重试取代，冻结退回",
		UsageSource: "none",
		Anomaly:     model.AnomalyReclaimedRetrySuperseded,
	}); err != nil {
		_ = revertRetry(ctx, t.ID, "重试失败：旧会话释放失败")
		return nil, err
	}

	group := usageGroupOf(ctx, t.UsageID)
	// 重新快照（B4-3）：**按当前价目**重算，而不是沿用创建时落库的 pricing_snapshot。
	//
	// 为什么必须重快照：重试可能发生在失败后的任意时刻（几秒到几小时），
	// 期间运营完全可能调价。沿用旧快照意味着「调价对失败任务无效」——
	// 涨价时平台少收，降价时用户多付，两头都是错账，且事后无法解释。
	// 分组倍率同理取当前值（用户可能被调整了分组）。
	//
	// 代价：用户可能被按新价重扣。这是可接受的——重试是运营的显式动作，
	// 且新价会随审计日志（pricing_resnapshot）留在案卷里。
	prevSnap, prevErr := snapshotOf(t)
	snap := relay.BuildSnapshot(item, relay.GroupDiscountOf(cat, group))
	resnapshot := prevErr != nil || !sameSnapshot(prevSnap, snap)
	// 智能时长校验（按**当前**价目）：原任务用 duration=-1 提交，而运营可能已经关掉了
	// 该模型的 allow_auto_duration。此时重放会把 -1 发给一个不接受它的上游，
	// 结果是必然 400 → 渠道健康被扣分 → 一条正常渠道被熔断。
	//
	// 不自动降级成"上限秒数"：那等于悄悄改扣款额（用户以为还是智能时长）。
	// 必须让运营重新提交，由用户自己决定具体秒数。
	if p.SecondsAuto && !billing.AllowsAutoDuration(snap.SpecPrice) {
		_ = revertRetry(ctx, t.ID, "重试失败：该模型已不支持智能时长")
		return nil, fmt.Errorf("%w：模型 %s 已不支持智能时长（allow_auto_duration 已关闭），请重新提交并指定秒数", ErrNotRetryable, t.Model)
	}
	beforeFrozen := t.Frozen
	amount, perr := billing.Estimate(snap, 0, 0, usageOf(t))
	if perr != nil {
		_ = revertRetry(ctx, t.ID, "重试失败："+perr.Error())
		return nil, perr
	}
	// amount==0 是「显式免费」（0=免费一等公民），放行；价目被删成 nil 时
	// Estimate 已在上面返回 ErrPriceMissing 拦截，不会走到这里。
	sess, err := billing.New(db.DB).Freeze(ctx, billing.FreezeInput{
		UserID: t.UserID, KeyID: t.KeyID, Model: t.Model, Modality: t.Modality, Group: group,
		Snapshot: snap, Amount: amount,
		// 重试也要落维度：否则重试出来的会话被回收时同样按 1 张兜底。
		Estimate: usageOf(t),
	})
	if err != nil {
		_ = revertRetry(ctx, t.ID, "重试冻结失败")
		return nil, err
	}
	// 切换到新计费会话（旧会话已终态）并记录新预扣额。
	// 同时回写 request_params：ensureRetryRefVideoSeconds 可能补上了参考视频秒数，
	// 不回写的话下一次结算（usageOf 读库）又会按 0 秒算（少收）。
	// pricing_snapshot 也必须回写：结算与展示全部读它，不写就等于「按新价冻结、按旧价结算」。
	if ok, err := cas(ctx, t.ID, []string{StatusQueued}, StatusQueued, map[string]any{
		"usage_id": sess.UsageID, "frozen": amount, "request_params": t.RequestParams,
		"pricing_snapshot": mustJSON(snap),
	}); err != nil || !ok {
		releaseSession(ctx, sess, 500, "重试会话挂载失败")
		_ = revertRetry(ctx, t.ID, "重试失败：会话挂载失败")
		if err != nil {
			return nil, err
		}
		// CAS 返回 false 是"任务在冻结窗口内已离开 queued"（用户取消／超时过期）。
		// 必须在这里停手：继续往下走会真实提交上游（平台成本白付），
		// 而且 tasks.usage_id 仍指向已释放的旧会话，与新会话互指不同行，对账无法复现。
		logger.L().Info("重试期间任务已离开队列，放弃本次重试",
			zap.Uint64("task_id", t.ID), zap.String("status_hint", "canceled/expired"))
		return nil, ErrNotRetryable
	}
	t.UsageID = sess.UsageID
	t.Frozen = amount
	// 重试会产生新的 usage 行：旧行保留（它的 task_id 仍指向本任务），新行也要绑定，
	// 否则重试后的那条记录在 usages 里查不到归属。
	if bindErr := billing.New(db.DB).BindTask(ctx, sess.UsageID, t.ID); bindErr != nil {
		logger.L().Warn("重试任务与调用记录绑定失败", zap.Uint64("task_id", t.ID),
			zap.Uint64("usage_id", sess.UsageID), zap.Error(bindErr))
	}
	if resnapshot {
		logger.L().Info("重试按当前价目重新快照",
			zap.Uint64("task_id", t.ID), zap.String("model", t.Model),
			zap.Int64("before_frozen", beforeFrozen), zap.Int64("after_frozen", amount))
	}

	candidates, err := relay.SelectCandidates(t.Model, group)
	if err != nil {
		releaseSession(ctx, sess, 503, "重试路由失败")
		_ = revertRetry(ctx, t.ID, "重试失败："+err.Error())
		return nil, err
	}
	// 重试只在**同一方言（AdapterID）**内换渠道。
	//
	// 原文重发是重试的核心：只有原样重发才不会丢字段。而原文里必然带着原厂商的
	// 私有键（`mask_url` / `output_format` / `watermark` …），换到别家方言时这些键
	// 要么是未知字段、要么语义不同 —— 上游回 400 的话，task.go 的调用方参数错分支
	// 会**整次中止并退款**（不是「换下一个候选」），也就是说一次跨方言重试会把
	// 整个重试打死。同方言换渠道（多半是同一上游的不同 key/出口）才是有意义的重试。
	//
	// 首次提交成功时已把平台写入 tasks.platform（running["platform"]），
	// 它为空的老行不做限制（那些行也没有 submit_body，本来就只能重建）。
	if p := strings.TrimSpace(t.Platform); p != "" {
		kept := candidates[:0]
		for _, c := range candidates {
			if c.AdapterID == p {
				kept = append(kept, c)
			}
		}
		candidates = kept
	}
	if len(candidates) == 0 {
		releaseSession(ctx, sess, 503, "重试无可用渠道")
		_ = revertRetry(ctx, t.ID, "重试失败：无可用渠道")
		return nil, ErrNoChannel
	}

	report := &RetryReport{TaskID: t.ID, Resnapshot: resnapshot, BeforeFrozen: beforeFrozen, AfterFrozen: amount}

	// 上游同步重提交：直接重发 tasks.submit_body（提交时归一后的原文）。
	//
	// 原文重发意味着跨厂商重试会把 A 厂商的私有键送到 B 厂商 —— 这是「透传」的
	// 固有代价，且首次提交同样存在。要让重试只在同一方言内换渠道，
	// 由候选筛选负责（见上面的 AdapterID 过滤）。
	kind := p.Kind
	// 重试是否允许「智能时长」由当前价目决定（与首次提交同一判据、同一快照）。
	allowsAuto := billing.AllowsAutoDuration(snap.SpecPrice)
	var lastErr string
	// 与 Submit 同口径：区分「根本没打出去（限流）」与「上游真的失败」。
	limitedOnly := 0
	reachedUpstream := 0
	// 重放同样是真实出站：不留出站报文的话，「重试打到哪个渠道、发了什么」
	// 在详情页里永远是空的（提交时的记录只覆盖第一次尝试）。
	tap := &submitBodyTap{}
	for _, cand := range candidates {
		// 重试的候选已被限定为「首次受理这条任务的那个适配器」，端点能力在首次提交时
		// 已经证明过，所以这里只要求「该适配器还能做异步」（key 为空）。
		if !relay.TaskEndpointSupported(cand.AdapterID, "") {
			lastErr = fmt.Sprintf("渠道未声明 %s 异步能力，跳过：%s", modality, cand.AdapterID)
			continue
		}
		ta, ok := relay.GetTaskAdapter(cand.AdapterID)
		if !ok {
			lastErr = "适配器未实现异步任务能力：" + cand.AdapterID
			continue
		}
		ref, err := relay.PickKey(cand.Channel, nil)
		if err != nil {
			var cooling *relay.AllKeysCoolingError
			if errors.As(err, &cooling) && !cooling.Auth {
				limitedOnly++
			}
			lastErr = err.Error()
			continue
		}
		// 与 Submit 同口径计入渠道限流（P1-5）：重试提交也是真实出站。
		release, lerr := channellimit.Acquire(ctx, cand.Channel)
		if lerr != nil {
			limitedOnly++
			lastErr = lerr.Error()
			continue
		}
		// 蒙版持久化唯一来源仍是 submit_body：重试按当前原始规则抽取，并按候选适配器重注字段名。
		explicitMaskField := contract.ExplicitImageMaskField(db.DB, t.Model)
		body, maskURL, maskErr := relay.ExtractMask(replayedBody(t), explicitMaskField)
		if maskErr != nil {
			msg := maskErr.Error()
			releaseFrozen(ctx, t, 400, msg)
			_ = revertRetry(ctx, t.ID, msg)
			return nil, fmt.Errorf("%w：%s", ErrInvalidParam, msg)
		}
		submitReq := &relay.TaskSubmitRequest{
			UpstreamModel: cand.UpstreamModel, UpstreamModelExplicit: cand.UpstreamModelExplicit,
			ModelID: t.Model, Body: body, Kind: kind,
			MaskURL: maskURL, MaskField: modelcap.NormalizeImageMaskField(explicitMaskField),
			// 时长必须与首次提交同口径地显式告知适配器：原文里的 seconds 是客户端写的，
			// 而「用户没写秒数」的两种分支（智能时长 -1 / 不下发）原文里根本没有。
			AutoDuration: p.SecondsAuto && allowsAuto,
			OmitDuration: p.SecondsAuto && !allowsAuto,
			Seconds:      p.Seconds,
		}
		reachedUpstream++
		upstreamID, err := func() (string, error) {
			defer release()
			return relay.SubmitTaskOf(netguard.WithBodyTap(ctx, tap), cand.AdapterID, ta,
				relay.ChannelConfigFor(cand.Channel, ref.Key), submitReq)
		}()
		persistUpstreamIO(ctx, t.UsageID, t.UserID, tap)
		if err != nil {
			// 与 Submit 同口径：提交阶段的失败要进渠道健康，否则一条提交必挂的渠道
			// 会因为「重试每次都先撞它一次」而持续浪费每一次重试。
			relay.RecordChannelAttempt(cand.Channel, ref, err)
			if errors.Is(err, relay.ErrCallerParam) {
				msg := truncate(relay.RedactUpstream(err.Error(), cand.Channel, ref.Key), 300)
				releaseFrozen(ctx, t, 400, msg)
				_ = revertRetry(ctx, t.ID, msg)
				return nil, fmt.Errorf("%w：%s", ErrInvalidParam, msg)
			}
			// 提交结果歧义：绝不换渠道重投（详见 Submit 里的同一段说明）。
			if relay.IsAmbiguousSubmit(err) {
				logger.L().Error("重试提交结果不确定，已停止换渠道重投并全额退款",
					zap.Bool("submit_ambiguous", true),
					zap.Uint64("task_id", t.ID), zap.Uint64("channel_id", cand.Channel.ID),
					zap.String("adapter", cand.AdapterID), zap.String("model", t.Model),
					zap.Error(err))
				msg := "上游提交结果不确定（可能已受理），为避免重复计费未自动重试"
				releaseFrozenMarked(ctx, t, 504, msg, "submit_ambiguous")
				_ = revertRetry(ctx, t.ID, msg)
				return nil, fmt.Errorf("%w：%s", ErrUpstreamSubmit, msg)
			}
			lastErr = relay.RedactUpstream(err.Error(), cand.Channel, ref.Key)
			continue
		}
		// 与首次提交同一契约：空任务号必须当失败（否则任务永远不被轮询选中）。
		if strings.TrimSpace(upstreamID) == "" {
			lastErr = "适配器未返回上游任务号：" + cand.AdapterID
			logger.L().Error("重试提交成功但未返回上游任务号",
				zap.Bool("empty_upstream_id", true),
				zap.Uint64("task_id", t.ID), zap.Uint64("channel_id", cand.Channel.ID),
				zap.String("adapter", cand.AdapterID))
			continue
		}
		running := map[string]any{
			"channel_id":       cand.Channel.ID,
			"platform":         cand.AdapterID,
			"upstream_task_id": upstreamID,
		}
		// 重试换渠道可能换了子协议（同模型不同上游实现），必须跟着回写，否则轮询查错端点。
		if sk := strings.TrimSpace(submitReq.SubKind); sk != "" {
			running["subtask_kind"] = sk
		}
		if ok, err := cas(ctx, t.ID, []string{StatusQueued}, StatusRunning, running); err != nil || !ok {
			// 状态被并发推进：释放刚建的会话，避免资金悬挂。
			releaseFrozen(ctx, t, 502, "重试提交后状态已变更")
			return nil, ErrNotRetryable
		}
		return report, nil
	}

	// 全部候选提交失败：全额释放新会话 + CAS failed（任务行保留可追溯，且仍可再次重试）。
	// 分档与 Submit 一致：纯粹被限流拦下 → 429，其余 → 502。
	if reachedUpstream == 0 && limitedOnly > 0 {
		releaseFrozen(ctx, t, 429, "渠道限流："+lastErr)
		_ = revertRetry(ctx, t.ID, "渠道限流："+lastErr)
		return nil, fmt.Errorf("%w：%s", ErrRateLimited, lastErr)
	}
	releaseFrozen(ctx, t, 502, "上游提交失败："+lastErr)
	_ = revertRetry(ctx, t.ID, "上游提交失败："+lastErr)
	return nil, fmt.Errorf("%w：%s", ErrUpstreamSubmit, lastErr)
}

// sameSnapshot 判断两份计费快照是否等价（用于识别「重试期间价目是否变过」）。
//
// 比较的是**序列化后字节**：快照是纯数据结构（含 json.RawMessage 的价目原文），
// 逐字段比较既写不全也容易在新增字段时漏比。序列化失败按「不等价」处理——
// 宁可多报一次 resnapshot 审计，也不能漏报一次调价。
func sameSnapshot(a, b billing.Snapshot) bool {
	ab, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(ab, bb)
}

// ensureRetryRefVideoSeconds 为「升级前创建的任务」补上参考视频秒数（就地改写 t.RequestParams）。
//
// 为什么必须在 Retry 里做：重放不重新解析请求体，usageOf(t) 只读落库的 seconds 快照。
// 旧任务没有该字段 → 结算按 0 秒 → 少收。失败一律 ErrNotRetryable（用户并没有在传参，
// 报 400「参数不合法」会把责任指错人）。
func ensureRetryRefVideoSeconds(ctx context.Context, t *model.Task) error {
	p := parseParams(t.RequestParams)
	if p.RefVideoSeconds > 0 || p.Kind == KindRegeneration {
		return nil
	}
	urls := videoRefURLs(p)
	if len(urls) == 0 {
		return nil
	}
	snap, err := snapshotOf(t)
	if err != nil {
		return fmt.Errorf("%w：%s", ErrNotRetryable, err)
	}
	if !billing.RefVideoBillable(snap.SpecPrice) {
		return nil // 参考视频免费，秒数不影响金额
	}
	secs, perr := mediaprobe.Batch(ctx, urls)
	if perr != nil {
		logger.L().Warn("重试补探参考视频时长失败",
			zap.Bool("media_probe_failed", true), zap.Error(perr))
		return fmt.Errorf("%w：该任务缺少参考视频时长且无法重新读取，请重新提交", ErrNotRetryable)
	}
	var total int64
	for _, u := range urls {
		total += secs[u]
	}
	if total > billing.MaxVideoSeconds {
		total = billing.MaxVideoSeconds
	}
	p.RefVideoSeconds = total
	t.RequestParams = mustJSON(p)
	return nil
}

// revertRetry 把重试抢占的 queued 回滚为 failed（冻结/路由/提交失败路径，不动账）。
func revertRetry(ctx context.Context, id uint64, reason string) error {
	_, err := cas(ctx, id, []string{StatusQueued}, StatusFailed, map[string]any{"error_msg": sanitizeReason(reason)})
	return err
}

// usageGroupOf 读回原计费会话的分组（tasks 表未存 group；读不到时回落 default）。
func usageGroupOf(ctx context.Context, usageID uint64) string {
	var us model.Usage
	if err := db.DB.WithContext(ctx).First(&us, usageID).Error; err != nil || strings.TrimSpace(us.Group) == "" {
		return "default"
	}
	return us.Group
}

// replayedBody 返回重试时要重发的请求体。
//
// **原文重发**：tasks.submit_body 存的是提交时归一后、真正发往上游的那份报文，
// 重试把它原样取出即可。适配器会用 req.UpstreamModel 覆盖 model、用
// req.Seconds / AutoDuration / OmitDuration 决定时长，所以这两类「平台决定项」
// 不需要在这里改写 —— 交给唯一的那一处去改，重试与首次提交才不会分叉。
//
// 改造前的做法是「按 request_params 快照重建」（imageReplay / videoReplay /
// audioReplay 三个函数，约 120 行）：重建必然丢字段 —— 客户端的 output_format、
// 厂商新增参数、音乐任务的 lyrics 全都消失，于是重试成为一个容易 400、
// 且产出与首次不同的动作。三个函数与它们依赖的 params.Vendor 一并删除。
//
// 两种例外仍需单独处理：
//   - submit_body 为空：本列上线前创建的行，没有原文可发，返回 "{}" 让适配器
//     按它自己的默认值组装（会失败，但那是一条「数据缺失」的明确错误，
//     比用一份猜出来的报文去赌上游行为要好）；
//   - 再生成：客户端的 source_task_id 是**平台**任务号，上游要的是它自己的单号，
//     这个替换只发生在服务端（params.SourceUpstream），原文里没有。
func replayedBody(t *model.Task) []byte {
	p := parseParams(t.RequestParams)
	// 再生成的重放体与生成完全不同：只有 model / source_task_id / resolution。
	// 缺少 SourceUpstream 时不能瞎拼（会重放成一次「无源再生成」并 400）。
	// 注意：applyRegeneration 只接受 metaso 源任务，本期多米不支持再生成。
	if p.Kind == KindRegeneration {
		m := map[string]any{"model": t.Model, "resolution": p.Resolution}
		if p.SourceUpstream != "" {
			m["source_task_id"] = p.SourceUpstream
		}
		if len(p.InputRef) > 0 {
			m["input_reference"] = replayRefs(p.InputRef)
		}
		return marshalBody(m)
	}
	if len(t.SubmitBody) == 0 {
		return []byte("{}")
	}
	return []byte(t.SubmitBody)
}

// replayRefs 把素材摘要还原成 input_reference 数组（首帧/尾帧与普通参考图都走 image_url）。
// 只服务再生成的重放：普通任务直接重发原文，不需要重建素材。
func replayRefs(refs []InputRefSummary) []any {
	out := make([]any, 0, len(refs))
	for _, r := range refs {
		field := "image_url"
		switch r.Type {
		case "audio":
			field = "audio_url"
		case "video", "base_video":
			field = "video_url"
		}
		out = append(out, map[string]any{"type": r.Type, field: r.URL})
	}
	return out
}

// marshalBody 序列化重放体（失败时给 "{}"，让适配器报出真实原因而不是空指针）。
func marshalBody(m map[string]any) []byte {
	b, err := json.Marshal(m)
	if err != nil {
		return []byte("{}")
	}
	return b
}

// Succeed 结算成功任务（§4.7.2）：产物转存（best-effort）→ 账务先行（Settle）→ CAS succeeded。
//
// 入参是整个 TaskStatus 而不是单个链接：图像一次出多张、音乐一次出两首，
// 只传一个 URL 会让其余产物永久丢失（上游链接是短效的，事后补不回来）。
// 产物本身不落上游链接，对外只暴露 GET /v1/tasks/{id}/artifacts/{index}/content。
//
// 会话已终态（迟到结果）时跳过账务，仅推进状态；结算失败则保持 running，交由超时兜底释放。
//
// 注意本函数是**正常路径**（起点 queued/running，先记账后 CAS）。
// 迟到路径走 SucceedLate，那里顺序相反，原因见 settleLate 的注释。
func Succeed(ctx context.Context, t *model.Task, st *relay.TaskStatus) error {
	return succeedWith(ctx, t, st, advanceFrom, false)
}

// SucceedLate 是「任务已判失败/超时、上游其实成功了」的收尾（W1 终态复查窗口）。
//
// 与 Succeed 共用全部产物转存逻辑，只在两处不同：
//  1. CAS 起点是 lateFrom（expired/failed），与 advanceFrom 不相交；
//  2. **先 CAS 后记账**（资金安全的取舍，见 settleLate）。
//
// 已经进入 succeeded 的任务不会走这里（lateFrom 不含它），
// 所以「正常成功」与「迟到成功」在状态机上只有一个出口，不会彼此覆盖。
func SucceedLate(ctx context.Context, t *model.Task, st *relay.TaskStatus) error {
	return succeedWith(ctx, t, st, lateFrom, true)
}

// Fail 任务失败：CAS failed + 全额释放（E3 异步退款；迟到结果不结算不退款）。
func Fail(ctx context.Context, t *model.Task, reason string) error {
	return failWith(ctx, t, 502, reason)
}

// FailTimeout 轮询网络失败超限：CAS failed(kind=timeout) + 全额释放（§4.7.3）。
//
// 开复查窗口：这类任务的典型成因是「上游响应慢/连接抖动」，
// 而上游那边很可能已经出图了。没有窗口，产物和钱一起丢。
func FailTimeout(ctx context.Context, t *model.Task, reason string) error {
	extra := withRecheckWindow(ctx, t, map[string]any{
		"error_msg": sanitizeReason(reason), "kind": KindTimeout,
	})
	updated, err := cas(ctx, t.ID, advanceFrom, StatusFailed, extra)
	if err != nil {
		return err
	}
	if !updated {
		return nil
	}
	releaseFrozen(ctx, t, 504, reason)
	return nil
}

// FailOrphanSubmit 回收「冻结成功但从未拿到上游任务号」的任务（B4-1）。
//
// 与 FailTimeout 的唯一区别在 CAS 条件：**多带 `COALESCE(upstream_task_id,”) = ”`**。
//
// 为什么这个附加条件不可省：调用方先 SELECT 出「queued 且无上游号」的候选，
// 再逐条推进。两步之间提交线程完全可能刚好 CAS 到 running 并写上上游任务号——
// 那条任务此刻正在上游真实生成。只判 status 的 CAS 会把它判失败并全额退款：
// 上游钱照付、产物丢弃、用户以为失败了。带上上游号条件后，这种情况命中 0 行、静默跳过。
func FailOrphanSubmit(ctx context.Context, t *model.Task, reason string) error {
	res := db.DB.WithContext(ctx).Model(&model.Task{}).
		Where("id = ? AND status = ? AND COALESCE(upstream_task_id, '') = ''", t.ID, StatusQueued).
		Updates(map[string]any{
			"status": StatusFailed, "error_msg": sanitizeReason(reason), "kind": KindTimeout,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		// 已被提交线程接手（或已被别处推进）：不是异常，什么都不做。
		return nil
	}
	releaseFrozen(ctx, t, 504, reason)
	return nil
}

// Expire 超时未完成：CAS expired + 全额释放（§4.7.3）。
//
// 这条是复查窗口最主要的来源：平台侧 deadline 到了、上游还在跑，
// 几乎是「迟到成功」的定义。开窗后由 TaskRecheckJob 负责把产物捞回来并补收。
func Expire(ctx context.Context, t *model.Task) error {
	extra := withRecheckWindow(ctx, t, map[string]any{"error_msg": "任务超时未完成"})
	updated, err := cas(ctx, t.ID, advanceFrom, StatusExpired, extra)
	if err != nil {
		return err
	}
	if !updated {
		return nil
	}
	releaseFrozen(ctx, t, 504, "任务超时未完成")
	return nil
}

// failWith 是失败路径的公共实现（CAS failed + 全额释放）。
func failWith(ctx context.Context, t *model.Task, status int, reason string) error {
	return failWithAnomaly(ctx, t, status, reason, "")
}

// failWithAnomaly 是 failWith 的带对账标记版本（B4-2：submit_ambiguous）。
//
// anomaly 只在「本次真的把状态推到了 failed」时随释放一起落库；
// CAS 未命中说明状态已被别处推进（那次的释放会带上它自己的标记），此处不再重复写。
//
// 开复查窗口：本函数的两个调用方都会走到「上游可能已经建单」的场景
// （提交歧义 = 不知道受没受理；产物全失败 = 上游已经出图）。
// 无单号时 withRecheckWindow 返回原 extra，不会写窗口字段。
func failWithAnomaly(ctx context.Context, t *model.Task, status int, reason, anomaly string) error {
	extra := withRecheckWindow(ctx, t, map[string]any{"error_msg": sanitizeReason(reason)})
	updated, err := cas(ctx, t.ID, advanceFrom, StatusFailed, extra)
	if err != nil {
		return err
	}
	if !updated {
		return nil
	}
	releaseFrozenMarked(ctx, t, status, reason, anomaly)
	return nil
}

// releaseFrozen 全额释放预扣（资金 + KEY 额度回退）：会话已终态时静默跳过。
func releaseFrozen(ctx context.Context, t *model.Task, status int, reason string) {
	releaseFrozenMarked(ctx, t, status, reason, "")
}

// releaseFrozenMarked 是全量释放的实体（带 anomaly 透传）。
func releaseFrozenMarked(ctx context.Context, t *model.Task, status int, reason, anomaly string) {
	// 调用记录：上游错误原文（C1-R3）。
	//
	// 放在 Release **之前**：即便释放失败（DB 抖动），失败原因也已经留下 ——
	// 否则详情页只显示"已释放"，说不出为什么失败。
	// Patch=true：提交时已写过 req_raw，全量覆盖会把它清空。
	if t.UsageID > 0 {
		callio.Store(context.WithoutCancel(ctx), callio.Rec{
			UsageID: t.UsageID, UserID: t.UserID, Patch: true,
			RespError: []byte(sanitizeReason(reason)),
		})
	}
	// 统一走 ReleaseByUsageID：冻结额从账本反推，不依赖调用方手里的 Session。
	// released=false 表示这笔早已终态（已被结算/回收抢先）——幂等，无需告警。
	if _, err := billing.New(db.DB).ReleaseByUsageID(ctx, t.UsageID, billing.SettleInput{
		CallKind: billing.CallKindAsync, TaskID: t.ID,
		StatusCode: status, ChannelID: t.ChannelID, AdapterID: t.Platform,
		ErrorMsg: sanitizeReason(reason), UsageSource: "none", Anomaly: anomaly,
	}); err != nil {
		logger.L().Error("任务预扣释放失败（等待回收任务兜底）",
			zap.Bool("billing_release_failed", true),
			zap.Uint64("task_id", t.ID), zap.Uint64("usage_id", t.UsageID), zap.Error(err))
	}
}

// releaseSession 释放尚未落库任务的内存会话（提交失败路径）。
//
// 这是**唯一**允许直接用内存 Session 的释放路径：任务行还没建，
// 账本里除了 usage 之外没有任何可反查的锚点，而 sess 刚刚由 Freeze 返回（必然新鲜）。
func releaseSession(ctx context.Context, sess *billing.Session, status int, reason string) {
	if err := billing.New(db.DB).Release(ctx, sess, billing.SettleInput{
		// 任务行尚未落库，没有 task_id 可绑；CallKind 仍必填，否则会被记成 sync。
		CallKind:   billing.CallKindAsync,
		StatusCode: status, ErrorMsg: sanitizeReason(reason), UsageSource: "none",
	}); err != nil && !errors.Is(err, billing.ErrSessionClosed) {
		logger.L().Error("任务预扣释放失败（未落库路径）",
			zap.Bool("billing_release_failed", true),
			zap.Uint64("usage_id", sess.UsageID), zap.Error(err))
	}
}
