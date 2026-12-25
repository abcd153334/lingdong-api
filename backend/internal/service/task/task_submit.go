package task

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/mediaprobe"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/pkg/netguard"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/ssrf"
	"lingdong-api/internal/pkg/textx"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/apikey"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/callio"
	"lingdong-api/internal/service/channellimit"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/pricing"
)

// Submit 执行异步任务提交（§4.7.2）。
func Submit(ctx context.Context, in SubmitInput) (*model.Task, error) {
	if in.Key == nil || in.Req == nil {
		return nil, ErrInvalidParam
	}
	// 幂等键归一（B4-2）：非法值直接 400，不做「截断后使用」——截断会把两个不同的键
	// 变成同一个键，把两次**不同**的请求折叠成一次，用户会凭空丢失一个任务。
	idem, err := normalizeIdempotencyKey(in.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	// 幂等作用域必须带端点：同一个键打到不同端点不是「重试」。
	// 用入站端点（models.endpoints 写法）而不是 URL：别名（/v1/videos 与
	// /v1/video/generations）共享端点身份，否则同一端点换个别名就能再开一单。
	idemScope := strings.TrimSpace(in.EndpointKey)
	if idemScope == "" {
		idemScope = strings.TrimSpace(in.ExpectModality)
	}
	// 命中已有任务必须在**任何出站与冻结之前**返回：重复提交若先冻结再回滚，
	// 用户会看到余额先减后加（并发重试时甚至直接报「余额不足」），
	// 而这次请求本来只需要原样把上次的结果还给他。
	if idem != "" {
		if existing, ok := findByIdempotencyKey(ctx, in.Key.ID, idemScope, idem); ok {
			logger.L().Info("重复提交命中幂等键，返回首次创建的任务",
				zap.Uint64("task_id", existing.ID), zap.Uint64("key_id", in.Key.ID),
				zap.String("idempotency_key", idem), zap.String("status", existing.Status))
			return existing, nil
		}
	}
	// 再生成：把平台任务号换成上游任务号、并按源视频时长确定计费秒数。
	// 必须在 SSRF 校验与计费之前：缺 min 秒数会让 Estimate 按 0 秒冻结（等于白送）。
	if in.Req.Params.Kind == KindRegeneration {
		if err := applyRegeneration(ctx, in); err != nil {
			return nil, err
		}
	}
	// 素材链接做 DNS 解析后的公网校验（防 DNS rebinding；S8 补全 §⑨ R4）。
	//
	// 只校验 remote 档：data: 是内联体（不出网），asset:// 是上游素材库 ID（不是 URL，
	// 由上游自己解析）—— 把这两档一起送进 URL 校验，asset:// 素材会被判成"非法链接"。
	for _, link := range in.Req.links {
		if refLinkScheme(link) != "remote" {
			continue
		}
		if err := ssrf.ValidatePublicURLResolved(ctx, link); err != nil {
			return nil, ErrReferenceInvalid
		}
	}
	// 蒙版：按模型原始规则的显式字段抽取别名（未配置时兼容 mask_url/mask），
	// 出站具体键名在候选循环内按 cand.AdapterID 解析；落库原文保留在 tasks.submit_body。
	explicitMaskField := contract.ExplicitImageMaskField(db.DB, in.Req.Model)
	maskBody, maskURL, maskErr := relay.ExtractMask(in.Req.Body, explicitMaskField)
	if maskErr != nil {
		return nil, fmt.Errorf("%w：%s", ErrInvalidParam, maskErr.Error())
	}
	in.Req.MaskURL = maskURL
	if err := validateMaskURL(ctx, maskURL); err != nil {
		return nil, err
	}
	cat, err := pricing.Get()
	if err != nil {
		return nil, err
	}
	item := relay.FindModel(cat, in.Req.Model)
	if item == nil || !item.Enabled {
		return nil, ErrModelNotFound
	}
	modality := item.Modality
	if modality == "" {
		modality = "video"
	}
	// 模态闸门（P0-02）：入口声明的模态必须与模型一致。
	// 兜底默认值是给「存量 modality 为空的视频模型」用的，不能拿它替代校验。
	if want := strings.TrimSpace(in.ExpectModality); want != "" && modality != want {
		return nil, fmt.Errorf("%w：模型 %s 的模态是 %s，不能用于 %s 任务", ErrInvalidParam, in.Req.Model, modality, want)
	}
	if !apikey.AllowsModel(in.Key, in.Req.Model, modality) {
		if models := apikey.DecodeStrings(in.Key.ModelsAllowed); len(models) > 0 && !contains(models, in.Req.Model) {
			return nil, ErrModelNotAllowed
		}
		return nil, ErrModalityNotAllowed
	}

	priced, err := priceAndRoute(ctx, cat, in.Req, item, modality, in.Group, in.EndpointKey, false)
	if err != nil {
		return nil, err
	}
	group, snap, usage, amount := priced.group, priced.snapshot, priced.usage, priced.amount
	candidates := priced.candidates

	sess, err := billing.New(db.DB).Freeze(ctx, billing.FreezeInput{
		UserID: in.Key.UserID, KeyID: in.Key.ID, Model: in.Req.Model, Modality: modality, Group: group,
		IP: in.IP, RequestID: in.RequestID, Snapshot: snap, Amount: amount,
		// 计费维度随冻结一起落库：回收/补结只有这一行可读（见 FreezeInput.Estimate）。
		Estimate: usage,
		// 异步任务的耗时口径是「提交 → 终态」（含排队），起点只能是提交时刻。
		StartedAt: time.Now(), CallKind: billing.CallKindAsync,
	})
	if err != nil {
		return nil, err
	}

	deadline := time.Now().Add(TaskTimeout)
	row := &model.Task{
		UserID: in.Key.UserID, KeyID: in.Key.ID, UsageID: sess.UsageID,
		Model: in.Req.Model, Modality: modality, Status: StatusQueued, Kind: modality,
		RequestParams: mustJSON(in.Req.Params), PricingSnapshot: mustJSON(snap),
		// 落库存的是**归一后、发上游前**的原文：重试时原样重发，
		// 未声明的字段（output_format / 厂商私有键 / music lyrics）不会再被重建吞掉。
		SubmitBody: model.JSON(in.Req.Body),
		Frozen:     amount, DeadlineAt: &deadline, IdempotencyKey: idem,
		IdempotencyEndpoint: idemScope,
	}
	if err := db.DB.WithContext(ctx).Create(row).Error; err != nil {
		// 并发重复提交：两个请求都通过了上面的「查不到」，唯一索引只会放行一个。
		// 输的那一方必须释放自己刚冻结的额度，并把赢家的任务行原样返回，
		// 否则客户端会同时收到「余额被扣」和「提交失败」两个结论。
		if idem != "" && pgerr.IsUnique(err) {
			releaseSession(ctx, sess, 409, "重复提交（幂等键冲突）")
			if existing, ok := findByIdempotencyKey(ctx, in.Key.ID, idemScope, idem); ok {
				logger.L().Info("并发重复提交，返回首次创建的任务",
					zap.Uint64("task_id", existing.ID), zap.String("idempotency_key", idem))
				return existing, nil
			}
		}
		releaseSession(ctx, sess, 500, "任务落库失败")
		return nil, err
	}
	// 反向锚点：usages 只有 task_id 才能在 tasks 被保留策略物理删除后仍说清「属于哪个任务」。
	// 绑定失败不影响业务（tasks.usage_id 仍是真相源），只 Warn。
	if err := billing.New(db.DB).BindTask(ctx, sess.UsageID, row.ID); err != nil {
		logger.L().Warn("任务与调用记录绑定失败", zap.Uint64("task_id", row.ID),
			zap.Uint64("usage_id", sess.UsageID), zap.Error(err))
	}

	// 调用记录：请求参数（C1-R3）。
	//
	// 同步写而不是丢给后台协程：用户提交完立刻打开「调用记录」是常态，
	// 异步补写会让那一瞬间看到"未采集"，而这恰恰是排障的第一现场。
	// WithoutCancel：客户端拿到 202 就断开时请求 ctx 已取消，直接用它写库会静默失败。
	if len(in.RawBody) > 0 {
		callio.Store(context.WithoutCancel(ctx), callio.Rec{
			UsageID: sess.UsageID, UserID: in.Key.UserID,
			ReqRaw: in.RawBody, ReqSource: in.ReqSource,
		})
	}

	// 上游提交：候选按优先级顺序 failover；成功后 CAS queued→running 并落 upstream_task_id。
	var lastErr string
	// limitedOnly 统计「一次上游都没打出去、纯粹被限流/全冷却拦下」的候选数（P1-5）。
	// 终局要用它区分 429 与 502：502 会让客户端以为平台崩了立刻重试，把限流打成雪崩。
	limitedOnly := 0
	reachedUpstream := 0
	// configOnly 统计「适配器在本地就判定配置错误、零出站」的候选数。
	//
	// 终局必须单独分档：这类失败是平台的配置问题（模型未登记、协议被开关关闭），
	// 不是上游故障。归到「上游提交失败」会让 SDK 按 5xx 语义重试，也会让运维
	// 去查上游状态页 —— 而真正要看的是渠道 adapter_options 与模型绑定。
	configOnly := 0
	// 出站报文采集器：一次任务可能 failover 多次，tap 记最后一次尝试并累加次数。
	tap := &submitBodyTap{}
	for _, cand := range candidates {
		// 能力按**端点**判定：只做视频的渠道不该接下音乐任务 —— 提示词会被打到视频端点，
		// 报错是 502 且与真实原因无关。EndpointKey 为空（重试路径）时只要求「能做异步」。
		if !relay.TaskEndpointSupported(cand.AdapterID, in.EndpointKey) {
			lastErr = fmt.Sprintf("渠道适配器不承接端点 %s，跳过：%s", endpointLabelOf(in.EndpointKey, modality), cand.AdapterID)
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
		// 渠道限流（P1-5）：视频提交同样是真实出站，必须计入 rpm 与并发。
		// 提交是短请求，占并发槽是合理的；长时间占用的是轮询，它走 AcquireRPM。
		release, lerr := channellimit.Acquire(ctx, cand.Channel)
		if lerr != nil {
			limitedOnly++
			lastErr = lerr.Error()
			continue
		}
		allowsAuto := billing.AllowsAutoDuration(snap.SpecPrice)
		submitReq := &relay.TaskSubmitRequest{
			UpstreamModel: cand.UpstreamModel, ModelID: in.Req.Model,
			Body: maskBody, Kind: in.Req.Params.Kind,
			MaskURL: in.Req.MaskURL, MaskField: modelcap.ResolveImageMaskField(explicitMaskField, cand.AdapterID),
			// 时长由平台显式告知适配器（不让它从 body 猜：body 里可能同时有
			// seconds 与 duration，猜哪一个是不可判定的）。三种状态：
			//   - 用户写了秒数 → 下发该秒数；
			//   - 用户没写、模型声明支持智能时长 → 下发 -1（AutoDuration）；
			//   - 用户没写、模型不认 -1 → **不下发时长**，由上游用自己的默认值
			//     （OmitDuration）。绝不能补一个"猜的"秒数：那会让用户拿到他没要的时长。
			AutoDuration: in.Req.Params.SecondsAuto && allowsAuto,
			OmitDuration: in.Req.Params.SecondsAuto && !allowsAuto,
			// 归一后的秒数是计费基准的同一份数据：适配器直接用它，
			// 不再从 body 里猜（body 在重放时可能是 duration:-1）。
			Seconds: in.Req.Params.Seconds,
			// 入站端点由平台给：适配器据此判断"这次该打哪个上游端点"，
			// 不按模型模态猜（同一适配器可能同时承接视频/图像/音乐）。
			EndpointKey: in.EndpointKey,
		}
		reachedUpstream++
		upstreamID, err := func() (string, error) {
			defer release()
			// tap 挂在 ctx 上：适配器的 client 从 req.Context() 取它，
			// 不消费请求体（读 GetBody，不改 req.Body）。
			return relay.SubmitTaskOf(netguard.WithBodyTap(ctx, tap), cand.AdapterID, ta,
				relay.ChannelConfigFor(cand.Channel, ref.Key), submitReq)
		}()
		// 每次尝试后补写一次（同一条 usage 的 upsert，最后一次为准）。
		persistUpstreamIO(ctx, sess.UsageID, in.Key.UserID, tap)
		if err != nil {
			// 归属记录（B4-5）：提交阶段的失败此前完全不影响渠道健康 —— 一条一直在
			// 提交阶段超时/5xx 的渠道永远不会被熔断，每个任务都先撞它一次再换渠道。
			relay.RecordChannelAttempt(cand.Channel, ref, err)
			// 平台配置错误（适配器本地拒绝、零出站）：换渠道**可能**有用
			// （不同渠道的 model_overrides 不同），所以继续 failover，不能像
			// 调用方参数错那样直接终止；但要单独计数并在终局改口径。
			var cfgErr *relay.ConfigError
			if errors.As(err, &cfgErr) {
				configOnly++
				logger.L().Error("渠道配置错误，任务未出网（继续换下一渠道）",
					zap.Uint64("task_id", row.ID),
					zap.Uint64("channel_id", cand.Channel.ID),
					zap.String("adapter", cand.AdapterID),
					zap.String("model", in.Req.Model),
					zap.Error(cfgErr))
			}
			// 调用方参数错：换候选没有意义（每个渠道都会拒绝同一份参数），
			// 而且会把「用户的锅」变成 502「上游提交失败」——直接 400 并带回原因。
			if errors.Is(err, relay.ErrCallerParam) {
				// 与同步链路走同一个出口：取 Msg（剥掉包装前缀）+ 脱敏 + 按字符截断。
				msg := relay.CallerMessageOf(err, cand.Channel, ref.Key)
				_ = failWith(ctx, row, 400, msg)
				row.Status = StatusFailed
				row.ErrorMsg = sanitizeReason(msg)
				return nil, fmt.Errorf("%w：%s", ErrInvalidParam, msg)
			}
			// 提交结果歧义（B4-2）：超时/连接重置/5xx 且响应体为空 —— 上游可能**已经建单**。
			//
			// 这时换下一个渠道重投是纯亏损：上游多跑一次真实生成，平台只收一次钱，
			// 而且多出来的那个任务再也无人查询（产物白扔、成本照付）。
			// 因此必须停止 failover：全额退款 + 打上 submit_ambiguous 标记供对账。
			// 客户端可以用同一个幂等键重试：真建成了就能拿回那单，没建成才会真正新建。
			if relay.IsAmbiguousSubmit(err) {
				logger.L().Error("上游提交结果不确定，已停止换渠道重投并全额退款",
					zap.Bool("submit_ambiguous", true),
					zap.Uint64("task_id", row.ID), zap.Uint64("channel_id", cand.Channel.ID),
					zap.String("adapter", cand.AdapterID), zap.String("model", in.Req.Model),
					zap.Error(err))
				msg := "上游提交结果不确定（可能已受理），为避免重复计费未自动重试；请用同一幂等键重试"
				_ = failWithAnomaly(ctx, row, 504, msg, "submit_ambiguous")
				row.Status = StatusFailed
				row.ErrorMsg = sanitizeReason(msg)
				return nil, fmt.Errorf("%w：%s", ErrUpstreamSubmit, msg)
			}
			// 换渠道前就脱敏：上游报错体常回显主机名与 key，一旦原样带进下一轮循环，
			// 最终的 lastErr 会落进 tasks.error_msg（门户可见）。
			lastErr = relay.RedactUpstream(err.Error(), cand.Channel, ref.Key)
			continue
		}
		// 契约：提交成功必须带回上游任务号（见 relay.TaskAdapter.SubmitTask）。
		//
		// 空串会让这条任务永远不被轮询选中（查询条件要求 upstream_task_id 非空），
		// 15 分钟后被 orphan 回收判失败退款 —— 而上游可能已经建单：纯平台损失。
		// 按「渠道配置错误」分档（继续换渠道，终局文案点名适配器），与适配器
		// 本地拒绝走同一条终局，运维一眼能看出该查适配器而不是上游。
		if strings.TrimSpace(upstreamID) == "" {
			configOnly++
			lastErr = "适配器未返回上游任务号：" + cand.AdapterID
			logger.L().Error("适配器提交成功但未返回上游任务号，视为配置错误",
				zap.Bool("empty_upstream_id", true),
				zap.Uint64("task_id", row.ID), zap.Uint64("channel_id", cand.Channel.ID),
				zap.String("adapter", cand.AdapterID), zap.String("model", in.Req.Model))
			continue
		}
		extra := map[string]any{
			"channel_id":       cand.Channel.ID,
			"platform":         cand.AdapterID,
			"upstream_task_id": upstreamID,
		} // 适配器回写的「非致命事实」：只留痕，不改变任何行为。
		//
		// 必须在 CAS **之前**：取消/竞态路径同样需要这条证据 ——
		// 它记录的是一次「按 body 计费、可能按提示词交付」的调用，
		// 且 usages 行此时已经存在（appendUsageAnomaly 只加列，不改状态）。
		if len(submitReq.Notes) > 0 {
			for _, note := range submitReq.Notes {
				logger.L().Warn("视频请求的提示词里带了计价参数，平台只按 body 计费",
					zap.Bool("weak_param_pricing_conflict", true),
					zap.String("note", note),
					zap.Uint64("task_id", row.ID), zap.Uint64("channel_id", cand.Channel.ID),
					zap.String("model", in.Req.Model))
			}
			appendUsageAnomaly(ctx, row.UsageID, model.AnomalyWeakParamPricingConflict)
		}
		// 子协议标记必须落库：轮询是另一次调用，没有它多路径协议必然查错端点。
		// 只在非空时写，保证单路径适配器的 tasks 行与改造前逐字节一致。
		//
		// 只写**列**（tasks.subtask_kind），不再回写 request_params 里的副本：
		// request_params 在任务行插入时就已序列化，此时改内存对象既落不了库，
		// 又会让人误以为「params 里有子协议」（重试曾因此恒判可重放）。
		if sk := strings.TrimSpace(submitReq.SubKind); sk != "" {
			extra["subtask_kind"] = sk
			row.SubTaskKind = sk
		}
		ok, casErr := cas(ctx, row.ID, []string{StatusQueued}, StatusRunning, extra)
		if casErr == nil && ok {
			row.ChannelID = cand.Channel.ID
			row.Platform = cand.AdapterID
			row.UpstreamTaskID = upstreamID
			row.Status = StatusRunning
			return row, nil
		}
		// CAS 失败 = 状态在提交期间被别人推进了，最典型的是用户点了取消
		// （Cancel 只认 queued，而提交期间任务恰好还是 queued）。
		//
		// 此时上游**已经建单**，但平台已经退款：这是一笔纯粹的平台损失，
		// 必须留痕（cancel_race），否则只能在月底对账时发现「上游成本 > 平台收入」而查不出原因。
		// 返回值也要如实反映终态：否则客户端拿到 202 running，之后永远查不到这个任务。
		if st, serr := currentStatus(ctx, row.ID); serr == nil && st == StatusCanceled {
			logger.L().Error("任务在提交期间被取消，上游已建单但平台已退款",
				zap.Bool("cancel_race", true),
				zap.Uint64("task_id", row.ID), zap.Uint64("usage_id", row.UsageID),
				zap.Uint64("channel_id", cand.Channel.ID), zap.String("adapter", cand.AdapterID),
				zap.String("upstream_task_id", upstreamID))
			appendUsageAnomaly(ctx, row.UsageID, "cancel_race")
			row.Status = StatusCanceled
			row.ErrorMsg = "任务已取消"
			return row, nil
		}
		if casErr != nil {
			logger.L().Warn("任务提交完成但状态推进失败", zap.Uint64("task_id", row.ID), zap.Error(casErr))
		}
		// 上游已经建单，但 CAS 没成功（状态被推进了，或 DB 抖动）。
		//
		// 单号必须**单独落库、且不依赖状态**：否则这条任务永远没有 upstream_task_id，
		// 轮询的 where 要求非空 → 永远不会被选中；15 分钟后 orphan 扫描（同样要求单号为空）
		// 把它判 failed 并全额退款 —— 而上游真的在生成并计费。这是纯平台损失，
		// 且能在月底「上游成本 > 平台收入」里体现却定位不到单。
		//
		// 条件带 COALESCE(...)='' ：不覆盖已经写进去的单号（并发路径只有一次真正建单）。
		patch := map[string]any{
			"upstream_task_id": upstreamID,
			"channel_id":       cand.Channel.ID,
			"platform":         cand.AdapterID,
		}
		if perr := db.DB.WithContext(ctx).Model(&model.Task{}).
			Where("id = ? AND COALESCE(upstream_task_id, '') = ''", row.ID).
			Updates(patch).Error; perr != nil {
			logger.L().Error("任务提交成功但单号落库失败（上游成本无法追回）",
				zap.Bool("submit_orphaned", true),
				zap.Uint64("task_id", row.ID), zap.Uint64("usage_id", row.UsageID),
				zap.String("upstream_task_id", upstreamID), zap.Error(perr))
		} else {
			logger.L().Error("任务提交成功但状态推进失败：已补记上游单号",
				zap.Bool("submit_orphaned", true),
				zap.Uint64("task_id", row.ID), zap.Uint64("usage_id", row.UsageID),
				zap.Uint64("channel_id", cand.Channel.ID), zap.String("adapter", cand.AdapterID),
				zap.String("upstream_task_id", upstreamID), zap.Error(casErr))
			// 只有任务已被推进到终态（usage 随之释放）时才追加标记：
			// 仍是 queued 的话，后面的 Release/Settle 会用本次结算的 anomaly 整列覆盖，
			// 写了也留不住，反而让人以为「标记已落库」。
			if st, serr := currentStatus(ctx, row.ID); serr == nil && st != StatusQueued {
				appendUsageAnomaly(ctx, row.UsageID, model.AnomalySubmitOrphaned)
			}
		}
		row.UpstreamTaskID = upstreamID
		row.ChannelID = cand.Channel.ID
		row.Platform = cand.AdapterID
		row.Status = StatusQueued
		return row, nil
	}

	// 全部候选提交失败：CAS failed + 全额释放（任务行已在库，可追溯）。
	//
	// 分档（P1-5/P1-3）：一次上游都没打出去、纯粹被渠道限流拦下 → 429。
	// 这不是「上游提交失败」，用户等几秒重来就能成功；报 502 会让 SDK 立刻重试，
	// 把渠道限流打成雪崩。
	if reachedUpstream == 0 && limitedOnly > 0 {
		msg := "渠道限流：" + lastErr
		_ = failWith(ctx, row, 429, msg)
		row.Status = StatusFailed
		row.ErrorMsg = sanitizeReason(msg)
		return nil, fmt.Errorf("%w：%s", ErrRateLimited, lastErr)
	}
	// 全部候选都因平台配置错误失败：文案必须说清楚是配置问题。
	//
	// 状态码保持 502（不动 controller/video.go 的映射与前端分支），但 error_msg
	// 会写进 tasks 详情（门户可见），用户与运维都能看到「未知的多米模型 xxx」
	// 而不是一句无从下手的「上游提交失败」。
	if reachedUpstream == 0 && configOnly > 0 {
		msg := "渠道配置错误（请联系管理员）：" + lastErr
		_ = failWith(ctx, row, 502, msg)
		row.Status = StatusFailed
		row.ErrorMsg = sanitizeReason(msg)
		return nil, fmt.Errorf("%w：%s", ErrUpstreamSubmit, lastErr)
	}
	_ = failWith(ctx, row, 502, "上游提交失败："+lastErr)
	row.Status = StatusFailed
	row.ErrorMsg = sanitizeReason("上游提交失败：" + lastErr)
	return nil, fmt.Errorf("%w：%s", ErrUpstreamSubmit, lastErr)
}

// maxIdempotencyKeyLen 是幂等键长度上限（与 tasks.idempotency_key 列宽一致）。
const maxIdempotencyKeyLen = 64

// normalizeIdempotencyKey 归一客户端幂等键（去首尾空白 + 长度 + 字符校验）。
//
// 只接受可见 ASCII，三个原因：
//  1. 幂等键进唯一索引，同形异码（NFC/NFD、全角/半角）会生成「看起来一样但字节不同」的键，
//     幂等静默失效——而这正是它要防的事故；
//  2. 幂等键会写日志，控制字符能伪造日志行；
//  3. 超长直接拒绝而不是截断：截断会把两个不同的键折叠成同一个，凭空吞掉一次提交。
func normalizeIdempotencyKey(raw string) (string, error) {
	// 灰度开关（LD_SUBMIT_IDEMPOTENT，默认开）：置 0 时**整体忽略**客户端幂等键，
	// 退回改造前的行为（每次提交都建新任务）。保留这个开关是为了在出现
	// 「客户端复用同一个键做不同请求」这类误用时能立刻止血，而不必回滚整批代码。
	if !submitIdempotentEnabled() {
		return "", nil
	}
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if len(v) > maxIdempotencyKeyLen {
		return "", fmt.Errorf("%w：Idempotency-Key 最长 %d 个字符（当前 %d）",
			ErrInvalidParam, maxIdempotencyKeyLen, len(v))
	}
	for i := 0; i < len(v); i++ {
		if c := v[i]; c < 0x20 || c > 0x7e {
			return "", fmt.Errorf("%w：Idempotency-Key 只能包含可见 ASCII 字符（字母/数字/连字符等）", ErrInvalidParam)
		}
	}
	return v, nil
}

// submitIdempotentEnabled 读取客户端幂等开关（LD_SUBMIT_IDEMPOTENT，默认开）。
//
// 每次调用都读 env（不缓存）：灰度/止血时改环境变量重启即可生效，
// 且单测里用 t.Setenv 就能精确控制这一条路径，不需要额外的注入点。
func submitIdempotentEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LD_SUBMIT_IDEMPOTENT"))) {
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

// findByIdempotencyKey 按「KEY + 端点 + 幂等键」查已有任务（未命中返回 false，不返回错误）。
//
// 查不到与查询失败都按未命中处理：宁可多建一单（有唯一索引兜底），
// 也不要因为一次读抖动把正常提交挡成 500。
//
// 历史行（endpoint=”）仍能被查到：条件写成「端点相等 或 旧行为只按 KEY+键」，
// 否则上线后第一次重试会绕过旧行、再建一单（那正是幂等键要防的事）。
func findByIdempotencyKey(ctx context.Context, keyID uint64, endpoint, idem string) (*model.Task, bool) {
	if keyID == 0 || idem == "" {
		return nil, false
	}
	var t model.Task
	q := db.DB.WithContext(ctx).Where("key_id = ? AND idempotency_key = ?", keyID, idem)
	if endpoint != "" {
		q = q.Where("(idempotency_endpoint = ? OR idempotency_endpoint = '')", endpoint)
	}
	if err := q.First(&t).Error; err != nil {
		return nil, false
	}
	return &t, true
}

// currentStatus 读取任务当前状态（只查一列，用于 CAS 失败后的归因）。
func currentStatus(ctx context.Context, id uint64) (string, error) {
	var row struct{ Status string }
	err := db.DB.WithContext(ctx).Model(&model.Task{}).
		Select("status").Where("id = ?", id).Take(&row).Error
	return row.Status, err
}

// appendUsageAnomaly 给**已关闭会话**的 usage 追加一个对账标记（B4-3 cancel_race 用）。
//
// 为什么不复用 billing.Settle 的 Anomaly 入参：这条路径上会话已经关闭
// （Cancel 已经释放过额度），再走 Settle 会被 ErrSessionClosed 拒绝，标记永远写不进去。
//
// 标记**前置**而不是追加：列宽 255，追加在极限情况下会被截断吃掉关键标记
// （历史缺陷：charge_capped 就被截断吃掉了）。已存在同一标记时不重复写。
func appendUsageAnomaly(ctx context.Context, usageID uint64, flag string) {
	flag = strings.TrimSpace(flag)
	if usageID == 0 || flag == "" {
		return
	}
	// 指标先于落库自增：落库失败也必须留下「这件事发生过」的证据（否则对账时只剩日志）。
	metrics.Inc(metrics.NameUsageAnomaly, "kind", flag)
	var us model.Usage
	if err := db.DB.WithContext(ctx).Select("id", "anomaly").First(&us, usageID).Error; err != nil {
		logger.L().Warn("用量标记写入失败：读取用量行异常",
			zap.Uint64("usage_id", usageID), zap.String("flag", flag), zap.Error(err))
		return
	}
	v := flag
	if prev := strings.TrimSpace(us.Anomaly); prev != "" {
		if strings.Contains(","+prev+",", ","+flag+",") {
			return
		}
		v = flag + "," + prev
	}
	v = textx.TruncateRunes(v, 255)
	if err := db.DB.WithContext(ctx).Model(&model.Usage{}).Where("id = ?", usageID).
		Update("anomaly", v).Error; err != nil {
		logger.L().Warn("用量标记写入失败", zap.Uint64("usage_id", usageID), zap.String("flag", flag), zap.Error(err))
	}
}

// validateMaskURL 校验图像蒙版地址（mask_url，兼容别名 mask）。
//
// 蒙版由上游抓取，与参考图是同一类 SSRF 面：只接受公网 http(s) 直链，
// 并在 DNS 解析后再判一次，防止 rebinding。空值表示未使用蒙版。
func validateMaskURL(ctx context.Context, raw string) error {
	mask := strings.TrimSpace(raw)
	if mask == "" {
		return nil
	}
	if refLinkScheme(mask) != "remote" {
		return fmt.Errorf("%w：蒙版地址必须是公网 http(s) 直链（不支持 data:/相对路径/上游素材 ID）", ErrInvalidParam)
	}
	if err := ssrf.ValidatePublicURLResolved(ctx, mask); err != nil {
		return fmt.Errorf("%w：蒙版地址解析到非公网地址", ErrInvalidParam)
	}
	return nil
}

// validateModality 按模态做提交前的最终校验，并把归一后的计费参数**回写**到请求与落库快照。
//
// 位置固定：必须在 BuildSnapshot 之后（要读 spec_prices 的 resolution_fixed），
// 且在 probeRefVideos / usageOfRequest / Estimate 之前（冻结金额必须基于最终档位）。
//
// 为什么必须"回写"而不是只校验：结算 usageOf 只读落库的 request_params。
// 只在内存里改 req.Resolution 会让任务"提交成功 → 跑完 → 每轮结算 ErrInvalidTier"
// （worker 只 warn 不失败）→ 一路卡到 deadline 全额退款、产物白送。
func validateModality(req *SubmitRequest, snap billing.Snapshot, modality string, caps []apidoc.Cap) error {
	switch modality {
	case "image":
		return validateImageModality(req, snap, caps)
	case "audio", "music":
		// music 是 B6-1 新增的第 8 类模态（SUNO 生成/歌词）。
		// 必须显式列出来：default 分支是**视频**校验（要求 seconds>0 + 命中秒价档），
		// 音乐任务没有秒数概念，落进 default 会被判「必须指定 seconds」而永远提交不了。
		//
		// 音乐按次计费、不看档位也不看张数，因此**不做任何参数拒绝**：
		// 一次出几个结果由上游决定（SUNO 历来就是一次 2 首）。
		return nil
	default:
		return validateVideoModality(req, snap)
	}
}

// validateVideoModality 视频：确定**计费档位**与**时长基准** —— 一律不拒绝参数。
//
// 两条口径分开存，混起来必有一边是错的：
//   - `req.Resolution` 是**用户原话**（出站照发），`params.Resolution` 是计费档位；
//   - `req.Seconds` 是计费基准（正数，冻结按它），`params.SecondsAuto` 决定结算是否以上游为准。
//
// 用户写了一个价目里没有的档位、或干脆没写时长，都不是错误：上游会用自己的默认值，
// 平台按「固定档 → 最高价档 → 预算」兜底计费并留标记。以前这里 400，
// 结果是「用户照官方文档传 1440p，平台说本模型不支持」—— 而支持与否只有上游说了算。
func validateVideoModality(req *SubmitRequest, snap billing.Snapshot) error {
	// 客户端声明了模式：先做形状校验与计费归类（不改变“参数一律不拒绝”的其余口径）。
	if err := applyVideoMode(req); err != nil {
		return err
	}
	raw := strings.TrimSpace(req.Resolution)
	tier, flag := resolveVideoTier(raw, snap.SpecPrice)

	// 出站只发用户原话：没写就不发（由模型用自己的默认），绝不替用户填一个档位。
	req.Resolution = raw
	req.Params.Resolution = tier
	req.Params.ResolutionRaw = raw
	req.Params.Anomaly = joinTaskFlags(req.Params.Anomaly, flag)

	if req.Seconds > 0 {
		return nil
	}
	// 没写秒数 / 写了 -1：按模型上限冻结，结算以上游实际时长为准。
	//
	// `SecondsAuto=true` 只表达「结算以上游为准」；**是否下发 -1** 由适配器按
	// `spec_prices.allow_auto_duration` 决定（见 Submit 的 AutoDuration/OmitDuration），
	// 否则会给不认 -1 的上游发一个必然 400 的参数。
	budget := billing.AutoDurationBudget(snap.SpecPrice)
	req.Seconds, req.Params.Seconds = budget, budget
	req.Params.SecondsAuto = true
	req.Params.Anomaly = joinTaskFlags(req.Params.Anomaly, model.AnomalyVideoSecondsMissing)
	return nil
}

// applyVideoMode 校验客户端声明的视频模式，并按模式归类计费。
//
// 背景：平台入口按素材 type 判模式，`first_frame` 属 `frame`（价内），
// `image` 属参考图（按张计费）。i2v 的正确 wire 是 `image`，但价格必须与
// 修复前（写成 first_frame）一致，因此把唯一的主图在**计费视图**里改成 frame；
// `InputRef` 保持 image，重放与出站不变。
//
// 缺省模式（老客户端）完全跳过，行为不变。
func applyVideoMode(req *SubmitRequest) error {
	mode := strings.TrimSpace(req.VideoMode)
	if mode == "" {
		return nil
	}
	/* library_multi_ref 与 multi_ref 同构。 */
	if mode == "library_multi_ref" {
		mode = "multi_ref"
	}

	firstFrames, lastFrames := 0, 0
	for _, item := range req.Params.InputRef {
		switch strings.ToLower(strings.TrimSpace(item.Type)) {
		case "first_frame":
			firstFrames++
		case "last_frame":
			lastFrames++
		}
	}
	imageIndex, images := -1, 0
	for i, item := range req.Refs {
		if item.Kind == "image" {
			images++
			if imageIndex < 0 {
				imageIndex = i
			}
		}
	}

	switch mode {
	case "text_only":
		if len(req.Refs) > 0 {
			return fmt.Errorf("%w：文生视频不接受参考素材", ErrInvalidParam)
		}
	case "image_to_video":
		if images != 1 {
			return fmt.Errorf("%w：图生视频需要且只能提交一张参考图", ErrInvalidParam)
		}
		if firstFrames+lastFrames > 0 {
			return fmt.Errorf("%w：图生视频不接受首尾帧素材", ErrInvalidParam)
		}
		req.Refs[imageIndex].Kind = "frame"
	case "first_last_frame":
		nonFrame := 0
		for _, item := range req.Refs {
			if item.Kind != "frame" {
				nonFrame++
			}
		}
		if firstFrames != 1 || lastFrames != 1 || nonFrame > 0 {
			return fmt.Errorf("%w：首尾帧模式只能提交首帧与尾帧，不能附带其他参考素材", ErrInvalidParam)
		}
	case "multi_ref":
		if len(req.Refs) == 0 {
			return fmt.Errorf("%w：多参考至少需要一项参考素材", ErrInvalidParam)
		}
	}

	req.VideoMode = mode
	req.Params.VideoMode = mode
	return nil
}

// resolveVideoTier 决定**计费档位**（有序，第一个命中即返回），并给出对账标记。
//
//  1. 请求给了档位且价目里有 → 用它；
//  2. 请求给了但价目里没有 → 固定档优先，其次单价最高档，标记 video_tier_unpriced；
//  3. 未给 → 固定档，其次最高价档，标记 video_tier_missing。
//
// 绝不返回错误：档位是**计价维度**，不是参数合法性判据。
func resolveVideoTier(requested string, spec model.SpecPrices) (string, string) {
	if v := strings.TrimSpace(requested); v != "" {
		tier := normalizeVideoResolution(v)
		if billing.SupportsVideoTier(spec, tier) {
			return tier, ""
		}
		return videoTierFallback(spec), model.AnomalyVideoTierUnpriced
	}
	if t := billing.FixedTier(spec); t != "" {
		return normalizeVideoResolution(t), ""
	}
	return videoTierFallback(spec), model.AnomalyVideoTierMissing
}

// videoTierFallback 在有价目里挑一个能计价的档位（固定档优先，其次单价最高）。
func videoTierFallback(spec model.SpecPrices) string {
	if t := billing.FixedTier(spec); t != "" {
		return normalizeVideoResolution(t)
	}
	return billing.HighestVideoTier(spec)
}

// joinTaskFlags 追加对账标记（去重、保序、逗号分隔）。
func joinTaskFlags(prev, add string) string {
	add = strings.TrimSpace(add)
	if add == "" {
		return prev
	}
	if prev == "" {
		return add
	}
	for _, f := range strings.Split(prev, ",") {
		if f == add {
			return prev
		}
	}
	return prev + "," + add
}

// validateImageModality 图像：档位归一 + 冻结张数 —— 一律不拒绝参数。
//
// 两条曾经在这里 400 的规则已删除：
//  1. 组图 / 图层参数（"产出张数无法在提交期定价"）—— 现在张数规则下沉到
//     billing.ImageCountHint，提交期就能算出冻结张数；结算按实际产物数收敛
//     （applyArtifactActuals），所以允许它们。
//  2. n 超 max_n —— 改成**静默夹紧**并打 image_n_capped：用户拿到的图就是夹紧后的张数，
//     而拒绝会让一次本该成功的生成彻底失败。
func validateImageModality(req *SubmitRequest, snap billing.Snapshot, caps []apidoc.Cap) error {
	// 冻结张数：与同步链路**同一个函数**（billing.ImageCountHint）。
	//
	// limit 是模型的单张上限（0 = 未配置 → 按引擎上限夹紧，默认仍只冻 1 张）；
	// 超过上限时夹紧而不是拒绝 —— 拒绝会让一次本该成功的生成彻底失败。
	limit := imageMaxNOf(snap.SpecPrice)
	if limit > 0 && req.Params.ImageN > limit {
		req.Params.Anomaly = joinTaskFlags(req.Params.Anomaly, model.AnomalyImageNCapped)
	}
	if limit == 0 {
		// 漏配 max_n 能跑（上限按引擎兜），但必须可被筛出来。
		req.Params.Anomaly = joinTaskFlags(req.Params.Anomaly, model.AnomalyImageMaxNUnset)
	}
	// 组图 / 图层只在模型具备该能力时参与冻结（与同步链路同一口径）：
	// 这两个参数的缺省语义来自官方（组图 15 张；图层 5.0=17、5.5=30），nano / gpt-image
	// 收到它们只会 400，按 15 张冻结等于用一次必然失败的请求占住用户额度。
	seqAuto := strings.EqualFold(req.Params.SeqImageGen, "auto") && apidoc.HasCap(caps, apidoc.CapImageGroup)
	layer := req.Params.LayerDecomp && apidoc.HasCap(caps, apidoc.CapImageLayer)
	req.Params.ImageN = billing.ImageCountHint(billing.ImageCountInput{
		N:              req.Params.ImageN,
		SeqAuto:        seqAuto,
		MaxImages:      req.Params.MaxImages,
		LayerMaxImages: req.Params.LayerMaxImages,
		LayerDecomp:    layer,
		RefImages:      countImageRefs(req.Refs),
		MaxN:           limit,
	})

	// 尺寸解析 + 档位归一：与同步链路**同一个函数**，且同样不拒绝任何写法。
	size := billing.ParseImageSize(billing.ImageDecl{
		Size:        req.Params.SizeRaw,
		ImageSize:   req.Params.ImageSizeRaw,
		Resolution:  req.Params.ResolutionRaw,
		AspectRatio: req.Params.AspectRatio,
	})
	// 画幅写错在提交期就拒绝（与同步链路同一判据、同一时点）：留到上游只会
	// 得到一句"上游返回业务错误"，而真正的原因在请求体里。
	if size.InvalidRatio {
		return fmt.Errorf("%w：画幅比例写法不合法，请写成 16:9 这样的比例；留空或 auto 表示由模型决定", ErrInvalidParam)
	}
	// 「档位 + 画幅」换算不出像素时，**建单前**就拒绝（与同步链路同一判据）。
	// 留到出站构造才拒的话，客户端拿到 400 的同时任务列表里会多一条 failed 记录 ——
	// 钱退了，但"我被拒了为什么还有单"这个问题没有答案。
	if msg := apidoc.GPTImageSizeProblem(req.Model, size.DeclaredTier, size.Ratio); msg != "" {
		return fmt.Errorf("%w：%s", ErrInvalidParam, msg)
	}
	// 解释不出的档位只留标记（价目全空时 Tier 为空 → 结算报未配价）。
	req.Params.Anomaly = joinTaskFlags(req.Params.Anomaly, billing.ResolveImageTier(snap.SpecPrice, &size))
	req.Params.ImageSpec = size.Tier
	req.Params.ImageRatio = size.Ratio
	req.Params.ImageExplicit = size.Explicit
	req.Params.ImageSource = size.Source
	return nil
}

// looseTrue 宽松判真（`true` / `"true"` / `1` / `"1"` 都算真）。
//
// 与 relay.jsonTrue 同一口径：同一个开关在不同客户端有三种写法，
// 只认 bool 会让 `"true"` 被当成 false —— 组图请求按 1 张冻结、上游出 15 张。
func looseTrue(raw json.RawMessage) bool {
	t := strings.ToLower(strings.TrimSpace(strings.Trim(string(bytes.TrimSpace(raw)), `"`)))
	return t == "true" || t == "1"
}

// imageMaxNOf 取图片模型的单张上限（**0 = 未配置**）。
//
// 0 与"1"必须区分：上限只用于夹紧用户显式要的张数，默认冻结张数由
// billing.ImageCountHint 单独决定（1 张）。混成一个数会让「漏配 max_n」
// 要么把普通请求冻成 128 张（402），要么把用户要的 3 张削成 1 张。
func imageMaxNOf(sp model.SpecPrices) int64 {
	if sp.MaxN != nil && *sp.MaxN > 0 {
		return *sp.MaxN
	}
	return 0
}

// probeRefVideos 在冻结之前探明参考视频的累计秒数，并写回请求与落库快照。
//
// 三条硬约束（§2.4.2）：
//  1. 按价目短路：模型没配任何参考视频价 → 秒数不影响金额 → 一次也不出站
//     （否则给所有视频模型平白加 8 秒延迟）；
//  2. 失败即 400（ErrInvalidParam），**不降级按 0**——降级等于开放免费额度；
//  3. 秒数累计后饱和到 MaxVideoSeconds，与计费侧 clamp 口径一致。
func probeRefVideos(ctx context.Context, req *SubmitRequest, snap billing.Snapshot) error {
	if !billing.RefVideoBillable(snap.SpecPrice) {
		return nil
	}
	// 内联视频读不到时长 → 无法按秒计费。必须在冻结前拒，不能"按 0 秒"放行（等于白送）。
	if req.hasInlineVideo {
		return fmt.Errorf("%w：参考视频不支持内联 data: 素材，请先用 /v1/files 上传后改用直链", ErrInvalidParam)
	}
	// 素材库 ID（asset://）同理：它是上游的标识，平台读不到时长。
	// 与内联的差别只在"拒绝理由"：这里要让用户知道改成直链才行，而不是怀疑链接写错了。
	for _, r := range req.Params.InputRef {
		if r.Type == "video" && refLinkScheme(r.URL) == "asset" {
			return fmt.Errorf("%w：参考视频不支持素材库 ID（asset://），请改用可访问的直链", ErrInvalidParam)
		}
	}
	urls := videoRefURLs(req.Params)
	if len(urls) == 0 {
		return nil
	}
	secs, err := mediaprobe.Batch(ctx, urls)
	if err != nil {
		// 细节只进日志：错误文案会区分"连不上 / 403 / 404 / 支持 206"，
		// 原样回给调用方等于把内网可达性变成一个可读的探测结果（盲 SSRF oracle）。
		logger.L().Warn("参考视频时长探测失败",
			zap.Bool("media_probe_failed", true), zap.Error(err))
		return fmt.Errorf("%w：参考视频时长无法读取，请确认素材地址可公开访问且为 MP4/MOV", ErrInvalidParam)
	}
	var total int64
	for _, u := range urls {
		total += secs[u]
	}
	if total > billing.MaxVideoSeconds {
		total = billing.MaxVideoSeconds
	}
	req.RefVideoSeconds = total
	req.Params.RefVideoSeconds = total
	return nil
}

// videoRefURLs 返回**可探测**的参考视频直链（顺序与 InputRef 一致）。
//
// 只收 remote 档：mediaprobe 只会发 HTTP，把 asset:// 或 data: 传进去必然报错，
// 报错又被包成"参考视频时长无法读取"，用户会去找视频文件的问题。
func videoRefURLs(p params) []string {
	out := make([]string, 0, len(p.InputRef))
	for _, r := range p.InputRef {
		if r.Type == "video" && refLinkScheme(r.URL) == "remote" {
			out = append(out, r.URL)
		}
	}
	return out
}

// applyRegeneration 把再生成请求补全成可提交的形态（就地改写 in.Req）。
//
// 三件事，顺序不能换：
//  1. 解析源任务（归属 + 状态 + 平台），拿到**上游**任务号与时长；
//     `WHERE id=? AND user_id=?` 是权限边界，同时也是「不区分不存在与非本人」的隐私边界；
//  2. 把上游任务号写进请求体（适配器只认上游号，平台号发出去必然查不到）；
//  3. 用源视频时长（或 base_video 探测时长）回填计费秒数——再生成的收费口径就是
//     「输出秒数 × 档位单价」，没有秒数就等于免费。
func applyRegeneration(ctx context.Context, in SubmitInput) error {
	req := in.Req
	var (
		upstreamID string
		secs       int64
	)
	if req.SourceTaskRef != "" {
		var src model.Task
		// 归属边界必须同时包含 user_id 与 **应用**：只按 user_id 查会让
		// 应用 A 的托管密钥把同一用户在应用 B 下完成的任务当成源任务，
		// 用 B 的上游任务号重建，再凭自己的 key 取回派生产物 —— 跨应用内容越权。
		//
		// 用 JOIN 而不是先查后用 KeyID 比对：多一次往返就多一个"忘了比"的位置。
		// app_id 取当前 KEY 上的值（平台直连为 0），与计费归因同一口径。
		err := db.DB.WithContext(ctx).
			Joins("JOIN api_keys AS k ON k.id = tasks.key_id AND k.app_id = ?", in.Key.AppID).
			Where("tasks.public_id = ? AND tasks.user_id = ?", req.SourceTaskRef, in.Key.UserID).
			First(&src).Error
		if err != nil {
			// 「不存在」与「不属于本应用」同码同文案：区分二者会变成
			// 跨应用存在性探针（试出 B 应用有哪些任务号）。
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("%w：源任务不存在", ErrNotFound)
			}
			return err
		}
		if src.Status != StatusSucceeded {
			return fmt.Errorf("%w：只有已完成的任务可以再生成（当前状态 %s）", ErrInvalidParam, src.Status)
		}
		if strings.TrimSpace(src.UpstreamTaskID) == "" || strings.TrimSpace(src.Platform) == "" {
			return fmt.Errorf("%w：源任务缺少上游任务号，无法再生成", ErrInvalidParam)
		}
		// 判据是**端点能力**而不是平台名：写死 "metaso" 会让「以后哪家上游支持了再生成」
		// 必须改服务层，且这里漏改的表现是「静默当普通生成重投」（用户付了升档的钱）。
		if !relay.TaskEndpointSupported(src.Platform, "video/regenerations") {
			return fmt.Errorf("%w：源任务来自 %s，该适配器不支持再生成", ErrInvalidParam, src.Platform)
		}
		upstreamID = src.UpstreamTaskID
		secs = parseParams(src.RequestParams).Seconds
		if secs <= 0 {
			return fmt.Errorf("%w：源任务没有记录时长，无法再生成", ErrInvalidParam)
		}
	} else {
		// base_video 形态：时长只能靠探测（客户端只给了链接）。
		urls := baseVideoURLs(req.Params)
		if len(urls) == 0 {
			return fmt.Errorf("%w：再生成需要 source_task_id 或 base_video 之一", ErrInvalidParam)
		}
		durations, perr := mediaprobe.Batch(ctx, urls)
		if perr != nil {
			logger.L().Warn("base_video 时长探测失败",
				zap.Bool("media_probe_failed", true), zap.Error(perr))
			return fmt.Errorf("%w：无法确定 base_video 的时长，请确认素材地址可公开访问且为 MP4/MOV", ErrInvalidParam)
		}
		secs = durations[urls[0]]
		if secs <= 0 {
			return fmt.Errorf("%w：无法确定 base_video 的时长", ErrInvalidParam)
		}
	}
	if secs > billing.MaxVideoSeconds {
		secs = billing.MaxVideoSeconds
	}
	// 再生成的目标档恒为 2K（上游只提供 2K 升档），而 2K 的上限是 15 秒（见
	// adapters.metasoMaxSeconds2K）。源任务若是 1080p/30s，冻结会按 30 秒算钱、
	// 上游却只可能产出 15 秒 —— 收了下发项的钱却给不出对应时长。
	// 必须在**冻结之前**拒单，否则要先占额度再退，凭空制造一次资金波动。
	if secs > regenerationMaxSeconds2K {
		return fmt.Errorf("%w：再生成的目标档为 2K，时长上限 %d 秒（源视频约 %d 秒）；请改用不超过 %d 秒的素材",
			ErrInvalidParam, regenerationMaxSeconds2K, secs, regenerationMaxSeconds2K)
	}

	req.Seconds = secs
	req.Params.Seconds = secs
	req.Params.Kind = KindRegeneration
	req.Params.SourceUpstream = upstreamID

	// 计费档位**必须**钉成 2K，不能沿用请求里的 resolution。
	//
	// 再生成的产物档位是上游决定的（metaso 只提供 2K 升档），但取价读的是
	// `req.Resolution`：客户端传 "480p" 就能按 480p 秒价买走 2K 产物，
	// 而上一段刚用「2K 的 15 秒上限」证明了产物是 2K —— 自相矛盾。
	// 两处都写：req.Resolution 供计费取档，req.Params.Resolution 供结算复原
	// （结算读 request_params，只改内存会让「按 2K 冻结、按 480p 结算」）。
	// 若该模型价目里没有 2K 档，validateModality 会明确 400 —— fail-closed 好过按错档收钱。
	req.Resolution = regenerationResolution
	req.Params.Resolution = regenerationResolution

	// 上游只认上游任务号：把请求体里的 source_task_id 换掉，并去掉与再生成无关的字段。
	var doc map[string]any
	if err := json.Unmarshal(req.Body, &doc); err != nil {
		return ErrInvalidParam
	}
	if upstreamID != "" {
		doc["source_task_id"] = upstreamID
	}
	// 出站体也必须写同一个档位：适配器（metaso.go）自己从 body.Resolution 取档，
	// 只改 req.Resolution 会让「发给上游 480p、按 2K 收费」再次分叉。
	doc["resolution"] = regenerationResolution
	delete(doc, "size") // size 与 resolution 等价且优先生效，留着会盖掉上面的值
	delete(doc, "seconds")
	delete(doc, "duration")
	body, err := json.Marshal(doc)
	if err != nil {
		return ErrInvalidParam
	}
	req.Body = body
	return nil
}

// regenerationMaxSeconds2K 是「再生成」的时长上限（秒），**平台侧**的冻结前守卫。
//
// 它不是 metaso 的 2K 档上限（那个在 adapters 里，管的是任意 2K 生成），而是
// 「当前所有支持 video/regenerations 的上游里，最严的那个 2K 时长上限」。
// 今天只有 metaso，两者恰好都是 15；新增支持再生成的上游时，这里取各家最小公倍，
// 绝不能跟着某一家放大 —— 放大会让冻结额按更长的时长算，随后被渠道侧拒单，凭空多一次退款。
//
// 放在这里是因为它必须发生在**冻结之前**（此刻还没选渠道，拿不到渠道侧校验）；
// 一旦渠道侧才知道就晚了：冻结已经按 30 秒算钱，拒单只能走退款。
const regenerationMaxSeconds2K = 15

// regenerationResolution 是「再生成」产物的档位，也是**计费取价的唯一档位**。
//
// 与 regenerationMaxSeconds2K 一样，它描述的是上游事实而不是用户意图：
// metaso 的再生成只有 2K 一档。计费若跟着请求参数走，就等于让用户自己选价格。
const regenerationResolution = "2k"

// baseVideoURLs 返回 base_video 的可重放链接（再生成形态只有一个）。
func baseVideoURLs(p params) []string {
	for _, r := range p.InputRef {
		if r.Type == "base_video" {
			return []string{r.URL}
		}
	}
	return nil
}
