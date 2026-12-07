package releasecheck

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/pkg/ssrf"
)

// ConfigKey 是清单地址在 system_config 里的键。
//
// 为什么放运营配置而不是环境变量：这是运营要能自己改的东西（换一个发布清单地址
// 不该需要改 .env 并重启）。配置文件里没有它，`deploy/.env.example` 也不必新增变量。
const ConfigKey = "release_manifest_url"

// ManifestURLMaxLen 是清单地址的长度上限（防脏数据把配置撑爆）。
const ManifestURLMaxLen = 512

// 抓取约束。这三个值都是**安全边界**的一部分，不要按"性能"调大：
//   - 体积：清单只该有几百字节，1MB 的清单一定是错的或被投毒的；
//   - 超时：管理台点一次要等，5 秒足够；
//   - 冷却：失败也要计冷却，否则"点一下检查"就能变成对目标站的压力源。
const (
	maxBytes    = 64 << 10
	fetchTimout = 5 * time.Second
	cooldown    = 15 * time.Second
)

// 检查结果的状态码（对外就是一个字符串）。
//
// 关键约定：**空的 ErrorKind 才表示"比较成功"**。任何非空值都意味着
// "不知道有没有新版本"，前端必须显示原因，而不是"已是最新"。
const (
	KindNone              = ""
	KindNotConfigured     = "not_configured"
	KindBlocked           = "blocked" // 非 https / 私网 / DNS 指向内网
	KindTimeout           = "timeout"
	KindNetwork           = "network"
	KindHTTPStatus        = "http_status"
	KindTooLarge          = "too_large"
	KindBadJSON           = "bad_json"
	KindUnsupportedSchema = "unsupported_schema"
	KindInvalidVersion    = "invalid_version"
	KindInvalidField      = "invalid_field"
)

// 清单里的发布状态。
//
// 为什么要它有独立取值而不是"有没有 latest"：镜像推送与清单写入是两个步骤
// （CI 里是两个 step），中间有一个"镜像已推、清单还没更新"的窗口。以前这个窗口
// 里管理台显示"已是最新"，管理员会以为发版没生效 —— 那是错误的方向。
const (
	// StatePublished 镜像已推送、清单已就位（正常态）。
	StatePublished = "published"
	// StatePublishing CI 正在构建/推送：清单先写"意图"，成功后改写为 published。
	StatePublishing = "publishing"
	// StateFailed 本次发布失败（构建或推送挂了）。按"没有新版本"处理，
	// 但要在诊断里说清楚，而不是伪装成"已是最新"。
	StateFailed = "failed"
)

// Release 是清单里的一个版本条目（最小字段集）。
type Release struct {
	Version     string `json:"version"`
	Tag         string `json:"tag"`
	PublishedAt string `json:"published_at"`
	Notes       string `json:"notes"`
	Commit      string `json:"commit"`
	URL         string `json:"url"`
	// ArchiveURL 是发布包（tar.gz）地址；ZIP/git 部署的一键更新都从这里取源码树。
	ArchiveURL string `json:"archive_url,omitempty"`
	// Digest 是镜像摘要（`sha256:...`）。可选：老清单没有它，按"未知"处理，
	// **不阻断**更新（否则所有存量清单都会失效）。有它时校验镜像身份，
	// 把"清单说 vX"与"实际装的镜像"绑在一起。
	Digest string `json:"digest"`
	// State 见上方三个常量；缺省视为 published（老清单没有这个字段）。
	State string `json:"state"`
}

// Attempt 是一次源尝试的结果。
//
// 为什么要逐源记录：默认源不止一个（见 DefaultManifestURLs），失败时管理员必须能
// 看出"是全网都不可达，还是只有某一个源挂了"。只给最后一个状态码会把这种区分抹平。
type Attempt struct {
	URL        string
	ErrorKind  string
	HTTPStatus int
}

// Status 是一次检查的结果。
type Status struct {
	// Configured 为 false 表示根本没配清单地址（不是"检查失败"）。
	Configured bool
	CheckedAt  time.Time
	ErrorKind  string
	// HTTPStatus 只在 ErrorKind == http_status 时有意义。
	HTTPStatus int
	// Source 是**本次实际使用的地址**：成功时是命中的那个源，全失败时是最后一个尝试的源。
	//
	// 没有它，多源回落就没法解释：管理员看到「HTTP 503」却不知道自己配的地址
	// 是否已被成功源的兜底救过，也不知道该去修哪一个。
	Source string
	// Attempts 是本次按顺序尝试过的全部源（含成功的那一个）。
	Attempts []Attempt
	// Latest 是**本次**抓到的条目。失败时为 nil —— 它决定"能不能升"，
	// 所以绝不能拿旧数据顶上。
	Latest *Release
	// LastGood 是最近一次成功抓到的条目，失败时继续保留。
	//
	// 为什么需要：更新期间容器重启，恰好撞上一次抓取失败，缓存就被清成
	// "不知道"；界面随之从「v2.3.4 → v2.3.5」退化成「v2.3.4 → —」，
	// 看起来像版本信息坏了。留一份上次的好结果只用于**展示**，
	// 升级判定仍只看 Latest（见 OK）。
	LastGood   *Release
	LastGoodAt time.Time
}

// OK 报告这次检查是否拿到了可比较的结果。
func (s Status) OK() bool { return s.Configured && s.ErrorKind == KindNone && s.Latest != nil }

// Age 返回这份结果距今多久。
//
// 缓存本身**不会过期**：管理台 GET 必须永远有东西可显示，过期就把界面变成
// "不知道"是更糟的体验。但管理台要能看出"这个结论是 3 分钟前的还是 5 小时前的" ——
// 否则一次没跑成的后台检查会让页面无限期显示旧版本，而管理员无从判断。
func (s Status) Age() time.Duration {
	if s.CheckedAt.IsZero() {
		return 0
	}
	return time.Since(s.CheckedAt)
}

// Cache 是跨副本共享检查结论的最小接口。
//
// 为什么是接口而不是直接依赖 db.RDB：db 包已经依赖本包（seed 用到了版本校验），
// 反向依赖会形成循环。实现由 main 装配注入；任何读写错误都必须静默降级。
type Cache interface {
	Load(ctx context.Context, key string) ([]byte, bool)
	Store(ctx context.Context, key string, data []byte, ttl time.Duration)
}

// RedisCache 是 Cache 的 Redis 实现。
//
// 失败一律当作"没命中/没写入"：清单结论只是提示性信息，Redis 抖动不该让
// 管理台 GET 变慢或报错，更不该阻断检查本身。
type RedisCache struct{ Client *redis.Client }

func (r RedisCache) Load(ctx context.Context, key string) ([]byte, bool) {
	if r.Client == nil {
		return nil, false
	}
	cctx, cancel := context.WithTimeout(ctx, cacheOpTimeout)
	defer cancel()
	raw, err := r.Client.Get(cctx, key).Bytes()
	if err != nil {
		return nil, false
	}
	return raw, true
}

func (r RedisCache) Store(ctx context.Context, key string, data []byte, ttl time.Duration) {
	if r.Client == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, cacheOpTimeout)
	defer cancel()
	_ = r.Client.Set(cctx, key, data, ttl).Err()
}

// cachedStatus 是写入共享缓存的**脱敏副本**。
//
// 刻意不含 Source / Attempts：自定义清单地址可能带 token，跨副本落 Redis
// 等于把它们扩散到所有节点。远端副本上会少一层逐源诊断，这比泄露便宜。
type cachedStatus struct {
	CheckedAt  time.Time `json:"checked_at"`
	ErrorKind  string    `json:"error_kind"`
	HTTPStatus int       `json:"http_status,omitempty"`
	Latest     *Release  `json:"latest,omitempty"`
	LastGood   *Release  `json:"last_good,omitempty"`
	LastGoodAt time.Time `json:"last_good_at,omitempty"`
}

func (c cachedStatus) status() Status {
	return Status{
		Configured: true,
		CheckedAt:  c.CheckedAt,
		ErrorKind:  c.ErrorKind,
		HTTPStatus: c.HTTPStatus,
		Latest:     c.Latest,
		LastGood:   c.LastGood,
		LastGoodAt: c.LastGoodAt,
	}
}

// cacheOpTimeout 是共享缓存的单次操作预算。它是**加速器**不是依赖：
// 慢到 500ms 就不值得让管理台 GET 继续等。
const cacheOpTimeout = 500 * time.Millisecond

// cacheTTL 是共享结论的存活时间。比进程重启间隔长，又短到不会长期展示旧结论。
const cacheTTL = time.Hour

// cacheKey 把候选链压成稳定短键。
//
// 用 sha1 而不是明文：地址可能带查询参数/令牌，键名同样是泄露面。
func cacheKey(chain string) string {
	sum := sha1.Sum([]byte(chain))
	return "release:manifest:" + hex.EncodeToString(sum[:])
}

// Service 是版本检查的唯一实例（进程内缓存）。
//
// 为什么缓存只有进程内：清单是"提示性"信息，两个副本在 15 秒窗口里可能看到
// 不同结果 —— 对"要不要更新"这个决策没有任何实际影响，而引入分布式缓存要
// 多加一次 Redis 往返和一个失效通道。这里刻意选择更简单的那一侧。
type Service struct {
	mu sync.Mutex
	// cachedURL 是**候选链的键**（多个 URL 用空格连起来），不是单个地址。
	// 改动任何一个候选都会让缓存与冷却失效 —— 这正是"换了地址还回显旧结果"要防的。
	cachedURL   string
	st          Status
	lastAttempt time.Time

	// fetchMu 把并发抓取串行化（同一时刻只有一次出站）。
	fetchMu sync.Mutex

	// cache 是跨副本共享结论；nil = 只用进程内缓存（单机/测试默认）。
	cache Cache

	client *http.Client
	// validate 默认是 ssrf.ValidatePublicURLResolved；测试注入空实现，
	// 否则任何本地 httptest 服务都会被"私网地址"规则拒掉，解析逻辑就没法测。
	validate func(context.Context, string) error
}

// New 构造服务。client 由 ssrf.SafeClient 提供（禁重定向 + 建连期 IP 校验）。
func New() *Service {
	return &Service{
		client:   ssrf.SafeClient(fetchTimout),
		validate: ssrf.ValidatePublicURLResolved,
	}
}

// SetCache 注入跨副本缓存。必须在开始服务前调用（main 装配阶段）。
func (s *Service) SetCache(c Cache) {
	s.mu.Lock()
	s.cache = c
	s.mu.Unlock()
}

// DefaultManifestURLs 是出厂候选清单地址，**按优先级排列**。
//
// 为什么是列表而不是单个地址：清单托管在 GitHub 的静态分支上，而
// raw.githubusercontent.com 在部分网络（尤其国内机房）会被中间设备直接返回
// 5xx —— 那不是超时，是对方明确回了一个错误状态。单源设计下这一条就足以让
// "检查更新"永久失败，且没有任何自救手段。
//
// 顺序与取舍：
//  1. Contents API 放第一位：它读的是仓库当前内容，**没有 CDN 缓存**。
//     这是唯一能保证"发版后立刻看见"的源 —— 实测 raw 在清单写好后仍有约 16 分钟
//     回旧版本（见下一条），而回落只发生在"失败"时，永远轮不到后面的源。
//  2. raw 第二位：发布流水线直写、无速率限制，但**有十几分钟的 CDN 缓存**。
//     它的定位是"限流后的兜底"：Contents API 匿名 60 次/小时/IP，
//     403 时自动落到这里，最坏情况是晚十几分钟发现新版本。
//  3. jsDelivr 两个边缘域名兜底：独立 CDN、国内可达性最好，代价是 `@branch` 有小时级
//     缓存延迟 —— 作为最后一层完全可以接受（晚一点发现新版本，好过永远发现不了）。
//
// 为什么不是"raw 在前 + 发现陈旧再换源"：那需要引入"已知最新版本"这类跨请求状态，
// 才能判断拿到的内容是否陈旧；而内容陈旧的判据本身又会与 LastGood 混淆。
// 直接让实时的源排第一，判据只有一条（成功即采用），逻辑最简单。
//
// 必须都是**不重定向的直出地址**：抓取用 netguard 的禁重定向策略，
// `github.com/.../releases/latest/download/...` 是 302，会被判成 http_status。
var DefaultManifestURLs = []string{
	// Contents API：实时（无 CDN 缓存），响应是 base64 包装 —— 由 parseManifest 的
	// unwrapContentsAPI 兼容。匿名速率限制 60 次/小时/IP，403 时自动落到下一个源。
	"https://api.github.com/repos/abcd153334/lingdong-api/contents/release.json?ref=release-manifest",
	"https://raw.githubusercontent.com/abcd153334/lingdong-api/release-manifest/release.json",
	"https://fastly.jsdelivr.net/gh/abcd153334/lingdong-api@release-manifest/release.json",
	"https://gcore.jsdelivr.net/gh/abcd153334/lingdong-api@release-manifest/release.json",
}

// DefaultManifestURL 是候选列表的第一项。
//
// 保留它是因为两处外部语义仍需要"一个地址"：管理台展示"生效地址"、以及
// 文档/部署说明里给出的那个 URL。真正的抓取请走 manifestURLs()。
var DefaultManifestURL = DefaultManifestURLs[0]

// OffValue 是"显式关闭检查"的取值。空串表示"用出厂默认"，两者必须能区分 ——
// 否则管理员没有任何办法关掉这个出站请求。
const OffValue = "off"

// Shared 返回进程内唯一实例（管理台读路径与后台定时任务共用同一份）。
//
// 唯一性是**契约**：冷却（15s）与结果缓存都挂在实例上。各调用方自己 new 的话，
// 冷却与缓存同时失效，"点一下检查"就变成"对第三方站点发一次请求"；
// 后台任务抓到的结果也没法被管理台看到（两个缓存互不相干）。
func Shared() *Service { return shared }

var shared = New()

// ManifestURL 返回生效的**首个**清单地址（未配置走出厂默认，off 返回空串）。
//
// 只用于展示与兼容旧调用方。真正抓取必须用 manifestURLs()：它带候选链。
// CustomManifestURL 返回**运营显式配置**的地址；空表示用的是官方默认源。
//
// 存在的理由和 ManifestURL 不同：ManifestURL 是"本次实际用哪个源"（含官方默认），
// 适合排障与错误归属；而界面上的"更新源"输入框不该把官方地址暴露成可编辑的值 ——
// 那会让人以为"官方源是我填的"，也容易在误改后不知道怎么回去。
// 这里只回答"用户有没有设过自己的源"。
func CustomManifestURL() string {
	v := strings.TrimSpace(conf.System().String(ConfigKey, ""))
	if v == "" || v == OffValue {
		return ""
	}
	return v
}

func ManifestURL() string {
	urls := manifestURLs()
	if len(urls) == 0 {
		return ""
	}
	return urls[0]
}

// manifestURLs 返回本次生效的候选地址链。
//
// 规则刻意分成两种，不能合并：
//   - 运营显式配置了地址 ⇒ **只试它**。绝不能自动回落官方源：自建 fork 的人
//     配自己的清单，就是要跟自己的发布；悄悄切到官方会给他推出不属于他的版本。
//   - 没配置 ⇒ 用出厂候选链，逐个试。
func manifestURLs() []string {
	v := strings.TrimSpace(conf.System().String(ConfigKey, ""))
	switch v {
	case "":
		out := make([]string, len(DefaultManifestURLs))
		copy(out, DefaultManifestURLs)
		return out
	case OffValue:
		return nil
	}
	return []string{v}
}

// Status 只读缓存，**绝不发起网络请求**。
//
// GET 接口必须走它：管理台每 5 分钟拉一次状态，若 GET 会触发抓取，
// 就等于让"打开页面"变成对第三方站点的周期性请求。
func (s *Service) Status() Status {
	urls := manifestURLs()
	if len(urls) == 0 {
		return Status{Configured: false, ErrorKind: KindNotConfigured}
	}
	key := strings.Join(urls, " ")
	s.mu.Lock()
	// 地址换了 ⇒ 旧结果对新地址没有意义。返回"已配置但未检查"。
	if s.cachedURL == key {
		st := s.st
		s.mu.Unlock()
		st.Configured = true
		return st
	}
	cache := s.cache
	s.mu.Unlock()

	// 本进程还没检查过：用共享结论兜底，让"非 leader 副本"也能回答同一份结果。
	if cache != nil {
		if raw, ok := cache.Load(context.Background(), cacheKey(key)); ok {
			var cs cachedStatus
			if json.Unmarshal(raw, &cs) == nil && !cs.CheckedAt.IsZero() {
				st := cs.status()
				// 写回进程内缓存，下一次 GET 不再走 Redis。
				s.mu.Lock()
				if s.cachedURL != key {
					s.cachedURL, s.st = key, st
				}
				s.mu.Unlock()
				return st
			}
		}
	}
	return Status{Configured: true, ErrorKind: KindNone}
}

// Check 抓一次清单。allowCached=false 时忽略"结果新鲜"这一条（但仍遵守冷却）。
func (s *Service) Check(ctx context.Context, allowCached bool) Status {
	urls := manifestURLs()
	if len(urls) == 0 {
		return Status{Configured: false, ErrorKind: KindNotConfigured}
	}
	// 缓存键是整条候选链：只配了一个地址时它退化成那个地址，行为与单源版本一致。
	key := strings.Join(urls, " ")

	s.mu.Lock()
	if s.cachedURL == key && allowCached && time.Since(s.lastAttempt) < cooldown {
		st := s.st
		s.mu.Unlock()
		st.Configured = true
		return st
	}
	s.mu.Unlock()

	s.fetchMu.Lock()
	defer s.fetchMu.Unlock()
	// 排队期间别人已经抓过：直接复用，避免"连点 5 次 = 5 次出站"。
	s.mu.Lock()
	if s.cachedURL == key && time.Since(s.lastAttempt) < cooldown {
		st := s.st
		s.mu.Unlock()
		st.Configured = true
		return st
	}
	s.mu.Unlock()

	st := s.fetchAny(ctx, urls)

	s.mu.Lock()
	// 本次失败就沿用上次成功的那份，只做展示兜底（Latest 保持 nil，OK() 仍为 false）。
	if st.ErrorKind != KindNone && s.cachedURL == key {
		prev := s.st
		if prev.Latest != nil && prev.ErrorKind == KindNone {
			st.LastGood, st.LastGoodAt = prev.Latest, prev.CheckedAt
		} else if prev.LastGood != nil {
			st.LastGood, st.LastGoodAt = prev.LastGood, prev.LastGoodAt
		}
	}
	s.cachedURL = key
	s.st = st
	// 失败也刷新 lastAttempt：冷却的目的之一是"别把目标站点打成靶子"。
	s.lastAttempt = time.Now()
	cache := s.cache
	s.mu.Unlock()

	// 共享给其它副本：只写脱敏字段（不含 Source/Attempts 的原始地址）。
	if cache != nil {
		cs := cachedStatus{
			CheckedAt:  st.CheckedAt,
			ErrorKind:  st.ErrorKind,
			HTTPStatus: st.HTTPStatus,
			Latest:     st.Latest,
			LastGood:   st.LastGood,
			LastGoodAt: st.LastGoodAt,
		}
		if raw, err := json.Marshal(cs); err == nil {
			cache.Store(context.Background(), cacheKey(key), raw, cacheTTL)
		}
	}

	st.Configured = true
	return st
}

// fetchAny 依次尝试候选源，命中即止。
//
// 为什么"任何失败都换下一个"而不是只对 5xx 换：404 说明这个源上根本没有文件
// （分支名改了、仓库改名了），超时说明链路不通 —— 它们在"该换源了"这件事上
// 是同一种结论。真正的区别留给 Attempts 记录，由界面展示给运维。
func (s *Service) fetchAny(ctx context.Context, urls []string) Status {
	attempts := make([]Attempt, 0, len(urls))
	var last Status
	for _, u := range urls {
		st := s.fetch(ctx, u)
		attempts = append(attempts, Attempt{URL: u, ErrorKind: st.ErrorKind, HTTPStatus: st.HTTPStatus})
		st.Source = u
		if st.ErrorKind == KindNone {
			st.Attempts = attempts
			return st
		}
		last = st
	}
	// 全部失败：保留最后一个源的错误码，但把整条尝试记录带上，
	// 让界面能说清"三个源分别怎么失败的"。
	last.Attempts = attempts
	return last
}

// fetch 是唯一出站点。所有失败都收敛成 ErrorKind，不上抛 ——
// 调用方（管理台）需要的是"为什么不知道"，不是一个 500。
func (s *Service) fetch(ctx context.Context, url string) Status {
	st := Status{CheckedAt: time.Now().UTC()}

	// https-only：清单决定"要不要把线上换成另一个版本"，明文链路可被中间人改写。
	// http 一律拒，即使目标在公网。
	if !strings.HasPrefix(url, "https://") {
		st.ErrorKind = KindBlocked
		return st
	}
	fctx, cancel := context.WithTimeout(ctx, fetchTimout)
	defer cancel()
	if s.validate != nil {
		if err := s.validate(fctx, url); err != nil {
			st.ErrorKind = KindBlocked
			return st
		}
	}

	req, err := http.NewRequestWithContext(fctx, http.MethodGet, url, nil)
	if err != nil {
		st.ErrorKind = KindBlocked
		return st
	}
	// 固定 UA：便于对方站点在日志里认出这类请求（出问题时能对账）。
	req.Header.Set("User-Agent", "lingdong-api/release-check")
	req.Header.Set("Accept", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		st.ErrorKind = classifyErr(err)
		return st
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		st.ErrorKind = KindHTTPStatus
		st.HTTPStatus = resp.StatusCode
		return st
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		st.ErrorKind = classifyErr(err)
		return st
	}
	if len(body) > maxBytes {
		st.ErrorKind = KindTooLarge
		return st
	}

	rel, kind := parseManifest(body)
	if kind != KindNone {
		st.ErrorKind = kind
		return st
	}
	st.Latest = rel
	return st
}

// parseManifest 解析并校验清单。返回的 ErrorKind 是**唯一**的拒绝原因。
func parseManifest(body []byte) (*Release, string) {
	body, ok := unwrapContentsAPI(body)
	if !ok {
		return nil, KindBadJSON
	}
	var m struct {
		Schema int      `json:"schema"`
		Latest *Release `json:"latest"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&m); err != nil {
		return nil, KindBadJSON
	}
	if m.Schema != 1 {
		return nil, KindUnsupportedSchema
	}
	if m.Latest == nil {
		return nil, KindBadJSON
	}
	rel := *m.Latest
	rel.Version = strings.TrimSpace(rel.Version)
	rel.Tag = strings.TrimSpace(rel.Tag)
	rel.Commit = strings.TrimSpace(rel.Commit)
	rel.URL = strings.TrimSpace(rel.URL)
	rel.ArchiveURL = strings.TrimSpace(rel.ArchiveURL)
	rel.Notes = strings.TrimSpace(rel.Notes)
	rel.PublishedAt = strings.TrimSpace(rel.PublishedAt)
	rel.Digest = strings.TrimSpace(rel.Digest)
	rel.State = strings.TrimSpace(rel.State)

	if !ValidVersion(rel.Version) {
		return nil, KindInvalidVersion
	}
	// tag 缺省等于 version（绝大多数发布就是这样）。
	if rel.Tag == "" {
		rel.Tag = rel.Version
	}
	// tag 会被拼进 git 命令，形状必须与版本号一致 —— 这是命令注入的第一道闸。
	if !ValidTag(rel.Tag) {
		return nil, KindInvalidVersion
	}
	if rel.Commit != "" && !commitRe.MatchString(rel.Commit) {
		return nil, KindInvalidField
	}
	// 发布说明里的链接会渲染成可点的 <a>：只允许 https，避免 javascript: 之类。
	if rel.URL != "" && !strings.HasPrefix(rel.URL, "https://") {
		return nil, KindInvalidField
	}
	if rel.ArchiveURL != "" && !strings.HasPrefix(rel.ArchiveURL, "https://") {
		return nil, KindInvalidField
	}
	// digest 可选；给了就必须是合法摘要 —— 它是"清单 ↔ 镜像"唯一的强绑定，
	// 形状不对时宁可拒绝，也不要带着一个假摘要往下走。
	if rel.Digest != "" && !digestRe.MatchString(rel.Digest) {
		return nil, KindInvalidField
	}
	// 缺省 published：老清单没有这个字段，不能被判非法。
	if rel.State == "" {
		rel.State = StatePublished
	}
	switch rel.State {
	case StatePublished, StatePublishing, StateFailed:
	default:
		return nil, KindInvalidField
	}
	if len(rel.Notes) > 500 {
		rel.Notes = rel.Notes[:500]
	}
	if len(rel.PublishedAt) > 40 {
		rel.PublishedAt = rel.PublishedAt[:40]
	}
	return &rel, KindNone
}

// unwrapContentsAPI 兼容 GitHub Contents API 的响应壳。
//
// Contents API 返回的是 `{"encoding":"base64","content":"<base64>", ...}`，
// 而不是文件原文；不脱壳就会被判成 bad_json —— 那会把一个可用的备用源白扔掉。
//
// 判据要求 encoding == "base64" **且** content 非空：真正的清单里不会有这两个字段，
// 所以"看起来像清单"的响应不会被误当成包装体。
//
// 第二个返回值 ok=false 表示"确实是包装体，但 base64 解不开"。这时必须报 bad_json
// 而不是继续按原文解析 —— 否则外壳会被当成清单，错误信息变成误导性的
// unsupported_schema（schema 缺失），运维会去查版本号而不是查响应体。
func unwrapContentsAPI(body []byte) ([]byte, bool) {
	var env struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return body, true
	}
	if env.Encoding != "base64" || env.Content == "" {
		return body, true
	}
	// API 会在 base64 里插换行，先去掉再解。
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(env.Content, "\n", ""))
	if err != nil {
		return nil, false
	}
	return raw, true
}

// classifyErr 把网络错误分成"超时"与"其它"。
//
// 为什么要分：超时是"我等到上限了"（可能对方只是慢），其它多半是 DNS/证书/连不上
// （配置错了更可能）。两者的处置不同，给运维看的文案也不同。
func classifyErr(err error) string {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return KindTimeout
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return KindTimeout
	}
	return KindNetwork
}
