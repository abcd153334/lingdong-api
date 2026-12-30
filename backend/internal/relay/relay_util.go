package relay

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/apidoc"
	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/money"
	"lingdong-api/internal/pkg/textx"
	"lingdong-api/internal/service/billing"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/pricing"
)

// upstreamSnippet 截取上游错误体片段用于落库（usages.error_msg）。
//
// 与 CallerMessage 同一实现（脱敏 → 按 rune 截断 → 同一上限），差别只是入口收 []byte。
// 两条路径各写一份规则的后果，是「响应里已脱敏、账单里没脱敏」这种半修。
func upstreamSnippet(body []byte, ch *model.Channel, key string) string {
	if len(body) == 0 {
		return ""
	}
	return CallerMessage(string(body), ch, key)
}

// displayModality 把模态枚举翻成中文（仅用于错误文案）。
func displayModality(m string) string {
	switch strings.TrimSpace(m) {
	case "chat":
		return "对话"
	case "image":
		return "图像"
	case "video":
		return "视频"
	case "audio":
		return "音频"
	case "asr":
		return "语音识别"
	case "audioCaption":
		return "音频标注"
	case "music":
		return "音乐"
	case "embedding":
		return "向量"
	case "rerank":
		return "重排"
	case "moderation":
		return "审核"
	}
	if m == "" {
		return "未知"
	}
	return m
}

// filterCandidatesByAdapter 只保留指定适配器的候选（/v1/responses 仅 OpenAI 兼容渠道）。
// 渠道为空的候选直接丢弃：它在后续流程里必然 panic 或被跳过，留在这里只会让错误更难读。
func filterCandidatesByAdapter(cands []Candidate, adapterID string) []Candidate {
	out := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if c.Channel != nil && c.AdapterID == adapterID {
			out = append(out, c)
		}
	}
	return out
}

// ParseUsage 解析 OpenAI 兼容响应体中的 usage（缺失返回空用量）。
func ParseUsage(payload []byte) UsageInfo {
	if len(payload) == 0 {
		return UsageInfo{}
	}
	var p struct {
		Usage    json.RawMessage `json:"usage"`
		Duration *float64        `json:"duration"` // ASR 响应时长（秒）
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return UsageInfo{}
	}
	out := UsageInfo{}
	if p.Duration != nil && *p.Duration > 0 {
		out.AudioDurationSecs = int64(*p.Duration + 0.5)
	}
	// 只认顶层 usage：嵌在 data 下的同名结构必须由 response_path 显式取出来。
	// 若在这里递归找，运营配了 response_path 反而会被"双重解析"覆盖。
	if len(p.Usage) == 0 || string(p.Usage) == "null" {
		return out
	}
	// 上游 usage 原文（复核用）：截断到 2000 字符，避免上游把整段报文塞进 usage 字段。
	out.Raw = textx.TruncateRunes(string(p.Usage), 2000)

	// 语义判定：有 prompt_tokens → OpenAI；只有 input_tokens → Anthropic。
	// 这个标记决定 base 怎么算（OpenAI 的 prompt 已含缓存/图片通道，Anthropic 不含），
	// 判错会让缓存请求的计费差近一倍，所以必须显式识别，不能一律按 OpenAI 兜底。
	var probe struct {
		PromptTokens *int64 `json:"prompt_tokens"`
		InputTokens  *int64 `json:"input_tokens"`
	}
	_ = json.Unmarshal(p.Usage, &probe)
	if probe.PromptTokens == nil && probe.InputTokens != nil {
		// 先判 Responses：它的 input_tokens 与 OpenAI 的 prompt_tokens 同义（已含缓存），
		// 而 Anthropic 的不含。判别必须窄（见 usage_responses.go），否则会把 Anthropic
		// 的真实用量按 OpenAI 语义算 —— 反方向的错账。
		if u, ok := usageFromResponses(p.Usage); ok {
			u.Raw = out.Raw
			return u
		}
		out.Semantic = billing.SemanticAnthropic
		var an struct {
			InputTokens              int64 `json:"input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			CacheCreation            *struct {
				Ephemeral5m int64 `json:"ephemeral_5m_input_tokens"`
				Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
		}
		if err := json.Unmarshal(p.Usage, &an); err != nil {
			return out
		}
		out.PromptTokens, out.CompletionTokens = an.InputTokens, an.OutputTokens
		out.CacheTokens = an.CacheReadInputTokens
		if an.CacheCreation != nil {
			// 新版分档上报：5m / 1h 各自的写入量，直接采用。
			out.CacheWrite5mTokens = an.CacheCreation.Ephemeral5m
			out.CacheWrite1hTokens = an.CacheCreation.Ephemeral1h
		} else {
			// 旧版只有一个 cache_creation_input_tokens：按 5 分钟档算（默认 TTL）。
			out.CacheWrite5mTokens = an.CacheCreationInputTokens
		}
		return out
	}

	out.Semantic = billing.SemanticOpenAI
	var oa struct {
		PromptTokens        int64 `json:"prompt_tokens"`
		CompletionTokens    int64 `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int64 `json:"cached_tokens"`
			ImageTokens  int64 `json:"image_tokens"`
			AudioTokens  int64 `json:"audio_tokens"`
		} `json:"prompt_tokens_details"`
		CompletionTokensDetails *struct {
			AudioTokens int64 `json:"audio_tokens"`
		} `json:"completion_tokens_details"`
	}
	if err := json.Unmarshal(p.Usage, &oa); err != nil {
		return out
	}
	out.PromptTokens, out.CompletionTokens = oa.PromptTokens, oa.CompletionTokens
	if d := oa.PromptTokensDetails; d != nil {
		out.CacheTokens = d.CachedTokens
		out.ImageTokens = d.ImageTokens
		out.AudioInputTokens = d.AudioTokens
	}
	if d := oa.CompletionTokensDetails; d != nil {
		out.AudioOutputTokens = d.AudioTokens
	}
	return out
}

// MergeUsageMax 逐字段取较大值合并两次上游用量（流式多帧累计）。
//
// 为什么是"取大"而不是"取最后一帧"：标准 OpenAI 实现只在末帧带 usage，
// 但自建/兼容网关常见"每帧都报、且中间帧缺字段"的形态。取最后一帧会把
// prompt_tokens 之类的首帧字段丢掉 → 计费按 0 走；逐字段取大则两种实现都对。
//
// Raw 取更长的那个：usage 原文只用于事后复核，保留信息量更大的一份即可。
func MergeUsageMax(a, b UsageInfo) UsageInfo {
	out := a
	out.PromptTokens = maxInt64(a.PromptTokens, b.PromptTokens)
	out.CompletionTokens = maxInt64(a.CompletionTokens, b.CompletionTokens)
	out.CacheTokens = maxInt64(a.CacheTokens, b.CacheTokens)
	out.CacheWrite5mTokens = maxInt64(a.CacheWrite5mTokens, b.CacheWrite5mTokens)
	out.CacheWrite1hTokens = maxInt64(a.CacheWrite1hTokens, b.CacheWrite1hTokens)
	out.ImageTokens = maxInt64(a.ImageTokens, b.ImageTokens)
	out.AudioInputTokens = maxInt64(a.AudioInputTokens, b.AudioInputTokens)
	out.AudioOutputTokens = maxInt64(a.AudioOutputTokens, b.AudioOutputTokens)
	out.AudioDurationSecs = maxInt64(a.AudioDurationSecs, b.AudioDurationSecs)
	if b.Semantic != "" {
		out.Semantic = b.Semantic
	}
	if b.Source != "" {
		out.Source = b.Source
	}
	if len(b.Raw) > len(out.Raw) {
		out.Raw = b.Raw
	}
	return out
}

// maxInt64 返回两个 int64 的较大值（本地小工具，避免为两处比较引 math）。
func maxInt64(a, b int64) int64 {
	if b > a {
		return b
	}
	return a
}

// buildSnapshot 由定价目录项构造 pricing_snapshot（Open 时冻结，Settle 只读）。
//
// 快照只装「这笔请求自己的」事实：模型、计费方式、**当时的绝对价目**、分组折扣、币种。
// 不再有比率/刻度 —— 那些中间量会让「改一次配置，在途请求全变价」。
func buildSnapshot(item *pricing.ModelItem, discount int64) billing.Snapshot {
	snap, anomaly := billing.Effective(billing.Snapshot{
		ModelID:     item.ID,
		BillingMode: billingModeOf(item),
		Price:       item.Prices,
		SpecPrice:   item.SpecPrices,
		Discount:    discount,
		Currency:    conf.SiteCurrency(),
		CapturedAt:  time.Now(),
	}, item.Modality)
	snap.ConfigAnomaly = anomaly
	return snap
}

// billingModeOf 返回目录条目的**实际生效**计费方式；空值按按量（与模态默认一致）。
//
// 必须过 billing.EffectiveMode：models.billing_mode 的列默认值是 tokens，
// 「价目配好了但 billing_mode 没改」是最常见的配置错 —— 不纠偏的话
// 下面的二道闸会直接 400（模型完全不可用），而价目其实完全正确。
func billingModeOf(item *pricing.ModelItem) string {
	if item == nil {
		return ""
	}
	return billing.EffectiveMode(item.BillingMode, item.SpecPrices)
}

// findModel 在定价目录中定位模型（未命中返回 nil）。
func findModel(cat *pricing.Snapshot, id string) *pricing.ModelItem {
	for i := range cat.Models {
		if cat.Models[i].ID == id {
			return &cat.Models[i]
		}
	}
	return nil
}

// groupDiscount 返回调用分组的折扣（微比例，1e6 = 不打折）。
//
// 回落从静默改为**限频 Warn**（G2）：孤儿分组在计费时按不打折处理，
// 若没有任何提示，运营会以为用户享了折扣、实际按原价收，通常要等客诉才发现。
// 但这条路径在网关请求里，逐次 Warn 会把日志冲爆，故按 group 每 5 分钟最多一次。
func groupDiscount(cat *pricing.Snapshot, group string) int64 {
	if r, ok := cat.GroupDiscounts[group]; ok && r > 0 {
		return r
	}
	warnOrphanGroup(group)
	return money.Scale
}

// orphanGroupWarnMu 保护 orphanGroupLastWarn；用独立小锁避免与请求主路径争用。
var (
	orphanGroupWarnMu   sync.Mutex
	orphanGroupLastWarn = map[string]time.Time{}
)

// warnOrphanGroup 对「有调用但没配倍率」的分组限频告警一次。
//
// 空串等价于 default（在 effectiveGroup 里已归一），default 由 validate 强制保留，
// 所以这里只对非 default 的缺配分组告警，避免「default 未命中」这种本不可能发生的噪声。
func warnOrphanGroup(group string) {
	if group == "" || group == "default" {
		return
	}
	now := time.Now()
	orphanGroupWarnMu.Lock()
	if last, ok := orphanGroupLastWarn[group]; ok && now.Sub(last) < 5*time.Minute {
		orphanGroupWarnMu.Unlock()
		return
	}
	orphanGroupLastWarn[group] = now
	orphanGroupWarnMu.Unlock()
	logger.L().Warn("调用分组未配置倍率，按 1.0 全额计费", zap.String("group", group))
}

// estimateTokens 估算预扣 token（只用于冻结，不参与结算）。
//
// 参数 modelMaxOutput 是模型声明的单次输出上限（models.max_output_tokens，0=未声明）：
// 请求没写任何输出上限时按它冻结，再退到 defaultMaxOutputTokens。
// 这一层回落必须有 —— 写死 1024 会让长输出请求的结算额数倍于冻结额，
// 被结算侧 3 倍截顶后确定性少收。
func estimateTokens(h relayHead, kind endpointKind, modelMaxOutput int) (int64, int64) {
	// 按**上游语义**估算：协议变体（compact → responses、gemini → chat）在这里
	// 必须归一，否则落进 default 返回 (0,0) → 冻结 0 元 → 结算被 3 倍截顶、
	// 或者直接判"模型未配置价格"把请求打回 400。
	// 归一放在函数内而不是调用点：估算只有这一处实现，调用点会越加越多。
	kind = upstreamKind(kind)
	var raw json.RawMessage
	switch kind {
	case kindEmbeddings:
		raw = h.Input
	case kindCompletions:
		raw = h.Prompt
	case kindRerank:
		raw = append(append(json.RawMessage{}, h.Query...), h.Documents...)
	case kindModerations:
		raw = h.Input
	case kindChat, kindMessages:
		raw = h.Messages
	case kindResponses:
		raw = h.Input
	default:
		return 0, 0
	}
	// CJK 感知估算（estimatePromptTokens）：按 len/4 会把中文系统性低估约 25%，
	// 冻结额随之偏低 → 长中文请求结算时大幅穿透冻结额，触发截顶少收。
	prompt := estimatePromptTokens(raw)
	// tools 与 system 是真实输入 token，此前完全没进估算：
	// 工具 schema 动辄上万字符，带工具或长 system 的请求冻结额会低一个数量级。
	// 只有会带这两项的端点才加（rerank/embeddings/moderations 没有这些字段）。
	// messages 与 chat 一样带 system / tools：漏掉它们会让 Claude 入站的冻结额
	// 低一个数量级（工具 schema 常上万字符），结算被 3 倍截顶后确定性少收。
	if kind == kindChat || kind == kindMessages || kind == kindCompletions || kind == kindResponses {
		prompt += estimatePromptTokens(h.System) + estimatePromptTokens(h.Tools)
	}
	var completion int64
	if kind == kindChat || kind == kindMessages || kind == kindCompletions || kind == kindResponses {
		// 三个字段都可能是"真实的上限"，取最大：用户只传其中一个时其余为 0。
		// max_completion_tokens 之前被解析却完全没用 —— 按文档传参的用户
		// 得到的是 1024 的冻结，与文档承诺相反。
		completion = maxInt64(maxInt64(h.MaxTokens.Int64(), h.MaxCompletionTokens.Int64()), h.MaxOutputTokens.Int64())
		if completion <= 0 && modelMaxOutput > 0 {
			completion = int64(modelMaxOutput)
		}
		if completion <= 0 {
			completion = defaultMaxOutputTokens
		}
		if completion > maxCompletionCap {
			completion = maxCompletionCap
		}
	}
	return prompt, completion
}

// specUsageOf 提取请求侧的按规格/快照参数（图片档位与张数、TTS 字符数、rerank 文档数）。
func specUsageOf(kind endpointKind, h relayHead, size billing.ImageSize, maxN int64, caps imageCaps) billing.Usage {
	switch kind {
	case kindImagesGenerations, kindImagesEdits, kindImagesVariations:
		// 档位来自唯一的归一实现（billing.ResolveImageTier，需要模型价目表），
		// 这里不再自己算任何阈值。
		//
		// 张数用 imageCountHint 而不是 h.N：组图请求（sequential_image_generation=auto）
		// 的 n 通常是 1，真实产出由 max_images 决定（缺省 15）。按 n 冻结会在结算时
		// 大幅穿透冻结额（15 张 vs 1 张），而穿透由平台承担。
		return billing.Usage{
			ImageSpec: size.Tier, ImageRatio: size.Ratio,
			ImageSpecExplicit: size.Explicit, ImageSpecSource: size.Source,
			ImageQuality: string(h.Quality), ImageN: imageCountHint(h, maxN, caps),
			// 参考图数必须与异步链路同源（异步从 input_reference 数）。
			// 冻结期不落它，回收/补结就无法解释"这个 15 张额度为什么只剩 13 张"。
			RefImages: int64(imageRefCount(h.Image))}
	case kindAudioSpeech:
		// 必须数**字符**而不是字节：中文用 UTF-8 占 3 字节，按 len() 会把 40 字的
		// 一句中文算成 120 字 —— 预扣冻结 3 倍、结算兜底也按 3 倍收费（若时长不可测）。
		// 这是按秒计费里最容易"看起来对"的一处单位错。
		return billing.Usage{AudioChars: int64(utf8.RuneCountInString(rawString(h.Input)))}
	case kindRerank:
		return billing.Usage{RerankDocs: countDocs(h.Documents)}
	case kindAudioTranscriptions, kindAudioTranslations, kindAudioCaptions:
		// 转写/翻译/标注按秒计价，而**产物在冻结期不存在**：时长只能等上游返回 usage。
		// 什么都不填就是冻结 0，结算期被「零冻结上限」截顶，长音频系统性少收；
		// 余额低的用户还会再被「余额下限」削一次（等于白送）。
		//
		// 这里用上传文件字节数折一个**偏大**的秒数：多冻的钱结算时原路退回，
		// 少冻的钱收不回来。取不到文件（非 multipart 形态）时留 0，
		// 由结算期的配置上限兜底。
		if h.AudioSeconds > 0 {
			return billing.Usage{AudioDurationSecs: h.AudioSeconds}
		}
		if h.FileBytes <= 0 {
			return billing.Usage{}
		}
		secs := (h.FileBytes + asrBytesPerSecond - 1) / asrBytesPerSecond
		if secs < 1 {
			secs = 1
		}
		return billing.Usage{AudioDurationSecs: secs}
	}
	return billing.Usage{}
}

// imageRefCount 数参考图张数：`image` 既可能是字符串，也可能是字符串数组。
func imageRefCount(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		if strings.TrimSpace(one) == "" {
			return 0
		}
		return 1
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		n := 0
		for _, s := range many {
			if strings.TrimSpace(s) != "" {
				n++
			}
		}
		return n
	}
	return 0
}

// imageCountHint 是图片计费的**预估张数**（冻结期的唯一口径）。
//
// 为什么不能放在适配器里：`Estimate`（本文件 relayRequest 内）发生在
// `SelectCandidates` **之前** —— 那时还不知道会落到哪个适配器，
// 按适配器预估永远拿不到实例。所以它必须是与适配器无关的纯函数。
//
// 规则（照抄官方默认值，缺一不可）：
//  1. layer_decomposition=true → layer_decomposition_options.max_images（缺省 30），
//     再由该模型 max_n 夹紧（5.0 pro/flash=17，5.5=100）；
//  2. sequential_image_generation != "auto" → n（缺省 1）；
//  3. == "auto" → max_images（**缺省 15**：不写这个默认值就是最大的穿透点，
//     按 n=1 冻结、按 15 张结算，差额由平台承担）；
//  4. 受「参考图数 + 生成数 ≤ 15」约束（Ark 的硬限制）→ min(hint, 15-refs)；
//  5. 下限 1（0 会让 imageCharge 按 0 张免费出图）。
//
// 图层拆分排在最前：它是一次调用的**产物形态**（底图+图层），与组图的"连续生成 N 张"
// 是互斥场景；按 n 冻结会让图层全部落在冻结额之外。
//
// 非 Ark 渠道传这些字段吗？不会。它们只影响「传了组图参数」的请求，
// 其它厂商不传就与改造前逐字一致（n 或 1）。
func imageCountHint(h relayHead, maxN int64, caps imageCaps) int64 {
	// 规则单源在 billing.ImageCountHint（异步任务链路也调它）：这里只做 relayHead 适配。
	//
	// 组图 / 图层这两个开关只有在**模型真的具备该能力**时才参与冻结张数：
	// 它们的缺省值来自官方语义（组图 15 张；图层 5.0=17、5.5=30），而 nano / gpt-image
	// 根本没有这两个参数。不按能力裁剪，向 nano 传一个 sequential_image_generation
	// 就会按 15 张冻结 —— 用户额度被占、上游回一句 400，钱再退回，
	// 期间这个 15 张的窗口对并发请求就是"余额不足"。字段本身仍原样出站（由上游判）。
	seqAuto := strings.EqualFold(strings.TrimSpace(h.SeqImageGen), "auto")
	layer := jsonTrue(h.LayerDecomp)
	if !caps.allowGroup() {
		seqAuto = false
	}
	if !caps.allowLayer() {
		layer = false
	}
	return billing.ImageCountHint(billing.ImageCountInput{
		N:              h.N.Int64(),
		SeqAuto:        seqAuto,
		MaxImages:      h.SeqOptions.MaxImages,
		LayerMaxImages: h.LayerOptions.MaxImages,
		LayerDecomp:    layer,
		RefImages:      imageRefCount(h.Image),
		MaxN:           maxN,
	})
}

// imageCaps 是冻结张数需要的两个能力位（组图 / 图层）。
//
// Known=false 表示"这一层拿不到模型能力"（例如结算期的 declaredImageCount）。
// 此时**不做裁剪**：宁可沿用改造前的行为，也不能凭"不知道"把冻结张数改成 1。
type imageCaps struct {
	Known bool
	Group bool
	Layer bool
}

func (c imageCaps) allowGroup() bool { return !c.Known || c.Group }
func (c imageCaps) allowLayer() bool { return !c.Known || c.Layer }

// imageCapsOf 从契约事实取能力位（唯一映射处：apidoc 的能力常量 → 冻结口径）。
//
// 没有契约行时按「无能力」处理，绝不猜默认能力。
func imageCapsOf(modelID string) imageCaps {
	caps, _ := contract.CapsForModel(db.DB, modelID)
	return imageCaps{
		Known: true,
		Group: apidoc.HasCap(caps, apidoc.CapImageGroup),
		Layer: apidoc.HasCap(caps, apidoc.CapImageLayer),
	}
}

// jsonTrue 判断一个 JSON 原始值是否表示"真"（bool true 或字符串 "true"/"1"）。
//
// 存在的理由：同一个开关在不同客户端的写法不同（`true` / `"true"`），
// 只认其中一种的表现是"我明明开了却没生效"，且没有任何报错。
func jsonTrue(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true", "1", "yes", "on", "auto":
			return true
		}
	}
	return false
}

// rawString 把 JSON 原始值解码为字符串（非字符串 → 原样文本）。
func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// countDocs 统计 rerank documents 数组元素个数（非数组 → 0）。
func countDocs(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var docs []json.RawMessage
	if json.Unmarshal(raw, &docs) == nil {
		return int64(len(docs))
	}
	return 0
}

// jsonBodyAllowed 表示该端点**同时接受 JSON 请求体**（同一能力、两种入参形态）。
//
// 只有 images/edits：OpenAI 官方与 new-api 都两种都收，`/v1/edits` 是它的旧别名
// （历史上只发 JSON）。variations 上游只认表单，放 JSON 进来只会把「形态用错」
// 变成上游一句含糊的 400 —— 那边继续用 multipart_required 指路。
func jsonBodyAllowed(kind endpointKind) bool { return kind == kindImagesEdits }

// acceptsMultipartInput 表示该请求**以 multipart 形态进入**。
//
// 与 jsonBodyAllowed 恰好相反：那一类是「multipart 端点也收 JSON」（images/edits），
// 这一类是「JSON 端点也收 multipart」（audio/speech 的参考音频）。
// 请求体上限只读这一处，避免把 audio/speech 的 JSON 请求也放进 200MB 档。
func acceptsMultipartInput(kind endpointKind, contentType string) bool {
	if specOf(kind).multipart {
		return true
	}
	return kind == kindAudioSpeech && isMultipartBody(contentType)
}

// isMultipartBody 判断 Content-Type 是否为 multipart/form-data。
//
// 用 ParseMediaType 而不是 hasPrefix：`multipart/form-datax` 这种拼错的类型
// 不该被当成表单（它的 boundary 一定解析不出来，最后报的是「缺 boundary」，
// 而真实原因是类型名写错，文案会把排障方向带偏）。
func isMultipartBody(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	return err == nil && mt == "multipart/form-data"
}

// errNotMultipart 表示 multipart 端点收到了非 multipart（或缺 boundary）的请求体。
// dispatch 据此把错误码从通用 invalid_param 升级为 multipart_required（P7）：
// 接入方按 SDK 习惯打成 JSON 时，必须告诉他「改请求形态」而不是「改字段」。
var errNotMultipart = errors.New("relay: multipart 缺少 boundary")

// parseMultipartHead 从 multipart 请求体提取 model 及计费相关表单字段（文件 part 跳过，表单值截断 64KB）。
func parseMultipartHead(contentType string, body []byte) (relayHead, error) {
	var head relayHead
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || params["boundary"] == "" {
		return head, errNotMultipart
	}
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			return head, nil
		}
		if err != nil {
			return head, err
		}
		name := p.FormName()
		if name == "" || p.FileName() != "" {
			// 文件 part 只数字节、不读内容：音频按秒计费要靠它估冻结时长，
			// 把整个文件读进内存只为计数没有意义（大文件直接打爆内存）。
			if p.FileName() != "" {
				n, err := io.Copy(io.Discard, p)
				if err != nil {
					return head, err
				}
				head.FileBytes += n
			}
			continue
		}
		val, err := io.ReadAll(io.LimitReader(p, 64<<10))
		if err != nil {
			return head, err
		}
		s := strings.TrimSpace(string(val))
		switch name {
		case "model":
			head.Model = s
		case "size":
			head.Size = flexString(s)
		case "aspect_ratio":
			// multipart 里画幅同样是字符串；转成 JSON 字符串好让 aspectRatioOf 走同一条路。
			if raw, err := json.Marshal(s); err == nil {
				head.AspectRatio = raw
			}
		case "quality":
			head.Quality = flexString(s)
		case "resolution":
			head.Resolution = flexString(s)
		case "image_size":
			head.ImageSize = flexString(s)
		case "seconds":
			head.Seconds = flexString(s)
		case "n":
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				head.N = flexInt(n)
			}
		}
	}
}

// retryTimes 读取 system_config.retry_times（缺省 3）。
func retryTimes() int {
	if raw, ok := conf.System().Get("retry_times"); ok {
		var n int
		if json.Unmarshal(raw, &n) == nil && n > 0 {
			return n
		}
	}
	return defaultRetryTimes
}

// effectiveGroup 返回调用分组：KEY 分组优先，未设置时用用户分组。
func effectiveGroup(k *model.APIKey, u *model.User) string {
	if k.Group != "" {
		return k.Group
	}
	if u.Group != "" {
		return u.Group
	}
	return "default"
}

// defaultModality 返回端点默认模态（对齐定价目录枚举：chat / embedding / image / audio / rerank / moderation）。
func defaultModality(kind endpointKind) string {
	if kind == kindEmbeddings {
		return "embedding"
	}
	if m := specOf(kind).modality; m != "" {
		return m
	}
	return "chat"
}

// digest 计算请求体摘要（sha256 前 16 位，用于去重与溯源）。
func digest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])[:16]
}

// contains 判断字符串是否在列表内。
func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// apiKeyOf / userOf 从上下文取鉴权对象（TokenAuth 写入）。
func apiKeyOf(c *gin.Context) *model.APIKey {
	if v, ok := c.Get("api_key_record"); ok {
		if k, ok := v.(*model.APIKey); ok {
			return k
		}
	}
	return nil
}

func userOf(c *gin.Context) *model.User {
	if v, ok := c.Get("user_record"); ok {
		if u, ok := v.(*model.User); ok {
			return u
		}
	}
	return nil
}
