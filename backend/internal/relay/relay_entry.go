package relay

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/gateway"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/model"
	"lingdong-api/internal/modelcap"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/netguard"
	"lingdong-api/internal/relay/conv"
	"lingdong-api/internal/service/apikey"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/pricing"
)

// relayRequest 是网关端点统一流程：鉴权已完成 → 白名单 → 定价预检 → 选路预检 → 冻结 → 派发 → 结算。
func relayRequest(c *gin.Context, kind endpointKind) {
	relayRequestIn(c, kind, nil)
}

const relayPreloadedBodyKey = "relay_preloaded_body"

// SetPreloadedBody 让进程内调用方（/api/canvas-llm 网关）把已读取/改写后的请求体直接交给 relay，
// 避免 64MiB 对话请求被二次 ReadAll 拷贝；仍按端点上限校验长度。
func SetPreloadedBody(c *gin.Context, body []byte) {
	c.Set(relayPreloadedBodyKey, body)
}

// applyASRRuleMaxSeconds 用 ASR 能力规则覆盖计费快照的时长上限。
//
// rules.asr.maxAudioSeconds > 0 时它是模型上限的唯一真相；规则未声明/0 时保留
// spec.max_seconds 作为计费最坏上限（与字段帮助口径一致）。
func applyASRRuleMaxSeconds(snap *billing.Snapshot, rules modelcap.Rules) {
	if snap == nil || rules.ASR == nil || rules.ASR.MaxAudioSeconds <= 0 {
		return
	}
	if snap.SpecPrice.Kind != billing.SpecKindPerSecond {
		return
	}
	max := rules.ASR.MaxAudioSeconds
	snap.SpecPrice.MaxSeconds = &max
}

// applyAudioCaptionRuleMaxSeconds 用 audioCaption 能力规则覆盖计费快照的时长上限。
func applyAudioCaptionRuleMaxSeconds(snap *billing.Snapshot, rules modelcap.Rules) {
	if snap == nil || rules.AudioCaption == nil || rules.AudioCaption.MaxAudioSeconds <= 0 {
		return
	}
	if snap.SpecPrice.Kind != billing.SpecKindPerSecond {
		return
	}
	max := rules.AudioCaption.MaxAudioSeconds
	snap.SpecPrice.MaxSeconds = &max
}

// relayBodyLimitFor 是 relay 读体的唯一上限选择：对话补全与执行节点网关同用 MaxChatBodyBytes。
func relayBodyLimitFor(kind endpointKind, contentType string) int64 {
	if acceptsMultipartInput(kind, contentType) {
		// multipart 端点的整包上限同样来自上传配置（不再有第二个常量）。
		return middleware.UploadBodyCap()
	}
	switch kind {
	case kindChat, kindMessages:
		return middleware.MaxChatBodyBytes
	default:
		return middleware.MaxRelayBodyBytes
	}
}

func readRelayBody(c *gin.Context, kind endpointKind, contentType string) (body []byte, tooLarge bool, err error) {
	limit := relayBodyLimitFor(kind, contentType)
	if raw, ok := c.Get(relayPreloadedBodyKey); ok {
		if preloaded, ok := raw.([]byte); ok {
			if int64(len(preloaded)) > limit {
				return nil, true, nil
			}
			return preloaded, false, nil
		}
	}
	return readRequest(c.Request.Body, limit)
}

// relayRequestIn 在统一流程前面加了「入站线格式解码」。
//
// codec 为 nil 时与改造前**逐字节一致**（OpenAI 入站直接透传）；
// 非 nil 时先把请求体解成 OpenAI Chat 形状，之后所有判定都作用在解码后的请求体上
// —— 这一点很关键：定价、冻结、模态白名单、渠道能力判定今天都只认 OpenAI 字段，
// 让它们各自去理解第二种协议就等于写出第二、第三份真相源。
func relayRequestIn(c *gin.Context, kind endpointKind, codec ingressCodec) {
	relayRequestFlow(c, kind, codec, false)
}

// relayRequestFlow 允许 noBilling 跳过网关自身的冻结/结算：
// 画布统一任务内核在创建批次时已完成预扣，执行期只走预检、选路与派发。
func relayRequestFlow(c *gin.Context, kind endpointKind, codec ingressCodec, noBilling bool) {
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
	body, tooLarge, err := readRelayBody(c, kind, contentType)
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
	// 音频能力预检：按 model_capabilities.rules 在冻结前拦截参数错误与超限，
	// 既保证错误码可分流，也避免把必然失败的请求发到上游消耗密钥限流配额。
	var audioRules modelcap.Rules
	if kind == kindAudioSpeech || kind == kindAudioTranscriptions || kind == kindAudioTranslations || kind == kindAudioCaptions {
		audioRules = loadModelRules(head.Model)
		if kind == kindAudioSpeech && audioIn != nil {
			if def, bad := validateTTSSpeechRequest(audioRules, audioIn.fields); bad {
				gateway.FailDef(c, def)
				return
			}
		}
		if kind == kindAudioTranscriptions || kind == kindAudioTranslations {
			if def, bad := validateASRRequest(audioRules, body, contentType, &head); bad {
				gateway.FailDef(c, def)
				return
			}
		}
		if kind == kindAudioCaptions {
			if def, bad := validateAudioCaptionRequest(audioRules, body, contentType, &head); bad {
				gateway.FailDef(c, def)
				return
			}
		}
	}
	// 平台自定义音色解析：必须在冻结前完成（不存在/未就绪/模型不匹配都不该产生冻结）。
	var platformVoice *VoiceRef
	if kind == kindAudioSpeech && audioIn != nil {
		if voiceName, ok := audioIn.fields["voice"].(string); ok && strings.TrimSpace(voiceName) != "" {
			ref, verr := ResolvePlatformVoice(c.Request.Context(), u.ID, head.Model, voiceName)
			if verr != nil {
				if def, ok := errs.AsDef(verr); ok {
					gateway.FailDef(c, def)
				} else {
					gateway.FailDef(c, errs.Internal)
				}
				return
			}
			platformVoice = ref
		}
	}

	group := effectiveGroup(k, u)
	snap := buildSnapshot(item, groupDiscount(cat, group))
	// ASR 时长上限唯一来源是 rules.asr.maxAudioSeconds：规则 >0 时覆盖计费快照，
	// 保证冻结/结算/ChargeCeiling 与模型能力配置一致（规则未声明时保留 spec 兜底）。
	if kind == kindAudioTranscriptions || kind == kindAudioTranslations {
		applyASRRuleMaxSeconds(&snap, audioRules)
	}
	if kind == kindAudioCaptions {
		applyAudioCaptionRuleMaxSeconds(&snap, audioRules)
	}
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
	// ASR 按字节折算的时长是「上限」而非真实时长：超过模型 max_seconds 时按上限冻结，
	// 不能拿上限去撞严格阈值把高码率但时长短的合法录音误拒（真实时长由音频头探测优先给出）。
	if (kind == kindAudioTranscriptions || kind == kindAudioTranslations || kind == kindAudioCaptions) && snap.SpecPrice.MaxSeconds != nil &&
		*snap.SpecPrice.MaxSeconds > 0 && specUsage.AudioDurationSecs > *snap.SpecPrice.MaxSeconds {
		specUsage.AudioDurationSecs = *snap.SpecPrice.MaxSeconds
	}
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
	// 平台音色：强制路由到创建它的渠道/适配器/上游模型，不回退其他渠道。
	if platformVoice != nil {
		cand, cerr := SelectCandidateForVoice(head.Model, platformVoice)
		if cerr != nil {
			gateway.FailDef(c, errs.Internal)
			return
		}
		if cand == nil {
			gateway.FailDef(c, errs.VoiceUnavailable)
			return
		}
		candidates = []Candidate{*cand}
		if audioIn != nil {
			audioIn.fields["voice"] = platformVoice.UpstreamVoiceID
			wireBody = audioIn.jsonBody()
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

	var sess *billing.Session
	if !noBilling {
		idemKey := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
		if len([]rune(idemKey)) > 128 {
			gateway.FailDef(c, errs.InvalidParam.WithMessage("Idempotency-Key 最多 128 个字符"))
			return
		}
		// 两级原子预扣。
		sess, err = billingService().Freeze(c.Request.Context(), billing.FreezeInput{
			UserID: u.ID, KeyID: k.ID, Model: head.Model, Modality: modality, Group: group,
			// 项目归属只来自进程内 context（canvasapi 内部 relay 注入），不读请求头：
			// 公开 /v1 请求没有该键，自然为空，不存在伪造归属的入口。
			ProjectID:         c.GetString("project_id"),
			ActorUserID:       c.GetUint64("actor_user_id"),
			CanvasOperationID: c.GetString("canvas_operation_id"),
			IP:                c.ClientIP(), RequestID: c.GetHeader("X-Request-Id"), IsStream: head.Stream.Bool(),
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
		// 冻结已成立：通知调用方释放配额准入锁（仅释放到自己 Freeze 完成，不覆盖上游耗时）。
		runAfterFreeze(c.Request.Context())
	}

	// 对话端点的思考参数是“调用方可见、上游不可见”：在这里剥离并按模型预设注入。
	// 放在冻结/选路之后、派发之前：它不影响计费，也不能改变渠道选择。
	// kindMessages/kindGeminiGenerate 经 codec 转成内部 Chat 报文，同样需要应用模型规则；
	// 它们无模型规则时保留客户端原生 reasoning_effort（preserveClient=true）。
	if (kind == kindChat || kind == kindMessages || kind == kindGeminiGenerate) && json.Valid(wireBody) {
		wireBody = applyReasoningInjection(head.Model, wireBody, kind != kindChat)
	}
	dispatch(c, kind, sess, candidates, wireBody, contentType, specUsage, head.Stream.Bool() && !noBilling,
		promptCompletionEst{Prompt: promptEst, Completion: completionEst}, billingModeOf(item), head.Model, codec,
		declaredImageCount(head, imageMaxN(snap.SpecPrice), snap.SpecPrice.MaxN != nil && *snap.SpecPrice.MaxN > 0), &imageSize)
}

// ExecuteCanvasImageNoBilling 以「创建批次时已预扣」的语义执行同步图片生成：
// 完整保留预检、选路与派发（含渠道健康与 failover），只跳过网关自身的冻结与结算。
func ExecuteCanvasImageNoBilling(c *gin.Context) {
	relayRequestFlow(c, kindImagesGenerations, nil, true)
}

// ExecuteCanvasSpeechNoBilling 同上，用于同步语音合成。
func ExecuteCanvasSpeechNoBilling(c *gin.Context) {
	relayRequestFlow(c, kindAudioSpeech, nil, true)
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
	case kindAudioCaptions:
		return "audio/captions"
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
