package task

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/pagination"
	"lingdong-api/internal/pkg/textx"
	"lingdong-api/internal/relay"
	"lingdong-api/internal/service/billing"
)

// UsageOf 返回任务的对外用量视图（与结算完全同源）。
//
// 必须是同一份解析：若展示另写一套，就会出现「账单按 5 秒、接口显示 10 秒」这类
// 无法解释的差异，用户只会认更有利的那个。
func UsageOf(t *model.Task) billing.Usage { return usageOf(t) }

// usageOf 从 request_params 复原结算所需用量（视频秒数/档位、图像档位/张数、三类素材个数）。
//
// 图像两项对视频模型恒为空/0，videoCharge 完全不读它们，存量计费逐字不变。
func usageOf(t *model.Task) billing.Usage {
	p := parseParams(t.RequestParams)
	u := billing.Usage{
		VideoResolution: p.Resolution, VideoSeconds: p.Seconds, RefVideoSeconds: p.RefVideoSeconds,
		ImageSpec: p.ImageSpec, ImageN: billableUnits(p),
		ImageRatio: p.ImageRatio, ImageSpecExplicit: p.ImageExplicit, ImageSpecSource: p.ImageSource,
	}
	countRefs(&u, p.References)
	return u
}

// usageOfRequest 由提交请求构造冻结用用量（必须与 usageOf **完全同构**，
// 否则会出现「冻结 1 张、结算 2 张」这类双口径漂移）。
func usageOfRequest(req *SubmitRequest) billing.Usage {
	// VideoResolution 取**计费档位**（Params.Resolution），不是出站原话（req.Resolution）：
	// 参数不再被拦截后，用户可能写一个价目里没有的档位（1440p），
	// 出站照发，但冻结必须按兜底档算，否则 Estimate 会 ErrInvalidTier。
	u := billing.Usage{
		VideoResolution: req.Params.Resolution, VideoSeconds: req.Seconds, RefVideoSeconds: req.RefVideoSeconds,
		ImageSpec: req.Params.ImageSpec, ImageN: billableUnits(req.Params),
		ImageRatio: req.Params.ImageRatio, ImageSpecExplicit: req.Params.ImageExplicit,
		ImageSpecSource: req.Params.ImageSource,
	}
	countRefs(&u, req.Refs)
	return u
}

// MusicMeta 是音乐/歌词任务对外投影需要的请求侧字段（`/suno/fetch` 用）。
type MusicMeta struct {
	Action string
	Title  string
	Tags   string
	Prompt string
	Lyrics string
	MV     string
}

// MusicMetaOf 从任务行取请求侧元信息（解析失败的旧行返回零值，不报错）。
func MusicMetaOf(t *model.Task) MusicMeta {
	p := parseParams(t.RequestParams)
	m := MusicMeta{
		Action: p.MusicAction, Title: p.Title, Tags: p.Tags,
		Prompt: p.Prompt, MV: p.MusicMV,
	}
	// lyrics 不在 params 里：它只随 submit_body 落库（重试要原样重发）。
	// 从原文里读而不是再落一列：同一份歌词存两处，改名/截断时必然分叉。
	if len(t.SubmitBody) > 0 {
		var raw struct {
			Lyrics string `json:"lyrics"`
		}
		if err := json.Unmarshal(t.SubmitBody, &raw); err == nil {
			m.Lyrics = strings.TrimSpace(raw.Lyrics)
		}
	}
	if m.Prompt == "" {
		m.Prompt = m.Lyrics
	}
	if m.Action == "" {
		// 历史行没落 MusicAction：有文本产物或正文的判定词，其余按作曲。
		// 这是**兼容**而不是第二真相源 —— 新写入的行一定有 action。
		if t.ResultText != "" {
			m.Action = "lyrics"
		} else {
			m.Action = "music"
		}
	}
	return m
}

// billableUnits 返回这一单的**计费件数**：图片是张数，音乐/歌词是按条计费的条数。
//
// 冻结与结算共用它，两条 path 不可能读不同的字段（那正是"冻结 2 首、结算按 1 首"
// 这类漂移的来源）。
func billableUnits(p params) int64 {
	if p.MusicClips > 0 {
		return p.MusicClips
	}
	return p.ImageN
}

// countRefs 按类别累计素材个数（**唯一实现**：冻结与结算各写一份 switch 时，
// 新增一个类别只改一半就会出现"冻结按 2 张、结算按 0 张"）。
// countImageRefs 只数图片素材。
//
// 同步链路（relay.imageRefCount）只能看见 image 一个字段，看不见音视频；
// 图片模态的参考图额度（组图「参考图+生成 ≤ 15」）也只由图片构成。
// 异步这里若用 countRefs 数全部素材，同一份请求在两条链路上会得到不同的
// ref_images，进而算出不同的冻结张数。
func countImageRefs(refs []RefSummary) int {
	n := 0
	for _, r := range refs {
		if r.Kind == "image" {
			n++
		}
	}
	return n
}

func countRefs(u *billing.Usage, refs []RefSummary) {
	for _, r := range refs {
		switch r.Kind {
		case "image":
			u.RefImages++
		case "video":
			u.RefVideos++
		case "audio":
			u.RefAudios++
		case "frame":
			// 首尾帧是视频自身的首/末帧，上游已含在"档位×秒数"的价里，不单收参考图费；
			// 计成 image 就是每单多加 N 张 ref_image_price（图生视频普遍带首帧 → 普遍多收）。
		}
	}
}

// snapshotOf 解析任务落库的 pricing_snapshot。
func snapshotOf(t *model.Task) (billing.Snapshot, error) {
	var s billing.Snapshot
	if err := json.Unmarshal(t.PricingSnapshot, &s); err != nil {
		return s, fmt.Errorf("task: 读取 pricing_snapshot 失败: %w", err)
	}
	return s, nil
}

// parseParams 容错解析 request_params（非法按零值）。
func parseParams(raw model.JSON) params {
	var p params
	_ = json.Unmarshal(raw, &p)
	return p
}

// mustJSON 序列化 JSONB 列（结构固定，序列化不会失败）。
func mustJSON(v any) model.JSON {
	b, err := json.Marshal(v)
	if err != nil {
		return model.JSON("{}")
	}
	return model.JSON(b)
}

// parseSeconds 解析时长（seconds 或厂商原生的 duration），饱和到 [-1, MaxVideoSeconds]。
//
// 返回三态，缺一不可：
//   - present=false：字段缺失 / null —— **不是错误**（图像、音乐没有秒数概念）；
//   - ok=false：字段存在但类型/格式非法（"abc" / 1.5 / 对象 / -2）—— 必须 400，
//     把它当"未传"会让一次明确写错的请求静默按 0 秒冻结，等于白送一次生成；
//   - present && ok：n ∈ {-1} ∪ [0, MaxVideoSeconds]。
//
// **-1 必须原样保留**：它是「智能时长」（Ark 的 duration=-1，视频编辑任务强制要求）。
// 历史实现把所有负数钳成 0，后果是那个能力在本平台根本调不起来 —— 0 秒会被
// validateVideoModality 判「必须指定 seconds」而 400，用户永远看不到真因。
// -1 以外的负数仍然是格式非法：它们没有任何上游语义。
func parseSeconds(raw json.RawMessage) (n int64, present bool, ok bool) {
	s := strings.TrimSpace(string(raw))
	if len(raw) == 0 || s == "" || s == "null" {
		return 0, false, true
	}
	var i int64
	if err := json.Unmarshal(raw, &i); err != nil {
		var str string
		if err := json.Unmarshal(raw, &str); err != nil {
			return 0, true, false
		}
		v, perr := strconv.ParseInt(strings.TrimSpace(str), 10, 64)
		if perr != nil {
			return 0, true, false
		}
		i = v
	}
	if i < 0 {
		if i == -1 {
			return -1, true, true
		}
		return 0, true, false
	}
	if i > billing.MaxVideoSeconds {
		i = billing.MaxVideoSeconds
	}
	return i, true, true
}

// parseLooseInt 宽松解析一个可选的整数字段：缺失 / null / 类型不符一律返回 0。
//
// 只用于「各模态只认其中一部分」的参数（n / 张数之类）：在这里 400 会挡住
// 那些压根不用该字段的模态，改成在 validateModality 按模态精确校验。
func parseLooseInt(raw json.RawMessage) int64 {
	s := strings.TrimSpace(string(raw))
	if len(raw) == 0 || s == "" || s == "null" {
		return 0
	}
	var i int64
	if err := json.Unmarshal(raw, &i); err == nil {
		return i
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		if v, perr := strconv.ParseInt(strings.TrimSpace(str), 10, 64); perr == nil {
			return v
		}
	}
	return 0
}

// firstNonEmpty 返回第一个 trim 后非空的参数（保持顺序语义，不做任何归一）。
func firstNonEmpty(items ...string) string {
	for _, v := range items {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// normalizeVideoResolution 把请求 size/resolution 归一化为视频档位键：
// 显式档位原样小写；"WxH" 按短边映射（≤480→480p、≤720→720p、其余→1080p）；无法识别则原样返回（由计价拒绝）。
func normalizeVideoResolution(v string) string {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" {
		return ""
	}
	switch s {
	case "480p", "720p", "1080p":
		return s
	case "768p":
		// 与 adapters.autodl.tierOf 逐字一致：768p 是上游档位名，吸附到平台 720p 档。
		// 两处不同步会出现「按 720p 冻结、按 768p 生成」或反向的错账。
		return "720p"
	}
	if i := strings.IndexAny(s, "x*×"); i > 0 {
		// 分隔符按 rune 宽度前移：× 是 3 字节，写 i+1 会切在字符中间，
		// 导致 "720×1280"（中文文档常见写法）永远识别不了。
		_, size := utf8.DecodeRuneInString(s[i:])
		if size > 0 && i+size < len(s) {
			w, e1 := strconv.Atoi(strings.TrimSpace(s[:i]))
			h, e2 := strconv.Atoi(strings.TrimSpace(s[i+size:]))
			if e1 == nil && e2 == nil && w > 0 && h > 0 {
				short := w
				if h < short {
					short = h
				}
				switch {
				case short <= 480:
					return "480p"
				case short <= 720:
					return "720p"
				default:
					return "1080p"
				}
			}
		}
	}
	return s
}

// refKind 判定素材类别与链接（显式 type 优先，否则按已填链接字段推断）。
//
// kind 是**计费类别**，只有 image / video / audio / frame 四种：
// frame 是首尾帧（视频自己的第一帧/最后一帧），它与「参考图」在计费上不是一回事——
// 上游把首尾帧算作生成输入的一部分（已含在档位×秒数的价里），
// 把它计成参考图就是每单多加 N 张 ref_image_price。所以它必须是独立类别，
// 而不是 image 的一个变体（变体在 usageOf 的 switch 里会被静默归进 image）。
func refKind(typ, image, audio, video string) (string, string) {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "image":
		return "image", image
	case "audio":
		return "audio", audio
	case "video":
		return "video", video
	case "first_frame", "first-frame":
		return "frame", image
	case "last_frame", "last-frame":
		return "frame", image
	}
	if strings.TrimSpace(image) != "" {
		return "image", image
	}
	if strings.TrimSpace(audio) != "" {
		return "audio", audio
	}
	if strings.TrimSpace(video) != "" {
		return "video", video
	}
	return "", ""
}

// refDigest 返回素材摘要 sha256：data: URL 取解码内容，其余取 URL 文本（素材本体落地在 S8 补全）。
func refDigest(link string) string {
	h := sha256.New()
	if b, ok := decodeDataURL(link); ok {
		h.Write(b)
	} else {
		h.Write([]byte(link))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// refSize 返回素材字节数：data: URL 取解码长度，其余未下载按 0。
func refSize(link string) int64 {
	if b, ok := decodeDataURL(link); ok {
		return int64(len(b))
	}
	return 0
}

// decodeDataURL 解码 data: URL 负载（非 data: 或解码失败返回 false）。
func decodeDataURL(link string) ([]byte, bool) {
	if !strings.HasPrefix(link, "data:") {
		return nil, false
	}
	i := strings.Index(link, ",")
	if i < 0 {
		return nil, false
	}
	payload := link[i+1:]
	if strings.Contains(link[:i], ";base64") {
		b, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			b, err = base64.RawURLEncoding.DecodeString(payload)
			if err != nil {
				return nil, false
			}
		}
		return b, true
	}
	return []byte(payload), true
}

// normalizePage 归一化分页参数（T21：page ≥ 1、page_size ≤ 100）。
func normalizePage(page, size int) (int, int) {
	if page < pagination.DefaultPage {
		page = pagination.DefaultPage
	}
	if size < 1 {
		size = pagination.DefaultPageSize
	}
	if size > pagination.MaxPageSize {
		size = pagination.MaxPageSize
	}
	return page, size
}

// truncate 按字符数截断（统一收敛到 textx，避免与 billing/relay 各写一份）。
func truncate(s string, n int) string {
	return textx.TruncateRunes(s, n)
}

// sanitizeReason 是任务域**所有落库错误文案的唯一出口**（B7 §2.10）：先脱敏，再截断。
//
// 顺序不可颠倒：先截断后脱敏会把「被切断一半的密钥」留在库里 —— 截断点落在 token 中间时
// 正则匹配不到完整形态，脱敏直接失效。先脱敏则截断只可能切断 `<redacted-key>` 占位符。
//
// 这里只做通用层（Bearer / sk-xxx / ak-xxx）。能拿到渠道与密钥的调用点（提交循环、
// 轮询）必须额外用 relay.RedactUpstream(msg, ch, key) 把上游主机名一起抹掉 ——
// 那是更精确的一层，不能靠这里的兜底代替。
func sanitizeReason(reason string) string {
	out := truncate(relay.RedactUpstream(reason, nil, ""), 500)
	// 截断点可能正好落在占位符中间，留下 `<reda` 这种残片：不是泄漏，但看起来像数据损坏，
	// 而且会让人误以为脱敏没生效。只裁掉**末尾**不完整的占位符前缀，中间完整的绝不动。
	for _, ph := range redactPlaceholders {
		for n := len(ph) - 1; n > 0; n-- {
			if strings.HasSuffix(out, ph[:n]) {
				return strings.TrimSuffix(out, ph[:n])
			}
		}
	}
	return out
}

// redactPlaceholders 是 relay 侧脱敏会写入的占位符。
//
// 直接引用 relay 的导出常量，不再本地抄一份字面量：抄错一个字（曾写成
// `<upstream-host>`）不会报错，只会让末尾残片裁剪静默失效。
var redactPlaceholders = []string{relay.RedactedKeyPlaceholder, relay.RedactedHostPlaceholder}

// contains 判断字符串是否在列表内。
func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// imageGroupParam 返回请求体里第一个「会改变图片产出张数」的组图/图层参数键。
//
// 这几个键的语义是「一次调用出 N 张」（sequential 最多 15、图层拆分 1+16），
// 而异步链路的冻结只认 n。判据必须是键本身而不是解析后的值：
// 只要出现就说明调用方期待多产物，与 params.ImageN 的口径已经不一致。
