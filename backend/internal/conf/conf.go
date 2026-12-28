package conf

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/joho/godotenv"
)

// Env 是从环境变量加载的进程级配置。
type Env struct {
	AppEnv           string
	ListenAddr       string
	DatabaseURL      string
	RedisAddr        string
	RedisPassword    string
	RedisDB          int
	AppEncryptionKey string
	LogLevel         string
	// StorageDir 是本地文件存储根目录（storage.active=none|minio 时的本地副本根路径）。
	StorageDir string

	// NodeMode 是**这台机器**的角色：full=门户+API；api=只有 API。
	//
	// api 模式下未登记的对外路径一律 404（见 middleware.APISurfaceOnly）：
	// 门户、管理台、文档站都不存在，域名根也不可访问。
	//
	// 为什么只能放环境变量：这是每台机器不同的属性。放进 system_config 会变成
	// "任何一台保存一次就把所有节点（含主站）切成同一模式"，门户会整体消失。
	NodeMode string
	// ClusterMode 表示这台机器与别的机器共用一个数据库（多节点部署）。
	//
	// 唯一作用是禁止本地磁盘存储：多节点共库时对象只落在一台机器的盘上，
	// 其它节点读同一个 key 必然 410。单机部署保持 0，行为与改造前一致。
	ClusterMode bool

	// TrustedProxies 是允许提供 X-Forwarded-For 的反向代理列表（LD_TRUSTED_PROXIES，逗号分隔）。
	//
	// 空 = 不信任任何代理，ClientIP() 取 TCP 对端地址。**不要**在没搞清拓扑时填 0.0.0.0/0：
	// 那等于把 IP 白名单与限流分桶交给请求头，任何人都能声称自己是任意 IP。
	TrustedProxies string

	// Timezone 是业务时区（默认 Asia/Shanghai），决定「今日 / 本月 / 趋势分桶」的日界。
	//
	// 为什么不复用容器 TZ：容器的 TZ 同时影响日志时间戳与 DB 会话时区，
	// 而运营想要的「今天」是一个业务概念，不该被部署形态绑死。
	// 解析与用法唯一处：service/stats/day.go（非法值回落 UTC 并告警，不阻断启动）。
	Timezone string

	// ---- 认证（Cookie 会话）----
	//
	// CookieSecure 控制会话 Cookie 的 Secure 属性（LD_COOKIE_SECURE）。
	//
	// 默认值按环境推导：dev 下为 false（http://localhost 不是安全上下文，
	// 带 Secure 的 Cookie 浏览器会直接丢弃 → 本地怎么登录都失败），
	// 其余环境默认 true。生产必须 true，否则同链路上的任何明文请求都会带走会话票据。
	//
	// **实际写 Cookie 时以 CookieSecureMode 为准**（见 authcookie）：auto 模式要按
	// 每个请求的协议决定，静态布尔值表达不了。这个字段保留给"想要一个粗粒度判断"的
	// 调用方，在 auto 下按环境给出保守值（prod 视为 true）。
	CookieSecure bool
	// CookieSecureMode 是 LD_COOKIE_SECURE 的归一值：auto（默认）/ true / false。
	//
	// auto 的语义：请求经 TLS（或入口声明 X-Forwarded-Proto=https）才加 Secure，
	// 明文 http 不加。这样「本机 http 先验一遍」与「生产上 TLS」用同一份配置，
	// 不需要用户为了第一次登录先配证书（那是 new-api 用两个变量解决、我们用零个）。
	// 代价是：入口忘了传 X-Forwarded-Proto 时，https 请求会拿到不带 Secure 的 Cookie
	// —— 所以模板里必须有那一行（deploy/edge/nginx/snippets/proxy-common.conf 已带）。
	CookieSecureMode string
	// CookieSameSiteMode 是 LD_COOKIE_SAMESITE 的归一值：lax（默认）/ none / strict。
	// 同站子域（app.example.com ↔ api.example.com）用 lax；真正跨站才需要 none（必须 Secure）。
	CookieSameSiteMode string
	// AllowedOrigins 是独立 Web 应用的允许来源（LD_ALLOWED_ORIGINS，逗号分隔）：
	// 统一用于 CORS 预检、WebSocket Origin、支付回跳/邀请链接与媒体 CORS。
	//
	// 空 = 只允许同源（默认）。同源部署（nginx 反代）下 CSRF 靠 Origin 校验即可，
	// 不需要任何 CORS 头。**不要**填 `*`：允许来源必须精确匹配。
	AllowedOrigins string
	// CaptchaTestCode 是测试环境的固定验证码（LD_CAPTCHA_TEST_CODE）。
	//
	// 仅 APP_ENV=dev|test 生效；生产设置它会被 ValidateSecrets 拒绝启动。
	// e2e 无法 OCR 图形验证码，只能靠它；真实校验由 Go 层用例覆盖。
	CaptchaTestCode string
}

// defaultCookieSecure 按环境推导 Cookie 的 Secure 默认值。
func defaultCookieSecure() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) {
	case "", "dev", "test":
		return false
	}
	return true
}

// cookieSecureMode 归一 LD_COOKIE_SECURE。非法值按环境取保守档：
// prod 视作 true（宁可不登录，也不发明文会话），dev/test 视作 auto。
func cookieSecureMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LD_COOKIE_SECURE"))) {
	case "", "auto":
		return "auto"
	case "1", "true", "yes", "on":
		return "true"
	case "0", "false", "no", "off":
		return "false"
	}
	if defaultCookieSecure() {
		return "true"
	}
	return "auto"
}

// cookieSameSiteMode 归一 LD_COOKIE_SAMESITE。非法值原样返回，由 ValidateSecrets 拒绝启动，
// 避免配置写错却静默回落到 Lax（跨站部署会表现为“登录后写请求全 403”）。
func cookieSameSiteMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LD_COOKIE_SAMESITE"))) {
	case "", "lax":
		return "lax"
	case "none", "strict":
		return strings.ToLower(strings.TrimSpace(os.Getenv("LD_COOKIE_SAMESITE")))
	default:
		return strings.ToLower(strings.TrimSpace(os.Getenv("LD_COOKIE_SAMESITE")))
	}
}

var current Env

// LoadPath 先加载**指定路径**的 .env，再照常 Load。
//
// godotenv.Load 不覆盖已存在的环境变量，所以"先加载的那个文件优先" ——
// 这正是需要的行为：更新执行器在 dev 形态下要读仓库里的 `backend/.env`
// （本地库地址写在那里），而它的当前目录可能是仓库根。
//
// 只给执行器用。主程序永远读当前目录，避免生产误读仓库里的样例文件。
func LoadPath(path string) Env {
	if path != "" {
		_ = godotenv.Load(path)
	}
	return Load()
}

// Load 读取 .env（若存在）与环境变量，缺失项取默认值，并缓存到全局供各组件读取。
func Load() Env {
	_ = godotenv.Load()

	// Cookie 模式只解析一次，两个字段必须同源（分开各调一次迟早分叉）。
	csMode := cookieSecureMode()

	current = Env{
		// 不再默认 "dev"：缺省值会让「忘了设 APP_ENV」的部署自动获得 dev 的全部放宽
		// （Cookie 无 Secure、CSRF 来源放宽、公开示例密钥只告警）。空值由
		// ValidateSecrets 拒绝启动，把配置错误挡在进程入口而不是留到运行期。
		AppEnv:           strings.TrimSpace(os.Getenv("APP_ENV")),
		ListenAddr:       listenAddrDef,
		DatabaseURL:      os.Getenv("DATABASE_URL"),
		RedisAddr:        getenv("REDIS_ADDR", "localhost:6379"),
		RedisPassword:    os.Getenv("REDIS_PASSWORD"),
		RedisDB:          redisDBDef,
		AppEncryptionKey: os.Getenv("APP_ENCRYPTION_KEY"),
		// StorageDir 仅内部/本地开发使用（容器内由 compose 固定注入），不进部署模板。
		StorageDir: getenv("STORAGE_DIR", "./data"),

		NodeMode:       nodeMode(os.Getenv("LD_NODE_MODE")),
		ClusterMode:    getenvBool("LD_CLUSTER_MODE", false),
		TrustedProxies: strings.TrimSpace(os.Getenv("LD_TRUSTED_PROXIES")),
		Timezone:       getenv("LD_TZ", "Asia/Shanghai"),

		// CookieSecure 只作为粗粒度判断（prod 视为 true）；真正写 Cookie 用 CookieSecureMode。
		CookieSecure:       csMode == "true" || (csMode == "auto" && defaultCookieSecure()),
		CookieSecureMode:   csMode,
		CookieSameSiteMode: cookieSameSiteMode(),
		AllowedOrigins:     strings.TrimSpace(os.Getenv("LD_ALLOWED_ORIGINS")),
		CaptchaTestCode:    strings.TrimSpace(os.Getenv("LD_CAPTCHA_TEST_CODE")),
	}
	return current
}

// EnvConfig 返回已加载的进程级配置。
func EnvConfig() Env {
	e := current
	// 读边界归一：单测与工具可能不调用 Load，零值不该让对外契约出现空模式。
	// 生产路径上 Load 一定会填，这里只是保证 /api/health 的 mode 恒为 full|api。
	if e.NodeMode == "" {
		e.NodeMode = NodeModeFull
	}
	if e.CookieSameSiteMode == "" {
		e.CookieSameSiteMode = "lax"
	}
	return e
}

// NodeMode 的两种取值。
const (
	NodeModeFull = "full"
	NodeModeAPI  = "api"
)

// 进程监听与 Redis 库号固定（原 LISTEN_ADDR / REDIS_DB 环境变量已移除）。
const (
	listenAddrDef = ":8080"
	redisDBDef    = 0
)

// IsAPIMode 表示本机只提供 API（不提供任何前端）。
func (e Env) IsAPIMode() bool { return e.NodeMode == NodeModeAPI }

// nodeMode 归一 LD_NODE_MODE：空 = full；其余保留归一后的值，交给 ValidateNodeMode 判定。
//
// 不在 Load 里直接 Fatal：Load 被测试与工具复用，拒绝启动必须由 main 决定。
func nodeMode(raw string) string {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return NodeModeFull
	}
	return v
}

// ValidateNodeMode 在启动最早期校验模式值。
//
// 为什么非法值必须拒绝启动：拼错（`LD_NODE_MODE=API` 大写没问题，但 `ap` / `only`
// 会被归一成未知值）时若静默按 full 跑，运维以为"已经关掉了前端"，实际门户还开着。
func ValidateNodeMode(e Env) error {
	switch e.NodeMode {
	case NodeModeFull, NodeModeAPI:
		return nil
	}
	return fmt.Errorf("LD_NODE_MODE 只能是 full 或 api（当前 %q）：full=门户+API，api=仅 API", e.NodeMode)
}

// SystemConfig 是 system_config 表的内存镜像（键名规则「模块.字段」），支持热更新。
type SystemConfig struct {
	mu     sync.RWMutex
	values map[string]json.RawMessage
	subs   []func(changed []string)
}

var systemConfig = &SystemConfig{values: make(map[string]json.RawMessage)}

// System 返回全局 system_config 内存镜像。
func System() *SystemConfig { return systemConfig }

// PortalEnabled 是「门户端是否开启」的**唯一读取点**（运营模式）。
//
// 缺键 / 脏值一律回落 true（= 改造前的行为）：把正常站点挡在门外，
// 比多放一次请求糟糕得多。三个消费点（会话闸、发券闸、注册闸）与
// /api/portal/config 的下发都必须走这里 —— 各自 Unmarshal 到 bool 零值
// 会让老库静默变成「纯服务端」。
func PortalEnabled() bool { return System().Bool("portal_enabled", true) }

// Get 按 key 取值（未设置时 ok=false）。
func (s *SystemConfig) Get(key string) (json.RawMessage, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.values[key]
	return v, ok
}

// Subscribe 注册配置变更订阅者：热更新完成后按本次变更键集回调。
// 回调在写锁之外执行，但禁止在其中再次写配置（避免重入）。
func (s *SystemConfig) Subscribe(fn func(changed []string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subs = append(s.subs, fn)
}

// notify 在锁外逐个回调订阅者。
func (s *SystemConfig) notify(changed []string) {
	s.mu.RLock()
	subs := make([]func([]string), len(s.subs))
	copy(subs, s.subs)
	s.mu.RUnlock()
	for _, fn := range subs {
		fn(changed)
	}
}

// Set 写入单个 key 并通知订阅者。
func (s *SystemConfig) Set(key string, value json.RawMessage) {
	s.mu.Lock()
	s.values[key] = value
	s.mu.Unlock()
	s.notify([]string{key})
}

// SetMany 在同一把写锁内写入整包配置，随后一次性通知订阅者。
//
// 为什么必须比逐个 Set 更强：结算口径由两个互不相干的键组成
// （site.currency / recharge_ratio）。逐个 Set 时存在一个真实窗口 ——
// 币种已改成 USD 而 qpc 还是人民币的 69444，此刻任何一次冻结都会
// 把「$1 = 69444 额度」写进快照，用户实付放大 7.2 倍，且事后无法复现。
// BillingBasis 在同一把读锁内读这两个键，配上 SetMany 的一次性写锁，
// 中间态才真正不可达。
func (s *SystemConfig) SetMany(values map[string]json.RawMessage) {
	if len(values) == 0 {
		return
	}
	keys := make([]string, 0, len(values))
	s.mu.Lock()
	for k, v := range values {
		s.values[k] = v
		keys = append(keys, k)
	}
	s.mu.Unlock()
	s.notify(keys)
}

// All 返回当前键集快照。
func (s *SystemConfig) All() map[string]json.RawMessage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]json.RawMessage, len(s.values))
	for k, v := range s.values {
		out[k] = v
	}
	return out
}

// Reload 用给定键集整体替换内存镜像（热更新入口），随后通知订阅者。
func (s *SystemConfig) Reload(values map[string]json.RawMessage) {
	s.mu.Lock()
	s.values = values
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	s.mu.Unlock()
	s.notify(keys)
}

// ---------- 类型化读取（统一配置读取入口，供 S10 及后续步骤消费） ----------

// Int 读取整型键；缺键/解析失败/非正数时取 def。
func (s *SystemConfig) Int(key string, def int64) int64 {
	raw, ok := s.Get(key)
	if !ok {
		return def
	}
	var v int64
	if err := json.Unmarshal(raw, &v); err != nil || v <= 0 {
		return def
	}
	return v
}

// Float 读取浮点键；缺键/解析失败/非正数时取 def。
func (s *SystemConfig) Float(key string, def float64) float64 {
	raw, ok := s.Get(key)
	if !ok {
		return def
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil || v <= 0 {
		return def
	}
	return v
}

// Bool 读取布尔键；缺键/解析失败时取 def。
func (s *SystemConfig) Bool(key string, def bool) bool {
	raw, ok := s.Get(key)
	if !ok {
		return def
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		return def
	}
	return v
}

// String 读取字符串键；缺键/解析失败时取 def。
func (s *SystemConfig) String(key string, def string) string {
	raw, ok := s.Get(key)
	if !ok {
		return def
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return def
	}
	return v
}

// Unmarshal 将键值解析到 out；缺键或解析失败返回 false。
func (s *SystemConfig) Unmarshal(key string, out any) bool {
	raw, ok := s.Get(key)
	if !ok {
		return false
	}
	return json.Unmarshal(raw, out) == nil
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// getenvBool 解析布尔型开关：接受 1/true/yes/on 与 0/false/no/off（大小写不敏感）。
func getenvBool(key string, def bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	switch v {
	case "":
		return def
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}
