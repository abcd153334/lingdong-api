package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/gateway"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/metrics"
	"lingdong-api/internal/pkg/netguard"
	"lingdong-api/internal/pkg/siteurl"
	"lingdong-api/internal/relay/conv"
	"lingdong-api/internal/service/apikey"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/channellimit"
	"lingdong-api/internal/service/pricing"
)

// relayRequest 是网关端点统一流程：鉴权已完成 → 白名单 → 定价预检 → 选路预检 → 冻结 → 派发 → 结算。
func relayRequest(c *gin.Context, kind endpointKind) {
	relayRequestIn(c, kind, nil)
}

// relayRequestIn 在统一流程前面加了「入站线格式解码」。
//
// codec 为 nil 时与改造前**逐字节一致**（OpenAI 入站直接透传）；
// 非 nil 时先把请求体解成 OpenAI Chat 形状，之后所有判定都作用在解码后的请求体上
// —— 这一点很关键：定价、冻结、模态白名单、渠道能力判定今天都只认 OpenAI 字段，
// 让它们各自去理解第二种协议就等于写出第二、第三份真相源。
func relayRequestIn(c *gin.Context, kind endpointKind, codec ingressCodec) {
	// startedAt 是**本次请求的真实入口时刻**：总耗时的唯一正确起点。
	//
	// 原实现把 time.Now() 写在派发重试循环内部（每次尝试一个 start），
	// 于是"换渠道重试 3 次后成功"只记录了最后一次的 0.8s，而用户实际等了 6s。
	// 这里取一次并向下传，Settle 侧算 finished_at − started_at。
	startedAt := time.Now()
	k := apiKeyOf(c)
	u := userOf(c)
	if k == nil || u == nil {
		gateway.FailDef(c, errs.InvalidAPIKey)
		return
	}

	spec := specOf(kind)
	contentType := c.Request.Header.Get("Content-Type")
	limit := int64(middleware.MaxRelayBodyBytes)
	if acceptsMultipartInput(kind, contentType) {
		// multipart 端点的整包上限同样来自上传配置（不再有第二个常量）。
		limit = middleware.UploadBodyCap()
	}
	body, tooLarge, err := readRequest(c.Request.Body, limit)
	if err != nil {
		// 中间件（middleware.BodyLimit）先套了一层 MaxBytesReader：它超限时
		// io.ReadAll 返回 *http.MaxBytesError，**必须翻译成 413**。
		// 落成 400「参数不合法」的后果是把「你传了 20MB」说成「你字段写错了」，
		// 排障会先怀疑 JSON 结构，而真正的原因一眼也看不出。
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			gateway.FailDef(c, errs.RequestTooLarge)
			return
		}
		gateway.FailDef(c, errs.InvalidParam)
		return
	}
	// P2-5：超限必须 413，不能「读一半就当正常请求转发」（截断后的 JSON 要么解析失败报 400，
	// 要么更糟——解析成功但少了一半消息，用户为缺失的内容付费）。
	if tooLarge {
		gateway.FailDef(c, errs.RequestTooLarge)
		return
	}
	if len(body) == 0 {
		gateway.FailDef(c, errs.InvalidParam)
		return
	}
	// 入站解码：只有「客户端协议 ≠ 平台内部协议」时才发生。
	//
	// 必须在解析 relayHead **之前**：后面所有判定（定价、模态、选路、冻结）
	// 读的都是 decoded 之后的字段。若把转换放在后面，Claude 请求会因为没有
	// model/messages 而在第一步就被判 400。
	//
	// body 保持客户端原文（落 call_io、算 digest），wireBody 才是发给上游的报文。
	wireBody := body
	if codec != nil {
		decoded, derr := codec.ToUpstream(body)
		if derr != nil {
			var ce *conv.Error
			if errors.As(derr, &ce) {
				// 转换失败发生在冻结之前：一分钱不动，也不需要释放。
				gateway.Fail(c, ce.Status, ce.Code, ce.Message)
				return
			}
			gateway.FailDef(c, errs.InvalidParam)
			return
		}
		wireBody = decoded
	}
	// 图片端点：官方字段名 `image_urls` 折叠成平台唯一的参考图字段 `image`。
	//
	// 必须在解析 relayHead **之前**，而且与异步链路共用同一个函数
	// （task.normalizeSubmitBody → FoldImageURLsMap）。此前折叠只存在于异步那一条：
	// 同步链路上 relayHead 只认 `image`，`image_urls` 又被适配器的 localOnly
	// 白名单当"平台内部键"删掉 —— 用户按官方文档传参考图，得到一张纯文生图，
	// 账单正常、没有任何报错。这是"文档准确"最坏的一种：文档对，代码不听。
	if isImageKind(kind) && json.Valid(wireBody) {
		folded, ferr := FoldImageURLsBody(wireBody)
		if ferr != nil {
			gateway.FailDef(c, errs.InvalidParam.WithMessage(ferr.Error()))
			return
		}
		wireBody = folded
	}
	var head relayHead
	switch {
	case kind == kindAudioSpeech && isMultipartBody(contentType):
		// audio/speech 是「JSON 端点也收 multipart」：先把表单头解析出来拿模型，
		// 入参归一化在模型校验之后进行（见 prepareAudioSpeechInput）。
		head, err = parseMultipartHead(contentType, body)
	case !spec.multipart:
		err = json.Unmarshal(wireBody, &head)
	case jsonBodyAllowed(kind) && !isMultipartBody(contentType):
		// 同一能力的第二种入参形态（只有 images/edits，见 jsonBodyAllowed）。
		// 报文原样转发给上游：这条端点上游本就两种都收，网关不替它做形态转换。
		err = json.Unmarshal(wireBody, &head)
	default:
		head, err = parseMultipartHead(contentType, body)
	}
	if errors.Is(err, errNotMultipart) {
		// multipart 端点收到了 JSON/无 boundary 请求体：必须告诉他换形态，
		// 落成通用 invalid_param 时接入方只会反复检查 JSON 字段（P7）。
		gateway.FailDef(c, errs.MultipartRequired)
		return
	}
	if err != nil || strings.TrimSpace(head.Model) == "" {
		gateway.FailDef(c, errs.InvalidParam)
		return
	}
	// 与访问日志联动：模型名是网关侧排障的第一索引（按模型查错、查慢、查扣费）。
	c.Set("gateway_model", strings.TrimSpace(head.Model))

	// 定价预检：模型必须存在且启用，价格必须可见（防白嫖，§4.5.5）。
	cat, err := pricing.Get()
	if err != nil {
		gateway.FailDef(c, errs.Internal)
		return
	}
	item := findModel(cat, head.Model)
	if item == nil || !item.Enabled {
		gateway.FailDef(c, errs.ModelNotFound)
		return
	}
	// 模态闸门（P0-01）：模型 modality 必须与端点匹配。
	//
	// 不校验时的实际后果：一个 quota_type=0 的 chat 模型被调用 /v1/images/generations 或
	// /v1/audio/speech，estimateTokens 对这些端点返回 (0,0)，billing.Estimate 直接返回 0，
	// 上游真实出图/出音频，账单 0 元 —— 只要上游接受该模型名，就是持续白送。
	//
	// 这里**没有灰度开关**：图像同步与异步共用同一条路径（`async:true` 分流），
	// 一个能关的开关会让同一 URL 按分支给出不同结论 —— 同步放行、异步硬拦。
	// 而 service/task 的提交预检本来就是硬拦，两边必须一致。
	if !modalityAllows(item, kind) {
		// Gemini 生成只对 chat 模型开放，拒绝时要指路而不是只说"不行"：
		// 用户多半是把图片/视频模型名填进了 Gemini 路径。
		msg := fmt.Sprintf(
			"模型 %s 的模态是 %s，不能调用 %s；如需启用请在模型配置的 endpoints 中声明该端点",
			head.Model, displayModality(item.Modality), endpointDisplayOf(kind))
		if kind == kindGeminiGenerate {
			msg = fmt.Sprintf(
				"模型 %s 不支持 Gemini 协议生成（它的模态是 %s）：图片请改用 /v1/images/generations，视频请改用 /v1/video/generations",
				head.Model, displayModality(item.Modality))
		}
		gateway.FailDef(c, errs.EndpointUnsupported.WithMessage(msg))
		return
	}
	// 二道闸（P0-01 的异步/误配兜底）：非 token 端点不允许按量计费。
	// 保存期已由 schema.AllowsBillingMode 拦截，这里挡住「存量脏数据 / 手工改库」。
	if billingModeOf(item) == model.BillingModeTokens && !tokenBillable(kind) {
		gateway.FailDef(c, errs.PriceNotConfigured)
		return
	}
	modality := item.Modality
	if modality == "" {
		modality = endpointModality(kind)
	}
	c.Set("gateway_modality", modality)
	// 双白名单预检（§4.3.1）。
	if !apikey.AllowsModel(k, head.Model, modality) {
		if models := apikey.DecodeStrings(k.ModelsAllowed); len(models) > 0 && !contains(models, head.Model) {
			gateway.FailDef(c, errs.ModelNotAllowed)
		} else {
			gateway.FailDef(c, errs.ModalityNotAllowed)
		}
		return
	}

	// TTS 入参归一化（Phase A）：JSON / multipart 统一成内部 JSON。
	//
	// 必须在模型与白名单校验之后、计费估算之前：
	//   - 归一化要读模型契约判断 reference_audio 能力；
	//   - input 要在 Estimate 之前写回 head（按字符计费需要它）。
	// 参考音频文件此时**不落盘**，等选路成功后再上传（Phase B）。
	var audioIn *audioSpeechInput
	if kind == kindAudioSpeech {
		var nerr error
		audioIn, nerr = prepareAudioSpeechInput(wireBody, body, contentType, head.Model)
		if nerr != nil {
			var ce *CallerParamError
			if errors.As(nerr, &ce) {
				gateway.FailDef(c, errs.InvalidParam.WithMessage(ce.Msg))
			} else {
				gateway.FailDef(c, errs.Internal)
			}
			return
		}
		wireBody = audioIn.jsonBody()
		contentType = "application/json"
		// multipart 的 head 不含 input；归一化后重新解析，供 specUsageOf 按字符估算。
		_ = json.Unmarshal(wireBody, &head)
	}

	group := effectiveGroup(k, u)
	snap := buildSnapshot(item, groupDiscount(cat, group))
	promptEst, completionEst := estimateTokens(head, kind, item.MaxOutputTokens)
	// 图片尺寸解析 + 档位归一（唯一入口，见 image_size.go）。
	//
	// 两种写法：`size` 写档位（2K）或像素（2048x1152），`aspect_ratio` 写画幅（16:9）。
	// 历史别名 resolution / image_size 在图片端点上直接拒绝（见 rejectRetiredSizeFields）：
	// 静默忽略等于「用户写了 4K、拿到 1K 图，账单按默认档收」。
	// 必须在 Estimate 之前判：之后判就是冻结→释放。
	var imageSize billing.ImageSize
	if isImageKind(kind) {
		// 尺寸只做「计费解释」，不拒绝任何写法：
		// 支持什么由模型与官方文档决定，网关不替上游判定合法性。
		// 解释不出来的情况会以 anomaly 落账（image_tier_unpriced 等），不影响出站字节。
		imageSize = resolveImageSize(head, snap.SpecPrice)
		// 画幅写错必须 400：以前 parseAspectField 的错误被丢掉，`aspect_ratio:"abc"`
		// 既不报错也不计画幅，用户以为设了 16:9，拿到一张方图而账单一切正常。
		// 放在 Estimate 之前 —— 参数错不该产生冻结与流水。
		if imageSize.InvalidRatio {
			gateway.FailDef(c, errs.InvalidParam.WithMessage(
				"画幅比例写法不合法：请写成 16:9 这样的比例；留空或 auto 表示由模型决定"))
			return
		}
		// 「档位 + 画幅」换算不出像素：在冻结之前拒绝（与异步提交同一判据）。
		// 这一条必须在 Estimate 之前 —— 参数错不该产生冻结、流水与一条 failed 记录。
		if msg := apidoc.GPTImageSizeProblem(head.Model, imageSize.DeclaredTier, imageSize.Ratio); msg != "" {
			gateway.FailDef(c, errs.InvalidParam.WithMessage(msg))
			return
		}
	}
	specUsage := specUsageOf(kind, head, imageSize, imageMaxN(snap.SpecPrice), imageCapsOf(head.Model))
	// 注：这里以前有两道「能力闸门」（stream / layer_decomposition）。
	// 产品决定「模型支持什么由用户与官方文档决定」后已删除：
	// 不支持的组合由上游拒绝，平台只按实际交付结算（stream 回落整段 JSON 时
	// 已有 AnomalyStreamJSONFallback 留痕）。
	//
	// 为什么必须在预检期：这里才「知道是哪个模型」，400 是终局 —— 不冻结、不选路、
	// 不记渠道健康。放到适配器里按模型名写白名单就是第二真相源：运营在管理台改了
	// models.capabilities，适配器那份不会跟着变，两边会打架。
	//
	// 不拦的后果：客户端传 stream:true 拿到一个整段 JSON（非 SSE），
	// SDK 按 SSE 解析直接抛错，而平台记录里是一次 200 成功 —— 用户投诉"流式不可用"
	// 却查不出任何失败。宁可明确 400 并告诉他能用哪个模型。
	amount, perr := billing.Estimate(snap, promptEst, completionEst, specUsage)
	if perr != nil {
		switch {
		case errors.Is(perr, billing.ErrPriceMissing):
			gateway.FailDef(c, errs.PriceNotConfigured)
		case errors.Is(perr, billing.ErrInvalidTier):
			gateway.FailDef(c, errs.InvalidTier)
		case errors.Is(perr, billing.ErrImageDefaultTierUnset):
			// 平台侧配置缺口，但调用方有办法继续（写死 size）：报 400 并说清动作。
			// 归到 PriceNotConfigured 会让用户去查价格，而真正要补的是「默认档」。
			gateway.FailDef(c, errs.InvalidParam.WithMessage(
				"无法确定计费档位：请显式指定 size（如 1K、1024x1024）"))
		case errors.Is(perr, billing.ErrOverMaxSeconds):
			// 时长超过模型级 max_seconds 是调用方问题（换个秒数就能成功），必须 400。
			// 落到 default 会变成 500，用户以为平台故障。
			gateway.FailDef(c, errs.InvalidParam.WithMessage("时长超过模型上限，请缩短后重试"))
		case errors.Is(perr, billing.ErrChargeOverLimit):
			gateway.FailDef(c, errs.RequestQuotaExceeded)
		case errors.Is(perr, billing.ErrSpecUnsupported):
			gateway.FailDef(c, errs.EndpointUnsupported)
		default:
			gateway.FailDef(c, errs.Internal)
		}
		return
	}

	// 路由预检：候选为空必须在冻结前拦截（铁律：不建不可恢复的冻结）。
	candidates, err := SelectCandidates(head.Model, group)
	if err != nil {
		gateway.FailDef(c, errs.Internal)
		return
	}
	if len(candidates) == 0 {
		// 候选为空是运营侧事实（模型没绑渠道 / 全被冷却），对外只表达「这个模型现在用不了」。
		// 内部必须留下可定位的事实：只报 503 会让“模型明明绑了渠道”变成无法排查的黑洞。
		logger.L().Warn("模型没有可用渠道",
			zap.String("model", head.Model),
			zap.String("group", group),
			zap.Uint64("key_id", k.ID),
			zap.String("user_group", u.Group))
		gateway.FailDef(c, errs.ModelUnavailable)
		return
	}
	// /v1/responses 仅 OpenAI 兼容渠道（§4.3.1 L383）：非 openai 渠道不静默回落。
	if kind == kindResponses {
		candidates = filterCandidatesByAdapter(candidates, "openai")
		if len(candidates) == 0 {
			gateway.FailDef(c, errs.EndpointUnsupported)
			return
		}
	}

	// TTS 入参归一化（Phase B）：选路成功后才上传参考音频。
	//
	// 放在 Freeze 之前：
	//   - 无可用渠道、价格缺失、估算失败都不会消耗用户上传额度；
	//   - 上传失败时尚未冻结，无需释放。
	if audioIn != nil && audioIn.pendingRef != nil {
		if err := materializeAudioSpeechReference(c, audioIn); err != nil {
			var ce *CallerParamError
			if errors.As(err, &ce) {
				gateway.FailDef(c, errs.InvalidParam.WithMessage(ce.Msg))
			} else {
				gateway.FailDef(c, errs.Internal)
			}
			return
		}
		wireBody = audioIn.jsonBody()
	}

	// 渠道交付能力过滤：把「上游根本做不出这个尺寸」的候选先摘掉。
	//
	// 在这里而不是适配器里，是因为冻结发生在下一行：适配器要到 dispatch 才被调用，
	// 那时钱已经冻了、图已经承诺了，再 400 就是一次无效流水。
	idemKey := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if len([]rune(idemKey)) > 128 {
		gateway.FailDef(c, errs.InvalidParam.WithMessage("Idempotency-Key 最多 128 个字符"))
		return
	}
	// 两级原子预扣。
	sess, err := billingService().Freeze(c.Request.Context(), billing.FreezeInput{
		UserID: u.ID, KeyID: k.ID, Model: head.Model, Modality: modality, Group: group,
		IP: c.ClientIP(), RequestID: c.GetHeader("X-Request-Id"), IsStream: head.Stream.Bool(),
		Snapshot: snap, Amount: amount,
		PromptEst: promptEst, CompletionEst: completionEst,
		// 计费维度随冻结一起落库：回收期只有这一行可读（见 FreezeInput.Estimate）。
		Estimate: specUsage,
		// 入口时刻由 handler 传入：Freeze 发生在鉴权/读体/定价/选路之后，
		// 在这里取 now() 会把这几个阶段的实际等待时间漏掉。
		StartedAt: startedAt,
		CallKind:  CallKindSync,
		// 同步链路的幂等键：同一个 Key 在同一个端点上只建一次计费记录。
		//
		// 作用域取路由模板（而不是完整路径）：`/v1/images/generations` 与
		// `/v1/images/edits` 是两个不同的端点，同一个键在两边互不影响；
		// 用模板还能避免把路径参数（任务号之类）算进作用域。
		IdemKey:   idemKey,
		IdemScope: strings.TrimSpace(c.FullPath()),
	})
	if err != nil {
		// 重复提交：不扣第二次钱，把首次的记录号告诉调用方。
		// 用 409 而不是 200 重放：同步端点可能返回 base64 图片（几 MB），
		// 平台不存响应体，回放就必须再造一次，那是另一套真值源。
		var idem *billing.ErrIdemReplay
		if errors.As(err, &idem) {
			// 重复提交也把首次的 usage id 交给客户端，账单页可直接打开同一条记录。
			c.Header("X-Lingdong-Usage-Id", strconv.FormatUint(idem.UsageID, 10))
			// 措辞不写"相同请求"：平台**没有存请求体**，无法判断这次是不是同一个请求。
			// 同一个键换了参数再来，结论仍然是"这个键已经用过"（否则幂等就靠猜）。
			gateway.FailDef(c, errs.IdempotentReplay.WithMessage(fmt.Sprintf(
				"该 Idempotency-Key 已经用于本接口的一次请求（计费记录 #%d），本次未重复扣费；如需发起新请求请换一个 Key",
				idem.UsageID)))
			return
		}
		if errors.Is(err, billing.ErrKeyLimitBalanceCap) {
			// 托管密钥顶额且提额已达余额硬顶：语义是"充值即可恢复"，
			// 复用 402 码但给明确行动指引；必须放在 ErrInsufficientQuota 之前。
			gateway.FailDef(c, errs.InsufficientBalance.WithMessage("密钥消费上限已达账户余额上限，充值后自动恢复"))
			return
		}
		if errors.Is(err, billing.ErrInsufficientQuota) {
			gateway.FailDef(c, errs.InsufficientBalance)
			return
		}
		gateway.FailDef(c, errs.Internal)
		return
	}
	// 冻结已成立：从这里到本函数返回，任何 panic 都必须把冻结退掉。
	//
	// middleware.Recover 只回 500、不动账，于是 panic 的请求会停在 pending，
	// 20 分钟后被回收任务按"估算"补账 —— 而那条路径在历史上是最坏值口径。
	// 用户看到的是 500，账单却是一笔扣费，且没有任何地方能把两者对上。
	//
	// 不在这里判断"是否已结算"：Settle 成功与否由 ledger 的 status 决定，
	// ReleaseByUsageID 自己对已终态的 usage 返回 released=false（幂等）。
	defer guardFreezeOnPanic(c, sess)
	// 计费记录号是所有客户端（同步/SSE）统一的对账入口；响应头在 dispatch 前
	// 写出，流式客户端也能在首帧前读到。任务链路由 TaskFlat.usage_id 提供。
	c.Header("X-Lingdong-Usage-Id", strconv.FormatUint(sess.UsageID, 10))
	// 报文采集器绑定到本次 usage；正文在响应写出之后落库（不影响客户端等待时间）。
	//
	// 采集器拿的是**客户端原文**（req_raw）；实际出站报文由下面的传输层 tap
	// 采集到 upstream_raw。两者分开存，排障时才能看出平台改了什么。
	rec := newIORecorder(kind, u.ID, body, head.Stream.Bool(), startedAt)
	if rec != nil {
		rec.bindUsage(sess.UsageID)
		attach(c, rec)
		// 落库**只在这里**注册一个 defer，不再在每条返回路径上手写 persistIO。
		//
		// 为什么必须等到函数返回：错误响应体是 response.serialize 在返回前写出的，
		// 早期那些「先 persist 再写响应」的调用点会让失败报文永远存不下来。
		// 顺带把 36 处重复调用收成一处（原来漏一处就少落一条报文）。
		defer persistIO(c)
		// 出站报文由**传输层 tap**采集：覆盖 codec 转码、multipart 直链化、
		// failover 换候选与各适配器自己的重建体 —— 手写埋点永远会漏某一条路径。
		// tap 只读 req.GetBody()，不消费原 body（读掉它上游会收到空体）。
		c.Request = c.Request.WithContext(netguard.WithBodyTap(c.Request.Context(), rec))
	}

	// 对话端点的思考参数是“调用方可见、上游不可见”：在这里剥离并按模型预设注入。
	// 放在冻结/选路之后、派发之前：它不影响计费，也不能改变渠道选择。
	if kind == kindChat && json.Valid(wireBody) {
		wireBody = applyReasoningInjection(head.Model, wireBody)
	}
	dispatch(c, kind, sess, candidates, wireBody, contentType, specUsage, head.Stream.Bool(),
		promptCompletionEst{Prompt: promptEst, Completion: completionEst}, billingModeOf(item), head.Model, codec,
		declaredImageCount(head, imageMaxN(snap.SpecPrice), snap.SpecPrice.MaxN != nil && *snap.SpecPrice.MaxN > 0), &imageSize)
}

// upstreamKind 把「协议变体端点」归一为上游实际使用的端点语义。
//
// 应用的判定只有四件事：**适配器方法选择、token 估算、能否按 token 计费、流式走哪条分支**。
// 不归一的话，规格渠道会拿一个没有 EndpointKey 的端点去查能力表 → 全部判"不支持"；
// estimateTokens 落进 default 返回 (0,0) → 冻结 0 元、结算被 3 倍截顶。
//
// **边界（这条划错会静默把请求打到错的上游）**：上游路径（specOf）、响应 id/model 改写
// （shapeRules）、规格用量（specUsageOf）、图片判定必须用**对外 kind**。
// 例如 responses/compact 的 ukind 是 responses（同一个适配器方法、同一套 usage），
// 但它的上游路径是 /v1/responses/compact —— 拿 ukind 去取路径会打到 /v1/responses。
func upstreamKind(k endpointKind) endpointKind {
	switch k {
	case kindMessages:
		return kindChat
	case kindResponsesCompact:
		// 适配器方法、token 估算、计费闸、流式分支全部按 responses 走：
		// compact 只是"在 responses 上做上下文压缩"，上游语义完全相同。
		return kindResponses
	case kindGeminiGenerate:
		// Gemini 入站但上游说 OpenAI：解码后的请求体就是 chat 请求，
		// 能力判定/方法选择/估算都必须按 chat 走（否则规格渠道会判"不支持"）。
		return kindChat
	case kindGeminiEmbedContent:
		return kindEmbeddings
	default:
		return k
	}
}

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
		adapter, ok := GetAdapter(cand.Channel.AdapterID)
		if !ok {
			// 必须说清是「不存在 / 已停用 / 内容非法」：三者要改的东西完全不同，
			// 而这句话是运营在调用记录里唯一能看到的原因。
			lastErr = adapterMissReason(cand.Channel.AdapterID)
			skippedNoAdapter++
			continue
		}
		if !adapterSupports(adapter, ukind) {
			lastErr = fmt.Sprintf("渠道 %d（%s）不支持端点 %s", cand.Channel.ID, cand.Channel.AdapterID, kindLabel(kind))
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
		req := &RelayRequest{Model: cand.UpstreamModel, ModelID: modelID, Body: attemptBody, ContentType: attemptCT,
			ImageSize: imageSizeFor(imageSize, kind)}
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
		if strings.HasPrefix(cand.Channel.AdapterID, "plugin:") {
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
					zap.String("adapter", cand.Channel.AdapterID),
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
				cm.setErr(callerErr.Error(), CallerMessageOf(err, cand.Channel, ref.Key), cand.Channel, ref.Key)
				releaseSession(c, sess, http.StatusBadRequest, cand, "", start, cm.errMsg, cm)
				gateway.FailDef(c, errs.InvalidParam.WithMessage(cm.errMsg))
				return
			}
			// 同步桥接等待超时：上游没错、渠道也没坏，是「我们不愿再等」。
			// 必须 504 且**不换渠道重试**——换一个渠道就要重新提交一次上游任务，
			// 等于为一个注定超时的请求再付一次上游成本。
			var syncTO *SyncWaitTimeoutError
			if errors.As(err, &syncTO) {
				cm.setErr(syncTO.Error(), syncTO.Error(), cand.Channel, ref.Key)
				// 409 而不是 504：任务**已经提交给上游**了，只是我们不愿再等。
				// 504 在主流 SDK 的重试白名单里，自动重试会再提交一次任务、
				// 再计一次费 —— 用户拿到两份产物，平台付两次成本。
				releaseSession(c, sess, http.StatusConflict, cand, syncTO.TaskID, start, cm.errMsg, cm)
				gateway.FailDefMsg(c, errs.UpstreamResultUnknown, cm.errMsg)
				return
			}
			// 提交歧义：上游可能已经受理（网络中断/5xx），换渠道重试会再付一次上游钱。
			// 502 但不换渠道 + 打 submit_ambiguous 供对账筛出这批记录。
			var amb *AmbiguousSubmitError
			if errors.As(err, &amb) {
				cm.setErr(amb.Error(), amb.Error(), cand.Channel, ref.Key)
				cm.anomaly = appendFlag(cm.anomaly, model.AnomalySubmitAmbiguous)
				recordAttempt(cand, ref, outcomeUpstream, 0)
				r.Release()
				releaseSession(c, sess, http.StatusBadGateway, cand, "", start, cm.errMsg, cm)
				gateway.FailDefMsg(c, errs.UpstreamSubmitAmbiguous,
					"上游提交结果未知，任务可能已创建；请勿直接重试，先到调用记录确认")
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
				cm.setErr(imgTO.Error(), imgTO.Error(), cand.Channel, ref.Key)
				cm.anomaly = model.AnomalySubmitAmbiguous
				recordAttempt(cand, ref, outcomeInternal, 0)
				r.Release()
				// 409 而不是 504：上游可能已经出图并计费，504 会诱发自动重试，
				// 于是「再生成一次 + 再付一次」。文案与码同源，不再自相矛盾。
				releaseSession(c, sess, http.StatusConflict, cand, "", start, cm.errMsg, cm)
				gateway.FailDefMsg(c, errs.UpstreamResultUnknown,
					"请求超时未返回结果，可能已生成；请勿直接重试（会产生第二次费用），"+
						"稍后在调用记录/产物列表确认")
				return
			}
			// 上游响应体超限：**不换渠道**。
			//
			// 每个渠道回的都是同一个超大垃圾体，重试只是把 N 家都撞一遍，
			// 而图片/长文本端点每次真实出站都要付上游成本。二进制流式路径
			// （writeResponse 处）早已这样处置，这里补上同步 JSON 路径 ——
			// 在此之前它经 classify 落 outcomeUpstream，会先换 key 再换渠道。
			if errors.Is(err, ErrUpstreamBodyTooLarge) {
				cm.setErr(err.Error(), "上游响应体超过上限，已停止重试", cand.Channel, ref.Key)
				recordAttempt(cand, ref, outcomeUpstream, 0)
				r.Release()
				releaseSession(c, sess, http.StatusBadGateway, cand, "", start, cm.errMsg, cm)
				gateway.FailDefMsg(c, errs.UpstreamBodyError,
					"上游返回的响应过大，本次未产生结果，未扣费；请勿直接重试")
				return
			}
			// 多模态上游一提交就可能计费：连接中断时不换渠道，避免重复生成/重复上游成本。
			if !failoverAllowed(kind) {
				cm.setErr(err.Error(), "上游连接中断，结果未知", cand.Channel, ref.Key)
				cm.anomaly = appendFlag(cm.anomaly, model.AnomalySubmitAmbiguous)
				r.Release()
				releaseSession(c, sess, http.StatusBadGateway, cand, "", start, cm.errMsg, cm)
				gateway.FailDefMsg(c, errs.UpstreamSubmitAmbiguous,
					"上游连接中断，任务可能已提交；请勿直接重试，先到调用记录确认")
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
					detail := out.UserMessage()
					if up := strings.TrimSpace(out.Code + " " + out.Message); up != "" {
						detail += "（上游：" + up + "）"
					}
					cm.setErr(string(resp.body), detail, cand.Channel, ref.Key)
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
					recordAttempt(cand, ref, outcomeUpstream, http.StatusBadGateway)
					cm.setErr(string(resp.body), msg, cand.Channel, ref.Key)
					cm.anomaly = joinFlags([]string{cm.anomaly, model.AnomalyUpstreamBodyError})
					releaseSession(c, sess, http.StatusBadGateway, cand, "", start, cm.errMsg, cm)
					persistIO(c)
					gateway.FailDefMsg(c, errs.UpstreamBodyError,
						"上游返回了错误（本次未产生结果，未扣费），请稍后重试")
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
					cm.setErr(werr.Error(), "上游音频体超过上限（"+werr.Error()+"）", cand.Channel, ref.Key)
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
					cm.setErr(cerr.Message, cerr.Message, cand.Channel, ref.Key)
					releaseSession(c, sess, cerr.Status, cand, "", start, cm.errMsg, cm)
					gateway.Fail(c, cerr.Status, cerr.Code, cerr.Message)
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
			recorderOf(c).deliver(resp.body)
			n, werr := writeResponse(c, resp)
			cm.respSize = n
			if werr == nil && n < int64(len(resp.body)) {
				werr = io.ErrShortWrite
			}
			if werr != nil {
				cm.setErr(werr.Error(), werr.Error(), cand.Channel, ref.Key)
				if n == 0 {
					releaseSession(c, sess, statusClientClosed, cand, "", start,
						"客户端断开，响应未送出："+werr.Error(), cm)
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
		cm.setErr(string(resp.body), upstreamSnippet(resp.body, cand.Channel, ref.Key), cand.Channel, ref.Key)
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
			gateway.FailDef(c, errs.ServiceUnavailable.WithMessage(fmt.Sprintf(
				"服务暂时不可用（HTTP %d），本次未扣费，请稍后重试", resp.status)))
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

// kindLabel 返回端点的可读名称（仅用于错误文案与日志，不参与判定）。
func kindLabel(kind endpointKind) string {
	switch kind {
	case kindChat:
		return "chat/completions"
	case kindCompletions:
		return "completions"
	case kindEmbeddings:
		return "embeddings"
	case kindImagesGenerations:
		return "images/generations"
	case kindImagesEdits:
		return "images/edits"
	case kindImagesVariations:
		return "images/variations"
	case kindAudioSpeech:
		return "audio/speech"
	case kindAudioTranscriptions:
		return "audio/transcriptions"
	case kindAudioTranslations:
		return "audio/translations"
	case kindModerations:
		return "moderations"
	case kindRerank:
		return "rerank"
	case kindResponses:
		return "responses"
	case kindMessages:
		return "messages"
	case kindResponsesCompact:
		return "responses/compact"
	case kindGeminiGenerate:
		return "gemini/generate-content"
	case kindGeminiEmbedContent:
		return "gemini/embed-content"
	default:
		return "unknown"
	}
}

// slotReleaser 把「只释放一次」包成幂等操作：限流槽位重复释放会把额度放大。
type slotReleaser struct {
	once sync.Once
	fn   func()
}

func (r *slotReleaser) Release() {
	if r == nil || r.fn == nil {
		return
	}
	r.once.Do(r.fn)
}

// relayResult 是派发结果的统一视图（JSON 或二进制体 + 解析出的上游用量）。
type relayResult struct {
	status int
	ctype  string
	body   []byte
	// stream 非 nil 时 body 为空：大二进制体（TTS 音频）边收边发，不整段驻留内存。
	// 结算口径不变（先完整发送再结算，§4.3.4 规则5），只是不再先收完再发。
	stream io.ReadCloser
	usage  UsageInfo
}

// invokeEndpoint 调用适配器：多模态端点走通用透传，其余走专用方法。
//
// path 由调用方按**对外 kind** 给出（而不是在这里用 kind 现查）：kind 是归一后的
// 上游语义（compact → responses），拿它去 specOf 会取到 /v1/responses；
// 而上游真正要打的是 /v1/responses/compact。路径归路径、语义归语义。
func invokeEndpoint(ctx context.Context, a Adapter, kind endpointKind, path string, cfg *ChannelConfig, req *RelayRequest) (*relayResult, error) {
	if path != "" {
		raw, err := a.Forward(ctx, cfg, req, path)
		if err != nil {
			return nil, err
		}
		ct := raw.ContentType
		if ct == "" {
			ct = "application/json"
		}
		// 桥接链路回传的产物时长：有值时作为上游用量交给结算，
		// 让"按秒计费"落在**实际生成秒数**上而不是请求参数上。
		var usage UsageInfo
		if raw.DurationSecs > 0 {
			usage.AudioDurationSecs = raw.DurationSecs
		}
		// 没有 extract.duration 的规格（上游查询接口不给时长）：从音频头读。
		// 这是按秒计费在没有上游时长时的最后一道真实来源；读不出来就是 0，
		// 由结算按最低消费兜底并记 anomaly —— 绝不拿"请求要了 5 秒"冒充产物 5 秒。
		if usage.AudioDurationSecs == 0 && kind == kindAudioSpeech && len(raw.Body) > 0 {
			usage.AudioDurationSecs = AudioDurationSecs(raw.Body)
		}
		if raw.Stream != nil {
			// 二进制流式体：usage 恒为上游给不出（音频没有 token 用量），
			// 计费口径来自请求侧估算（specUsage），这里不解析。
			return &relayResult{status: raw.StatusCode, ctype: ct, stream: raw.Stream, usage: usage}, nil
		}
		if parsed := ParseUsage(raw.Body); parsed.HasTokenUsage() || parsed.AudioDurationSecs > 0 {
			// 整块搬用量而不是逐字段赋值：逐字段写法每新增一条通道就要记得加一行，
			// 漏了就是"上游报了、账单没算"（CacheWrite5m/1h 与 ImageTokens 曾经如此）。
			// 只有 AudioDurationSecs 例外：raw.DurationSecs（规格 extract.duration）
			// 是上游**显式**给的产物时长，优先于响应体里的 duration 字段。
			dur := usage.AudioDurationSecs
			usage.Usage = parsed.Usage
			if dur > 0 {
				usage.AudioDurationSecs = dur
			}
			usage.Source, usage.Raw = parsed.Source, parsed.Raw
		}
		return &relayResult{status: raw.StatusCode, ctype: ct, body: raw.Body, usage: usage}, nil
	}
	resp, err := callAdapter(ctx, a, kind, cfg, req)
	if err != nil {
		return nil, err
	}
	return &relayResult{status: resp.StatusCode, ctype: "application/json", body: resp.Body, usage: ParseUsage(resp.Body)}, nil
}

// writeResponse 写出二进制/非 JSON 响应；返回 error 表示未完整发送。
//
// 区分「客户端断开」与「上游体超限」：两者的处置完全不同——
// 前者是用户取消（499、全额释放），后者是上游违约（502、全额释放 + 渠道健康度）。
// 用布尔值表达会把超限误记成客户端断开，运维永远查不到真实原因。
func writeResponse(c *gin.Context, r *relayResult) (int64, error) {
	if r.ctype != "" {
		c.Header("Content-Type", r.ctype)
	}
	c.Status(r.status)
	if r.stream != nil {
		defer r.stream.Close()
		// 用 32KiB 定长缓冲直传：既不攒整段音频，也让客户端逐块收到。
		buf := make([]byte, 32*1024)
		n, err := io.CopyBuffer(c.Writer, r.stream, buf)
		if err != nil {
			// 返回已写出的字节数：调用方要拿它记"音频实际多大"。
			// 记 0 会让调用记录里出现"mime=audio/mpeg · 0 B"这种自相矛盾的行。
			return n, err
		}
		if f, ok := c.Writer.(http.Flusher); ok {
			f.Flush()
		}
		return n, nil
	}
	n, err := c.Writer.Write(r.body)
	return int64(n), err
} // failoverAllowed 区分「可安全重试的只读/同步文本」与「一提交就可能计费的多模态」。
// 图片/语音上游收到 5xx 或连接重置时，可能已经完成提交；换渠道等于再付一次上游成本。
func failoverAllowed(kind endpointKind) bool {
	switch kind {
	case kindImagesGenerations, kindImagesEdits, kindImagesVariations,
		kindAudioSpeech, kindAudioTranscriptions, kindAudioTranslations:
		return false
	default:
		return true
	}
}
