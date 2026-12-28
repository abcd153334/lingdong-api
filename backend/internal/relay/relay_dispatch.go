package relay

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/db"
	"lingdong-api/internal/gateway"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/pkg/siteurl"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/channellimit"
	"lingdong-api/internal/service/contract"
)

// dispatch 按候选顺序派发并处理 failover / 结算 (v2.0 §4.6.2 / §4.6.5)。
//
// B1：每次尝试按 outcome 归因——key 级问题只冷却那枚密钥，调用方问题不记渠道，
// 只有上游自身问题（5xx/连接/超时）才计入渠道健康（见 outcome.go）。
//
// W0-1：**尝试次数与候选下标是两件事**。旧实现用 `i`（切片下标）当次数闸门，导致
//  1. retry_times 实际语义变成「只看前 N 个候选」；
//  2. 一旦某类候选被跳过（适配器未注册 / 不支持该端点 / 取 key 失败 / 被限流），
//     跳过的那几个也会吃掉额度，后面的可用候选永远轮不到。
//
// 现在只统计「真正打到上游」的次数；跳过分类计数，用于给出可归因的终局错误。
func dispatch(c *gin.Context, kind endpointKind, sess *billing.Session, candidates []Candidate, body []byte, contentType string,
	specUsage billing.Usage, stream bool, est promptCompletionEst, mode string, modelID string,
	codec ingressCodec, declaredN int64, imageSize *billing.ImageSize) {
	ctx := c.Request.Context()
	spec := specOf(kind)
	// 上游能力判定与流式判定一律按**归一后的端点**做：
	// 协议变体（messages）在上游看来就是对话，若拿它自己的 kind 去问
	// adapterSupports，规格适配器会按 EndpointKey 查表（messages 没有 key）
	// 而把全部候选判成"不支持"，表现为"所有渠道都不可用"。
	ukind := upstreamKind(kind)
	maxAttempts := retryTimes() + 1
	var lastErr string

	// multipart 直链化结果缓存：多个候选可能都需要同一份直链，
	// 每换一个候选就重传一次文件等于把用户的图重复落到存储、重复占上传配额。
	// 用懒计算 + 单次缓存：只有真的碰到「要求直链」的适配器才会触发上传。
	mp := multipartMaterializer{body: body, contentType: contentType}
	// 图片蒙版字段按模型能力配置解析一次（多候选复用同一规则）。
	explicitMaskField := contract.ExplicitImageMaskField(db.DB, modelID)

	// 渠道限流（P2-4）：每轮尝试先占额度，成功返回前释放。
	// held 在函数返回时兜底释放——限流槽位一旦泄漏就是永久性的（并发额度不会自愈），
	// 所以宁可多一层 defer，也不能依赖每条 return 路径都记得手动释放。
	var held []*slotReleaser
	defer func() {
		for _, r := range held {
			r.Release()
		}
	}()
	limitedOnly := 0   // 被限流拦下的候选数
	retryAfter := 0    // 建议重试秒数（取最大值）
	upstreamCalls := 0 // 真正打到上游的次数（= attempts）
	skippedNoAdapter := 0
	skippedNoCap := 0
	configFailures := 0 // 因渠道声明式配置失败的真实尝试数
	// cm 汇总本次请求里「不属于计费公式、但必须落记录」的元信息（尝试次数/首字延迟/
	// 原始报文/上游 usage 原文）。用结构体而不是继续加参数：settleSession 与
	// releaseSession 的形参已经 9 个，再加 5 个谁也看不懂哪个才是真相源。
	cm := &callMeta{callKind: CallKindSync}
	// 尺寸解释产生的标记（档位未配价 / 默认档未配置 / 别名冲突…）走**既有**的
	// cm.anomaly 通道落账：同步、流式、整段 JSON 兜底三条出口都会带上它。
	// 不在 usage 上另开字段 —— 每条链路本来就只有一个留痕通道。
	cm.anomaly = appendFlag(cm.anomaly, imageSize.Anomaly)
	// 最后一个真实尝试的开始时刻：终局失败时的 upstream_ms 用它算，
	// 原先直接传 time.Now() 会让"全员失败"的记录显示 0ms。
	var lastAttemptStart time.Time
	// lastStatus 是最后一个**拿到过响应**的上游状态码（没拿到响应则为 0）。
	// 终局分档要用它：全员失败里只要最后一个是 429，对外就必须还是 429。
	lastStatus := 0

	// 尝试队列：正常情况下与 candidates 一一对应。开启「换 key 重试」时，
	// 一次失败会在**当前位置之后**插入"同一个渠道 + 已试过 key 的排除集合"，
	// 因此仍然是「先把这个渠道的可用 key 试完，再降级到下一层」，
	// 不会被低优先级渠道插队（那会让优先级配置形同虚设）。
	queue := make([]attempt, 0, len(candidates))
	for _, c := range candidates {
		queue = append(queue, attempt{cand: c})
	}
	for qi := 0; qi < len(queue); qi++ {
		cand, exclude := queue[qi].cand, queue[qi].exclude
		if upstreamCalls >= maxAttempts {
			break
		}
		// 能力判定必须早于限流与取 key：否则会为一个注定失败的候选解密密钥、白占限流槽位。
		adapter, ok := GetAdapter(cand.AdapterID)
		if !ok {
			// 必须说清是「不存在 / 已停用 / 内容非法」：三者要改的东西完全不同，
			// 而这句话是运营在调用记录里唯一能看到的原因。
			lastErr = adapterMissReason(cand.AdapterID)
			skippedNoAdapter++
			continue
		}
		if !adapterSupports(adapter, ukind) {
			lastErr = fmt.Sprintf("渠道 %d（%s）不支持端点 %s", cand.Channel.ID, cand.AdapterID, kindLabel(kind))
			skippedNoCap++
			continue
		}

		// 取 key 必须早于限流（P1-7）。
		//
		// 顺序反过来会白吃配额：rpm 是窗口内的**累加**计数，释放函数不回退它
		// （见 channellimit 包注释）。空密钥池/解密失败的候选一次上游都打不出去，
		// 却已经从这个渠道的每分钟额度里扣掉一笔；配 60 rpm 的渠道被几条坏配置
		// 反复命中时，正常请求会先撞上自己的限流，报的还是「渠道限流」——
		// 一个纯配置问题被伪装成容量问题。
		ref, err := PickKey(cand.Channel, exclude)
		if err != nil {
			// 本渠道可用密钥已试完：不是配置错也不是上游故障，直接换下一个候选，
			// 不能记一次内部错误（那会把"重试预算用尽"算成"渠道配置全坏"）。
			if errors.Is(err, ErrNoCandidate) {
				continue
			}
			// 整池因**限流**冷却：与渠道限流同一档 —— 对外 429 + Retry-After，
			// 不动渠道健康。继续挑冷却中的 key 去打只会把账号级限流拖得更久（P1-8）。
			var cooling *AllKeysCoolingError
			if errors.As(err, &cooling) && !cooling.Auth {
				lastErr = cooling.Error()
				limitedOnly++
				if secs := int(cooling.RetryAfter/time.Second) + 1; cooling.RetryAfter > 0 && secs > retryAfter {
					retryAfter = secs
				}
				continue
			}
			// 密钥池为空/全禁用/全部解密失败/整池鉴权失效：**我方配置问题**，不是上游故障。
			//
			// 记成 outcomeUpstream 的后果很严重：一条空 key 的渠道每次请求都在这里失败，
			// 10 次之内自锁熔断（status=3），模型从目录里消失；而熔断恢复探测
			// （ProbeOne）同样要先拿到 key，于是它永远探不通 —— 渠道不会自愈，
			// 只能人工改库。归因成 internal 后，失败率进的是"配置错"计数，不触发熔断。
			lastErr = err.Error()
			// 指标按原因分档：这三个原因要改的东西完全不同（补 key / 启用 key / 换主密钥）。
			var noKey *NoUsableKeyError
			if errors.As(err, &noKey) {
				metrics.Inc(metrics.NameChannelKeyUnusable, "reason", noKey.Reason())
			} else {
				metrics.Inc(metrics.NameChannelKeyUnusable, "reason", "empty")
			}
			recordAttempt(cand, KeyRef{}, outcomeInternal, 0)
			continue
		}
		// 拿到 key 之后才占额度（P1-7 顺序）。
		//
		// 归属（usages.channel_key_id）在这里记，而不是在各 dispatch 内：
		// 同步 / 流式 / 图片流式三条分支各走独立函数，漏一条就是那条链路
		// 归属恒空 —— 而现象只是"查不到"，没有任何报错。
		cm.noteKey(ref)
		rel, lerr := channellimit.Acquire(ctx, cand.Channel)
		if lerr != nil {
			// 限流是**配置**的结果，不是上游故障：不记渠道健康，直接换下一个候选。
			lastErr = lerr.Error()
			limitedOnly++
			var le *channellimit.LimitError
			if errors.As(lerr, &le) && le.RetryAfter > retryAfter {
				retryAfter = le.RetryAfter
			}
			continue
		}
		r := &slotReleaser{fn: rel}
		held = append(held, r)
		cfg := channelConfig(cand.Channel, ref.Key)
		// 按端点族抬升超时：channelConfig 拿不到 kind（它被 4 处任务链路共用，
		// 改签名是纯噪声），所以在 dispatch 作用域里补这一句。
		cfg.raiseTimeoutFor(kind)
		// multipart 直链化只在适配器显式要求时发生（见 MultipartURLSupporter）：
		// OpenAI 兼容渠道要的是原始 multipart，替它转成 JSON 反而会 400。
		attemptBody, attemptCT, mErr := mp.forAdapter(ctx, c, adapter, kind)
		if mErr != nil {
			var ce *CallerParamError
			if errors.As(mErr, &ce) {
				// 素材不可用是**调用方侧**问题（文件打不开/超限/存储关停）：
				// 换渠道也不会变好，直接终局 400，不做无谓 failover。
				releaseSession(c, sess, http.StatusBadRequest, Candidate{}, "", time.Now(), ce.Msg, cm)
				gateway.FailDef(c, errs.InvalidParam.WithMessage(ce.Msg))
				return
			}
			lastErr = mErr.Error()
			r.Release()
			continue
		}
		maskURL := ""
		candidateMaskField := modelcap.NormalizeImageMaskField(explicitMaskField)
		if isImageKind(kind) {
			cleanBody, extracted, maskErr := ExtractMask(attemptBody, candidateMaskField)
			if maskErr != nil {
				var ce *CallerParamError
				if errors.As(maskErr, &ce) {
					releaseSession(c, sess, http.StatusBadRequest, Candidate{}, "", time.Now(), ce.Msg, cm)
					gateway.FailDef(c, errs.InvalidParam.WithMessage(ce.Msg))
					return
				}
				lastErr = maskErr.Error()
				r.Release()
				continue
			}
			attemptBody = cleanBody
			maskURL = extracted
			// 平台内部/通用透传适配器统一按配置字段携带蒙版（出站唯一定义）。
			if maskURL != "" {
				var obj map[string]json.RawMessage
				if json.Unmarshal(attemptBody, &obj) == nil {
					obj[candidateMaskField], _ = json.Marshal(maskURL)
					if encoded, err := json.Marshal(obj); err == nil {
						attemptBody = encoded
					}
				}
			}
		}
		req := &RelayRequest{Model: cand.UpstreamModel, ModelID: modelID, Body: attemptBody, ContentType: attemptCT,
			ImageSize: imageSizeFor(imageSize, kind), MaskURL: maskURL, MaskField: candidateMaskField}
		// 渠道媒体方言编译：每次候选尝试都从原始规范 body 重新编译，failover 不二次编码。
		if ukind == kindChat && cfg.DeclErr == nil {
			eff := cfg.Decl
			media := EffectiveMediaInput(cfg.Decl, cand.Channel)
			eff.MediaInput = &media
			compiled, cerr := compileMediaInputBody(req.Body, req.ContentType, eff)
			if cerr != nil {
				var ce *CallerParamError
				if errors.As(cerr, &ce) {
					releaseSession(c, sess, http.StatusBadRequest, Candidate{}, "", time.Now(), ce.Msg, cm)
					gateway.FailDef(c, errs.InvalidParam.WithMessage(ce.Msg))
					return
				}
				lastErr = cerr.Error()
				r.Release()
				continue
			}
			req.Body = compiled
		}
		// 图片端点的响应形态由平台决定：只有实现 ImageStreamer 的候选才走 SSE 分支
		// （下方 stream && isImageKind），其余候选必须**不带** stream。
		//
		// 不剥的后果不是 400，而是静默算错：上游回 SSE 时响应侧 json.Unmarshal 失败，
		// image_verdict 把它判成「0 张」，usage_estimate 再兜底成 1 张 —— 客户端拿到一坨
		// 事件流、账单按 1 张收、全程没有任何报错。
		//
		// 必须删而不是置 false：多米等协议没有 stream 这个键，发 false 也是未知字段。
		if isImageKind(kind) {
			_, isStreamer := adapter.(ImageStreamer)
			req.Body = imageOutboundBody(req.Body, isStreamer)
		}
		start := time.Now()
		// 插件渠道的记录要能一眼认出来：插件失败与上游失败的责任方完全不同。
		if strings.HasPrefix(cand.AdapterID, "plugin:") {
			cm.callKind = CallKindPlugin
		}

		if stream && ukind == kindChat {
			upstreamCalls++
			cm.attempts = upstreamCalls
			lastAttemptStart = start
			if done := streamDispatch(c, ctx, sess, cand, adapter, cfg, req, body, start, est, mode, ref, cm, codec); done {
				return
			}
			lastErr = "流式渠道失败"
			r.Release()
			continue
		}
		// /v1/responses（含 compact）真流式：按上游路径逐帧转发 SSE。
		//
		// 只认 PathStreamer：不实现的适配器**不回落** Forward —— 客户端要 SSE 却拿到
		// 整段 JSON 是静默的协议破坏。这里记一条可归因的原因后换下一个候选，
		// 全部候选都失败时由既有出口统一释放冻结并报错（复用 failover，不新写错误分支）。
		if stream && ukind == kindResponses {
			if _, ok := adapter.(PathStreamer); ok {
				upstreamCalls++
				cm.attempts = upstreamCalls
				lastAttemptStart = start
				if done := streamForwardDispatch(c, ctx, sess, cand, adapter, cfg, req, body,
					start, est, mode, ref, cm, kind, specOf(kind).path); done {
					return
				}
				lastErr = "流式渠道失败"
				r.Release()
				continue
			}
			lastErr = "该渠道不支持流式响应"
			r.Release()
			continue
		}
		// 图片流式：只有实现了 ImageStreamer 的适配器才走这条分支。
		//
		// 其它适配器（gpt-image 等）保持改造前的行为 —— Forward 整段返回 JSON。
		// 刻意**不**在这里改写它们的语义：给既有渠道新增一条失败路径（400 或降级）
		// 都不是本次任务的目标，而「模型声明了 image_stream 但渠道不是流式适配器」
		// 属于运营配置问题，降级到整段返回比 500 更可用。
		if stream && isImageKind(kind) {
			if _, ok := adapter.(ImageStreamer); ok {
				upstreamCalls++
				cm.attempts = upstreamCalls
				lastAttemptStart = start
				if done := streamImageDispatch(c, ctx, sess, cand, adapter, cfg, req, body,
					start, specUsage, ref, cm, declaredN); done {
					return
				}
				lastErr = "流式渠道失败"
				r.Release()
				continue
			}
		}

		upstreamCalls++
		cm.attempts = upstreamCalls
		lastAttemptStart = start
		resp, err := invokeEndpoint(ctx, adapter, ukind, specOf(kind).path, cfg, req)
		if err != nil {
			aborted := ctx.Err() != nil
			// 配置错单独计数：终局归因是「我方配置问题」而不是上游故障，日志必须能分开。
			var cfgErr *ConfigError
			if errors.As(err, &cfgErr) {
				configFailures++
				// 逐次打 Error：这类错误按设计**不记渠道健康、不熔断**，
				// 不打日志的结果就是「渠道面板常绿、该渠道所有模型 503」
				// （2026-11-04 的真实表现：12 个模型全挂，面板看不出异常）。
				logger.L().Error("渠道配置错误，请求未出网",
					zap.String("channel", cand.Channel.Name),
					zap.String("adapter", cand.AdapterID),
					zap.Error(cfgErr))
			}
			// 同步出图的超时不能按「上游故障」处理：换渠道 = 重新生成一次 =
			// 付两次上游成本，用户还可能先后拿到两张不同的图。包装规则见
			// wrapImageTimeout（只对图片族、且客户端未断开时生效）。
			err = wrapImageTimeout(kind, err, aborted, cfg.Timeout)
			attemptOutcome := classify(StatusOf(err), err, aborted)
			recordAttempt(cand, ref, attemptOutcome, StatusOf(err))
			// 连接失败/超时（没拿到任何响应）才换 key：上游 5xx 换 key 大概率还是 5xx，
			// 只会多付一次上游调用。
			if failoverAllowed(kind) && shouldSwitchKey(attemptOutcome, StatusOf(err), cand.Channel.SwitchKeyRetry,
				maxAttempts-upstreamCalls) {
				queue = insertKeyRetry(queue, qi, cand, exclude, ref.ID)
			}
			if st := StatusOf(err); st > 0 {
				lastStatus = st
			}
			if aborted {
				// 客户端断开：无法继续 failover，按失败释放（499 = 客户端关闭）。
				//
				// 文案优先用带上游任务号的那条：同步桥接已经把生成提交给上游了，
				// 客户端走后上游常常还会成功。任务号是事后补图（或向渠道追偿）的唯一线索，
				// 丢掉它就只能看到一句「客户端断开」，白付一次生成成本且无从追查。
				msg := "客户端断开"
				upstreamID := ""
				var ab *SyncAbandonedError
				if errors.As(err, &ab) {
					msg = ab.Error()
					// 任务号同时落到 upstream_request_id：管理台与 CSV 导出都认这一列，
					// 塞在 500 字符的错误文案里会被截断、也没法按列筛选。
					upstreamID = ab.TaskID
				}
				releaseSession(c, sess, statusClientClosed, cand, upstreamID, start, msg, cm)
				// 这条路径带 SyncAbandonedError 的上游任务号（已建单），
				// call_io 是后续追偿的唯一证据 —— 其它 13 处 release 都写了，这里不能漏。
				c.Abort()
				return
			}
			// 适配器在**本地**就判定「调用方参数错」（模型与端点不匹配、n 超限、
			// 参数该模型不支持…）：换渠道也不会变好，必须立刻 400 并把原因透出来。
			//
			// 不短路时的表现：把全部候选都试一遍，最后回 503「全部渠道调用失败」——
			// 用户明明只是用错模型，却看到「服务端全挂了」，而且白白多打几次上游。
			var callerErr *CallerParamError
			if errors.As(err, &callerErr) {
				// 用户可见文案统一「脱敏 + 截断」：适配器把上游响应体片段拼进了 Msg，
				// 原文常带上游主机名与 `Authorization: Bearer sk-...`。原文留 call_io，
				// 对外只留脱敏版；两个字段都由 setErr 一处写，不会漏。
				cm.setErr(callerErr.Error(), callerTextParamInvalid, cand.Channel, ref.Key)
				releaseSession(c, sess, http.StatusBadRequest, cand, "", start, cm.errMsg, cm)
				gateway.FailDef(c, errs.InvalidParam.WithMessage(callerTextParamInvalid))
				return
			}
			// 同步桥接等待超时：上游没错、渠道也没坏，是「我们不愿再等」。
			// 必须 504 且**不换渠道重试**——换一个渠道就要重新提交一次上游任务，
			// 等于为一个注定超时的请求再付一次上游成本。
			var syncTO *SyncWaitTimeoutError
			if errors.As(err, &syncTO) {
				cm.setErr(syncTO.Error(), callerTextResultUnknown, cand.Channel, ref.Key)
				// 409 而不是 504：任务**已经提交给上游**了，只是我们不愿再等。
				// 504 在主流 SDK 的重试白名单里，自动重试会再提交一次任务、
				// 再计一次费 —— 用户拿到两份产物，平台付两次成本。
				releaseSession(c, sess, http.StatusConflict, cand, syncTO.TaskID, start, cm.errMsg, cm)
				gateway.FailDef(c, errs.UpstreamResultUnknown)
				return
			}
			// 提交歧义：上游可能已经受理（网络中断/5xx），换渠道重试会再付一次上游钱。
			// 502 但不换渠道 + 打 submit_ambiguous 供对账筛出这批记录。
			var amb *AmbiguousSubmitError
			if errors.As(err, &amb) {
				cm.setErr(amb.Error(), callerTextResultUnknown, cand.Channel, ref.Key)
				cm.anomaly = appendFlag(cm.anomaly, model.AnomalySubmitAmbiguous)
				recordAttempt(cand, ref, outcomeUpstream, 0)
				r.Release()
				releaseSession(c, sess, http.StatusBadGateway, cand, "", start, cm.errMsg, cm)
				gateway.FailDef(c, errs.UpstreamSubmitAmbiguous)
				return
			}
			// 同步出图超时（P1-1）：与「提交歧义」同一性质 —— 上游可能已经出图并计费。
			// 必须停止 failover（换渠道 = 再生成一次 = 付两次钱 + 用户拿到两张图），
			// 并打 submit_ambiguous 供对账筛出「付了上游但没交付」的这一批。
			//
			// 归因仍走 internal（Class()=="slow"）：慢是上游特性，不是渠道故障，
			// 记成 upstream 会让「模型越慢越容易熔断自己的渠道」。
			var imgTO *ImageGenTimeoutError
			if errors.As(err, &imgTO) {
				cm.setErr(imgTO.Error(), callerTextResultUnknown, cand.Channel, ref.Key)
				cm.anomaly = model.AnomalySubmitAmbiguous
				recordAttempt(cand, ref, outcomeInternal, 0)
				r.Release()
				// 409 而不是 504：上游可能已经出图并计费，504 会诱发自动重试，
				// 于是「再生成一次 + 再付一次」。文案与码同源，不再自相矛盾。
				releaseSession(c, sess, http.StatusConflict, cand, "", start, cm.errMsg, cm)
				gateway.FailDef(c, errs.UpstreamResultUnknown)
				return
			}
			// 上游响应体超限：**不换渠道**。
			//
			// 每个渠道回的都是同一个超大垃圾体，重试只是把 N 家都撞一遍，
			// 而图片/长文本端点每次真实出站都要付上游成本。二进制流式路径
			// （writeResponse 处）早已这样处置，这里补上同步 JSON 路径 ——
			// 在此之前它经 classify 落 outcomeUpstream，会先换 key 再换渠道。
			if errors.Is(err, ErrUpstreamBodyTooLarge) {
				cm.setErr(err.Error(), callerTextResponseInvalid, cand.Channel, ref.Key)
				recordAttempt(cand, ref, outcomeUpstream, 0)
				r.Release()
				releaseSession(c, sess, http.StatusBadGateway, cand, "", start, cm.errMsg, cm)
				gateway.FailDef(c, errs.UpstreamBodyError)
				return
			}
			// 多模态上游一提交就可能计费：不换渠道；但只有「结果未知」才按提交歧义处理。
			// 上游明确拒绝（4xx / 带响应体的 5xx）或拨号失败属于明确失败，必须按非 2xx 的
			// 同一口径映射，不能把参数错误误报成 submit_ambiguous 502（用户会以为要查任务）。
			if !failoverAllowed(kind) {
				if !IsAmbiguousSubmit(err) {
					st := StatusOf(err)
					oc := outcomeUpstream
					if st > 0 {
						oc = classify(st, nil, false)
					} else {
						oc = classify(0, err, false)
					}
					recordAttempt(cand, ref, oc, st)
					status := st
					if status == 0 {
						status = http.StatusServiceUnavailable
					}
					msg := callerTextUnavailable
					if st > 0 {
						msg = friendlyUpstreamStatusMessage(st)
					}
					cm.setErr(err.Error(), msg, cand.Channel, ref.Key)
					releaseSession(c, sess, status, cand, "", start, cm.errMsg, cm)
					if st == http.StatusTooManyRequests {
						gateway.FailDef(c, errs.RateLimited)
						return
					}
					if st > 0 && failUpstreamCaller(c, st) {
						return
					}
					gateway.FailDef(c, errs.ServiceUnavailable)
					return
				}
				cm.setErr(err.Error(), callerTextResultUnknown, cand.Channel, ref.Key)
				cm.anomaly = appendFlag(cm.anomaly, model.AnomalySubmitAmbiguous)
				r.Release()
				releaseSession(c, sess, http.StatusBadGateway, cand, "", start, cm.errMsg, cm)
				gateway.FailDefMsg(c, errs.UpstreamSubmitAmbiguous, callerTextResultUnknown)
				return
			}
			// 插件错误串同样脱敏：它会写进 usages.error_msg（门户可见 + CSV 导出）。
			lastErr = redactUpstream(err.Error(), cand.Channel, ref.Key)
			r.Release()
			continue
		}
		if resp.status >= 200 && resp.status < 300 {
			// 图片同步的**响应语义闸**（必须早于 recordAttempt/结算）。
			//
			// 上游对「整单没出图」的表示是 200 + 顶层 error；而计费侧的兜底是
			// 「0 张也按 1 张收」。两者叠加就是「用户一张没拿到、却被收 1 张」。
			// 判据与计数同源（image_verdict.go），这里只负责「明确失败就别收钱」。
			//
			// 不 failover：与 ImageGenTimeoutError 同一处置。上游已经明确答复
			// 「这次没产出」，换渠道会再真实出一次站；而这个分支必然先 releaseSession，
			// 继续重投就会造出「已释放又重投」的双账。
			if isImageKind(kind) && !spec.binary {
				if out := judgeImageResponse(resp.body); out.Verdict == imageUpstreamRejected ||
					out.Verdict == imageUpstreamFailed {
					status, def, oc := http.StatusBadGateway, errs.ServiceUnavailable.WithMessage(out.UserMessage()), outcomeUpstream
					if out.Verdict == imageUpstreamRejected {
						// 审核拦截是**用户内容**问题：400 且不记渠道健康。
						// 记成上游故障的后果是「一条健康渠道因为几个违规 prompt 被熔断」。
						status, def, oc = http.StatusBadRequest, errs.InvalidParam.WithMessage(out.UserMessage()), outcomeInternal
					}
					recordAttempt(cand, ref, oc, status)
					cm.anomaly = joinFlags([]string{cm.anomaly, model.AnomalyImageResponseFailed})
					// usages.error_msg 里要带上上游原话（已脱敏）：它是对账时唯一能
					// 区分「审核拦的」与「上游挂了」的依据，而对外文案两者都不透传。
					cm.setErr(string(resp.body), out.UserMessage(), cand.Channel, ref.Key)
					releaseSession(c, sess, status, cand, "", start, cm.errMsg, cm)
					gateway.FailDef(c, def)
					return
				}
			}
			// 通用「2xx 但响应体是错误」判闸（chat / embeddings / rerank / moderations）。
			//
			// 上面的图片判闸只覆盖「0 张 + error」这一种语义；其余端点以前完全不判，
			// 于是上游用 200 回 {"error":{...}} 时会被当成成功：照常结算扣费，
			// 还把上游错误体原样写给客户端（用户看到「200 里套 error」）。
			// 判据刻意做窄：顶层有 error 且没有任何成功形状（choices/data/output…），
			// 所以「部分成功 + 顶层 error」不会被误判。
			if !spec.binary {
				if msg, isErr := judgeErrorEnvelope(resp.body); isErr {
					logger.L().Warn("上游返回错误信封", zap.String("message", msg))
					recordAttempt(cand, ref, outcomeUpstream, http.StatusBadGateway)
					cm.setErr(string(resp.body), callerTextResponseInvalid, cand.Channel, ref.Key)
					cm.anomaly = joinFlags([]string{cm.anomaly, model.AnomalyUpstreamBodyError})
					releaseSession(c, sess, http.StatusBadGateway, cand, "", start, cm.errMsg, cm)
					persistIO(c)
					gateway.FailDef(c, errs.UpstreamBodyError)
					return
				}
			}
			recordAttempt(cand, ref, outcomeSuccess, resp.status)
			// 截断判据必须按**该端点自己的**上限，且必须与实际读取点一致
			// （适配器侧读体走 BodyCapFor / MaxBinaryBodyBytes）：
			// 用 chat 的 8 MiB 去比，会把长音频（32 MiB）和 4K 出图（64 MiB）
			// 标成 body_truncated，每次正常请求都多一条假告警。
			upLimit := BodyCapFor(spec.path)
			if spec.binary {
				upLimit = MaxBinaryBodyBytes
			}
			billUsage, source, anomaly := buildBillingUsage(kind, resp.usage, est, mode, specUsage,
				resp.body, 0, int64(len(resp.body)) >= upLimit, false, declaredN)
			cm.fillSuccess(resp)
			// 上游实际出图尺寸：只在响应里明确带了 size 时才记，绝不推断。
			if isImageKind(kind) {
				cm.upstreamSpec = upstreamImageSpec(resp.body)
			}
			if spec.binary {
				// TTS（§4.3.4 规则5）：完整发送后结算；部分送达按实测结算并打标；
				// 一个字节都没送出去才全额释放。
				n, werr := writeResponse(c, resp)
				// 二进制体不进 resp_raw，size 就是这里拿到的写入量 ——
				// 流式分支的 resp.body 是 nil，不接这个值就只能记 0。
				cm.respSize = n
				// 归因必须分开：客户端主动断开是 499（用户的锅），
				// 上游体超限是上游违约 → 502 + 渠道健康度，否则「上游塞了 100 MiB 音频」
				// 会被永久记成「用户取消」，这条渠道永远不会被熔断。
				if errors.Is(werr, ErrUpstreamBodyTooLarge) {
					recordAttempt(cand, ref, outcomeUpstream, 0)
					cm.setErr(werr.Error(), callerTextResponseInvalid, cand.Channel, ref.Key)
					releaseSession(c, sess, http.StatusBadGateway, cand, "", start, cm.errMsg, cm)
					c.Abort()
					return
				}
				if werr != nil && n == 0 {
					// 一个字节都没送出去：用户什么都没拿到 → 全额释放。
					releaseSession(c, sess, statusClientClosed, cand, "", start, "客户端断开，音频未送出", cm)
					return
				}
				if werr != nil {
					// 部分送达：已写出的音频前段用户可播，不能既不给费也不给货。
					anomaly = appendFlag(anomaly, model.AnomalyResponseShortWrite)
				}
				settleSession(c, sess, cand, billUsage, resp.status, start, "", digest(body), source, anomaly, cm)
				return
			}
			// 交付前的形状处理（顺序固定，二者互斥）：
			//   ① 入站协议 ≠ 平台协议 → 编码器整份转码（id/model 由它自己产出）
			//   ② 否则 → 一次解析完成「图像直链 → 能力 URL」与 id/model 归一
			//
			// 必须都在 cm.fillSuccess 之后：调用记录与 call_io 要留上游真实地址
			// （排查「图是谁给的、给的什么链接」只有这一份线索），而用户拿到的
			// 必须是平台形状。复制 relayResult 而不是原地改：resp 已被采集器引用。
			//
			// 转码与归一不能叠加：Claude 编码器已经把 model 写成平台模型 ID、
			// id 是它自己生成的 msg_，再归一就是两套 id 互相覆盖。
			if codec != nil {
				converted, cerr := codec.ToClient(resp.body, modelID)
				if cerr != nil {
					// 上游给了无法翻译的形状（没有 choices / 工具参数不是 JSON 对象）。
					// 必须**释放冻结**：用户没拿到可用结果，按坏体结算等于白收费。
					// 归类为上游问题（记渠道健康），因为错的确实是返回内容。
					recordAttempt(cand, ref, outcomeUpstream, 0)
					cm.setErr(cerr.Message, callerTextResponseInvalid, cand.Channel, ref.Key)
					releaseSession(c, sess, cerr.Status, cand, "", start, cm.errMsg, cm)
					gateway.Fail(c, cerr.Status, cerr.Code, callerTextResponseInvalid)
					return
				}
				clone := *resp
				clone.body = converted
				resp = &clone
			} else if shaped := shapeResponse(kind, modelID, shapeRespID(), siteurl.Base(c), resp.body); shaped != nil {
				clone := *resp
				clone.body = shaped
				resp = &clone
			}
			// 顺序必须是「先交付、后结算」。
			//
			// 反过来（先 settle 再写）会在客户端已经断开时把一次**没送达**的调用记成
			// settled：钱扣了、图没到，而调用记录里显示 200 成功。用户看到的正是
			// 「上游成功了、系统也成功了，只有我这边 504」——排查时会去怀疑上游，
			// 实际是我们自己把没交付的响应当成了已交付。
			//
			// 这里用写入量判定送达，且必须**分两档**：
			//   - 一个字节都没写出去（n==0）：用户什么都没拿到 → 全额释放；
			//   - 部分送达（0<n<len）：前 n 字节真的到了用户手里（图片前几帧可用），
			//     按实测结算并打 response_short_write，供客服与对账区分两者。
			// 以前把两者合并成「全额释放」：拿到 95% 后断开的用户可以白拿产物。
			//
			// 交付体在写出前记一次：上面可能已经改写了产物直链、也可能做了协议转码，
			// 此刻的 resp.body 才是客户端真正收到的那一份（采集器内部与上游原文比较，
			// 相同则不落库）。
			if rec := recorderOf(c); rec != nil {
				rec.deliver(resp.body)
			}
			n, werr := writeResponse(c, resp)
			cm.respSize = n
			if werr == nil && n < int64(len(resp.body)) {
				werr = io.ErrShortWrite
			}
			if werr != nil {
				cm.setErr(werr.Error(), callerTextResponseInvalid, cand.Channel, ref.Key)
				if n == 0 {
					releaseSession(c, sess, statusClientClosed, cand, "", start,
						"客户端断开，响应未送出", cm)
					return
				}
				anomaly = appendFlag(anomaly, model.AnomalyResponseShortWrite)
			}
			settleSession(c, sess, cand, billUsage, resp.status, start, "", digest(body), source, anomaly, cm)
			return
		}
		// 非 2xx：按归属归因后决定换渠道还是原样透传并释放冻结。
		o := classify(resp.status, nil, false)
		recordAttempt(cand, ref, o, resp.status)
		lastStatus = resp.status
		// 同渠道换 key 重试（默认关）：401 说明这把 key 废了、429 说明它被限流，
		// 换同渠道另一把往往立刻成功；比"降级到下一层渠道"更保优先级，
		// 也避免把一个还有好几把好 key 的渠道整体跳过。
		if failoverAllowed(kind) && shouldSwitchKey(o, resp.status, cand.Channel.SwitchKeyRetry, maxAttempts-upstreamCalls) {
			lastErr = upstreamSnippet(resp.body, cand.Channel, ref.Key)
			r.Release()
			queue = insertKeyRetry(queue, qi, cand, exclude, ref.ID)
			continue
		}
		// 已发生的尝试次数 = upstreamCalls（decideAfterResponse 的 attempt 是 0-based）。
		if failoverAllowed(kind) && decideAfterResponse(resp.status, upstreamCalls-1, maxAttempts, false) == decideRetry {
			lastErr = upstreamSnippet(resp.body, cand.Channel, ref.Key)
			r.Release()
			continue
		}
		// 上游错误原文留存在 call_io 与 usages.error_msg（管理台按 request_id 可查全文），
		// 但**不再回传给调用方**：上游报文里既有上游模型名（`doubao-seedance-2-0-260128`），
		// 也有上游自己的主机与产品名，原样透传等于把供应链交给终端用户。
		if !failoverAllowed(kind) {
			// 图片/语音 5xx 也可能已提交；不重试的同时给对账留下歧义标记。
			cm.anomaly = appendFlag(cm.anomaly, model.AnomalySubmitAmbiguous)
		}
		cm.setErr(string(resp.body), friendlyUpstreamStatusMessage(resp.status), cand.Channel, ref.Key)
		releaseSession(c, sess, resp.status, cand, "", start, cm.errMsg, cm)
		if resp.status == http.StatusTooManyRequests {
			// 上游限流必须原样回 429。
			//
			// 遮成 503 的后果很直接：OpenAI SDK 只在 429 上做指数退避，503 会被当成
			// 「服务故障」**立刻重试** —— 上游正在限流时，客户端集体加速重试 = 雪崩。
			if retryAfter > 0 {
				c.Header("Retry-After", strconv.Itoa(retryAfter))
			}
			gateway.FailDef(c, errs.RateLimited)
			return
		}
		if !failUpstreamCaller(c, resp.status) {
			gateway.FailDef(c, errs.ServiceUnavailable)
		}
		return
	}

	// 全员失败：释放冻结。
	if !lastAttemptStart.IsZero() {
		cm.upstreamMs = int(time.Since(lastAttemptStart).Milliseconds())
	}
	// 终局分档必须在落库**之前**算出来：`releaseSession` 会把状态码写进
	// `usages.status_code`，先写 503 再回 429 会让调用记录与客户端看到的不一致，
	// 事后按记录排障会得出"平台回 503"的错误结论。
	//
	// 两档 429 的语义不同，但对外的处置相同（退避后重试，不要报障）：
	//   - 一次上游都没打出去、纯粹被**我们自己的**渠道限流拦下（limitedOnly）；
	//   - 打到了上游，最后一个是 429（上游在限流这个账号）。
	rateLimited := (upstreamCalls == 0 && limitedOnly > 0) ||
		lastStatus == http.StatusTooManyRequests
	termStatus := http.StatusServiceUnavailable
	if rateLimited {
		termStatus = http.StatusTooManyRequests
	}
	releaseSession(c, sess, termStatus, Candidate{}, "", time.Now(), lastErr, cm)

	if rateLimited {
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		gateway.FailDef(c, errs.RateLimited)
		return
	}
	// 全部真实尝试都因「渠道声明式配置」失败：既不是上游故障也不是调用方的错。
	// 内部归因进日志（运维要能定位到是哪个渠道的哪条配置），对外只说平台暂时不可用。
	if upstreamCalls > 0 && configFailures == upstreamCalls {
		gateway.FailDef(c, errs.ServiceUnavailable)
		return
	}
	// 有候选但全都不支持该端点（典型：只声明 text 的插件渠道被绑到 image 模型）。
	// 候选数/未注册数是运营指标，只进日志，不进错误体。
	if upstreamCalls == 0 && skippedNoCap > 0 {
		logger.L().Warn("路由候选能力不匹配",
			zap.String("model", modelID),
			zap.String("endpoint", kindLabel(kind)),
			zap.Int("skipped_no_cap", skippedNoCap),
			zap.Int("skipped_no_adapter", skippedNoAdapter))
		gateway.FailDef(c, errs.EndpointUnsupported)
		return
	}
	gateway.FailDef(c, errs.ServiceUnavailable)
}
