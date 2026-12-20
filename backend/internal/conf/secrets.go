package conf

import (
	"fmt"
	"lingdong-api/internal/pkg/originallow"
	"os"
	"strings"
)

// sensitiveEnvKeys 是「加载进 Env 之后就该从进程环境里消失」的变量。
//
// 环境变量对同 UID 的任意进程都可读（Linux /proc/<pid>/environ），插件子进程
// 默认还会整份继承。密钥只在启动瞬间需要一次，之后一律从 EnvConfig() 取。
//
// JWT_SECRET 是历史变量：登录态已改为服务端会话，代码不再读取；保留在这里
// 只为从旧部署的进程环境里清除它。
var sensitiveEnvKeys = []string{
	"DATABASE_URL",
	"JWT_SECRET",
	"APP_ENCRYPTION_KEY",
	"REDIS_PASSWORD",
}

// UnsetSensitiveEnv 清除敏感环境变量；必须在 Load() 之后调用（Load 之后所有消费者读 EnvConfig()）。
func UnsetSensitiveEnv() {
	for _, k := range sensitiveEnvKeys {
		_ = os.Unsetenv(k)
	}
}

// SensitiveEnvKeys 返回敏感键名（只读副本，供测试与启动自检使用）。
func SensitiveEnvKeys() []string {
	out := make([]string, len(sensitiveEnvKeys))
	copy(out, sensitiveEnvKeys)
	return out
}

// ChildEnv 把敏感键按**已加载的 Env** 拼回 `KEY=value` 形式，供受信任的子进程使用。
//
// 为什么需要它：进程环境里的敏感键在 Load() 之后就被清掉了（见上），而
// 更新执行器是后端的子进程、并且它自己还要再拉起新后端 —— 少了这一层，
// 整条链路上的子进程都会看到"没有 DATABASE_URL"，症状是更新成功但新版本起不来。
//
// 允许的调用点**只有一处**：supervise 拉起 updater / updater 拉起后端。
// 绝不能拿它去武装插件或任何第三方子进程（那正是 UnsetSensitiveEnv 要防的事）。
func ChildEnv(e Env) []string {
	pairs := map[string]string{
		"DATABASE_URL":       e.DatabaseURL,
		"APP_ENCRYPTION_KEY": e.AppEncryptionKey,
		"REDIS_PASSWORD":     e.RedisPassword,
	}
	out := make([]string, 0, len(pairs))
	for _, k := range sensitiveEnvKeys { // 顺序固定，便于日志比对
		if v := strings.TrimSpace(pairs[k]); v != "" {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// publicSecretValues 是**在本仓库里公开过的**示例密钥。
//
// 它们出现在 docker-compose.yml / .env.example / 开发脚本里，任何读过源码的人
// 都能拿它解密。留作默认值等于「部署即失陷」：
//   - APP_ENCRYPTION_KEY 公开 → users 的 API KEY 密文、渠道密钥、/v1/media 能力
//     链接的派生密钥全部可被还原或伪造。
//
// 所以这里不是"建议"，是启动闸门：生产环境命中这些值直接拒绝启动。
var publicSecretValues = map[string]string{
	"0123456789abcdef0123456789abcdef": "APP_ENCRYPTION_KEY",
}

// APP_ENCRYPTION_KEY 的长度门槛。
//
// 服务端一律 SHA-256 派生（crypto.DeriveKey），所以**任意长度都能跑**；门槛只防
// 「口令本身没有熵」。硬下限取 16 而不是 32：现网存在 24 字符密钥且今天正常工作
// （旧实现直用 AES-192），卡到 32 会让升级当天起不来。32 位只作为推荐值，
// 由 preflight 与 .env.example 提示。
const (
	minAppKeyLen         = 16
	recommendedAppKeyLen = 32
)

// ValidateSecrets 校验「一旦泄露就等于交出全站」的密钥，以及只在测试环境允许的后门。
//
// dev/test 只返回警告（本地起服务不该被强口令卡住），其余环境一律拒绝启动 ——
// 带病启动的表现是"一切正常，但任何人都能当管理员"，比启动失败危险得多。
func ValidateSecrets(e Env) (warnings []string, err error) {
	// APP_ENV 必须先显式声明：它决定 Cookie Secure、CSRF 来源放宽、示例密钥是否放行。
	// 给默认值等于「忘了配 = 自动获得 dev 的全部放宽」，这是最容易被忽略的一类失陷。
	if strings.TrimSpace(e.AppEnv) == "" {
		return nil, fmt.Errorf("APP_ENV 未配置：必须显式声明 dev/test/prod（缺省不再视为 dev）")
	}

	devLike := e.AppEnv == "dev" || e.AppEnv == "test"

	// auto 模式下 Secure 按每个请求的协议决定。生产里这是"先把页面跑起来"的入口：
	// 明文 http 时 Cookie 不带 Secure，同链路上的明文请求可能带走会话票据。
	// 不拒绝启动（那会把首次验证卡在证书上），但必须让人看见一次。
	if !devLike && (e.CookieSecureMode == "" || e.CookieSecureMode == "auto") {
		warnings = append(warnings,
			"LD_COOKIE_SECURE=auto：Cookie 的 Secure 取决于请求协议；对外入口不是 https 时不会带（建议仅用于首次验证，正式入口请上 TLS）")
	}

	// 测试固定验证码 = 万能答案。生产出现它等于人机验证被关掉。
	if !devLike && strings.TrimSpace(e.CaptchaTestCode) != "" {
		return nil, fmt.Errorf("LD_CAPTCHA_TEST_CODE 只能用于 dev/test：生产设置它等于关闭人机验证")
	}

	// CORS 白名单含 * 时浏览器会拒绝 credentials，而"回显任意 Origin"等于放弃 CSRF 防护。
	if !devLike && strings.Contains(e.AllowedOrigins, "*") {
		return nil, fmt.Errorf("LD_ALLOWED_ORIGINS 不允许包含 *（携带凭证的跨域请求不能使用通配来源）")
	}
	if _, err := originallow.ValidateList(e.AllowedOrigins); err != nil {
		return nil, err
	}
	switch e.CookieSameSiteMode {
	case "", "lax", "strict":
	case "none":
		if e.CookieSecureMode == "false" {
			return nil, fmt.Errorf("LD_COOKIE_SAMESITE=none 必须配合 Secure Cookie（LD_COOKIE_SECURE 不能为 false）")
		}
		if !devLike && e.CookieSecureMode == "auto" {
			warnings = append(warnings, "LD_COOKIE_SAMESITE=none 且 LD_COOKIE_SECURE=auto：请确保入口始终 HTTPS，否则浏览器会丢弃 SameSite=None 的 Cookie")
		}
	default:
		return nil, fmt.Errorf("LD_COOKIE_SAMESITE 只能是 lax / none / strict，当前为 %q", e.CookieSameSiteMode)
	}

	if devLike {
		if _, bad := publicSecretValues[e.AppEncryptionKey]; bad || strings.TrimSpace(e.AppEncryptionKey) == "" {
			warnings = append(warnings, "APP_ENCRYPTION_KEY 是公开示例值：库里的 API KEY / 渠道密钥可被还原")
		} else if len(strings.TrimSpace(e.AppEncryptionKey)) < minAppKeyLen {
			warnings = append(warnings, fmt.Sprintf(
				"APP_ENCRYPTION_KEY 只有 %d 位：本地可以跑，部署到生产会被拒绝启动", len(strings.TrimSpace(e.AppEncryptionKey))))
		}
		if strings.Contains(e.AllowedOrigins, "*") {
			warnings = append(warnings, "LD_ALLOWED_ORIGINS 含 *：浏览器会拒绝携带凭证的跨域请求")
		}
		return warnings, nil
	}

	switch {
	case strings.TrimSpace(e.AppEncryptionKey) == "":
		return nil, fmt.Errorf("APP_ENCRYPTION_KEY 未配置：拒绝启动（空密钥无法保护库内密文）")
	case isPublicSecret(e.AppEncryptionKey):
		return nil, fmt.Errorf("APP_ENCRYPTION_KEY 仍是公开示例值：拒绝启动，请改用 openssl rand -hex 32 生成")
	case len(strings.TrimSpace(e.AppEncryptionKey)) < minAppKeyLen:
		return nil, fmt.Errorf("APP_ENCRYPTION_KEY 只有 %d 位：至少 %d 位（建议 openssl rand -hex 32）",
			len(strings.TrimSpace(e.AppEncryptionKey)), minAppKeyLen)
	}
	if n := len(strings.TrimSpace(e.AppEncryptionKey)); n < recommendedAppKeyLen {
		warnings = append(warnings, fmt.Sprintf(
			"APP_ENCRYPTION_KEY 为 %d 位：能正常派生，但建议至少 %d 位（openssl rand -hex 32 生成 64 位）",
			n, recommendedAppKeyLen))
	}
	return nil, nil
}

func isPublicSecret(v string) bool {
	_, bad := publicSecretValues[strings.TrimSpace(v)]
	return bad
}
