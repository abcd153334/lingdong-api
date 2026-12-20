// Package canvasjob 提供画布执行面的令牌与同步调用基件。
//
// 本文件只做**无状态令牌**：执行节点用 run token 调 LLM 网关时，
// 服务端据此还原「哪个用户、哪个项目、哪个任务、哪条模型」。
// 令牌不携带任何厂商密钥，也不允许跨任务复用。
package canvasjob

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// 令牌错误：调用方按错误类型决定 401 还是 403，不靠字符串匹配。
var (
	ErrTokenInvalid  = errors.New("canvasjob: 令牌无效")
	ErrTokenExpired  = errors.New("canvasjob: 令牌已过期")
	ErrTokenMismatch = errors.New("canvasjob: 令牌作用域不匹配")
	ErrSecretMissing = errors.New("canvasjob: 未配置执行面密钥")
)

// RunClaims 是 run token 的载荷。
type RunClaims struct {
	// UserID 是实际计费/会话密钥主体（payer）。
	UserID    uint64 `json:"uid"`
	// ActorID 是发起操作的成员（审计/配额归属）；0 时回退 UserID。
	ActorID   uint64 `json:"actor,omitempty"`
	ProjectID string `json:"pid"`
	RunID     string `json:"run"`
	// TaskID 钉死签发它的任务（canvas_tasks.id）：任务进入终态后令牌即失效。
	TaskID string `json:"task,omitempty"`
	// EntryID 限定可用模型：网关拒绝「拿 A 模型的令牌调 B 模型」。
	EntryID   string `json:"entry"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

// WorkerSecret 读取执行面共享密钥。
//
// 为什么用同一个密钥签 run token：执行节点本来就要持有它调内部通道；
// 再引入第二把密钥只会多一个轮换点，安全收益为零（两者同等信任级）。
func WorkerSecret() ([]byte, error) {
	raw := strings.TrimSpace(os.Getenv("LD_CANVAS_WORKER_SECRET"))
	if raw == "" {
		return nil, ErrSecretMissing
	}
	return []byte(raw), nil
}

// IssueRunToken 签发一枚 run token（HS256，形如 JWT，但不引入第三方库）。
func IssueRunToken(secret []byte, claims RunClaims, ttl time.Duration) (string, error) {
	if len(secret) == 0 {
		return "", ErrSecretMissing
	}
	if claims.UserID == 0 || claims.ProjectID == "" || claims.RunID == "" {
		return "", fmt.Errorf("%w：缺少 uid/pid/run", ErrTokenInvalid)
	}
	// 只有「未指定」才取默认；负数保留原样，便于测试与即时失效（运维强制下线）。
	if ttl == 0 {
		ttl = 2 * time.Hour
	}
	now := time.Now()
	claims.IssuedAt = now.Unix()
	claims.ExpiresAt = now.Add(ttl).Unix()

	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	body := header + "." + base64.RawURLEncoding.EncodeToString(payload)
	return body + "." + sign(secret, body), nil
}

// ParseRunToken 校验签名与有效期，返回载荷。
func ParseRunToken(secret []byte, token string) (*RunClaims, error) {
	if len(secret) == 0 {
		return nil, ErrSecretMissing
	}
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return nil, ErrTokenInvalid
	}
	want := sign(secret, parts[0]+"."+parts[1])
	if subtle.ConstantTimeCompare([]byte(want), []byte(parts[2])) != 1 {
		return nil, ErrTokenInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, ErrTokenInvalid
	}
	var claims RunClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, ErrTokenInvalid
	}
	if claims.ExpiresAt > 0 && time.Now().Unix() > claims.ExpiresAt {
		return nil, ErrTokenExpired
	}
	return &claims, nil
}

// CheckScope 校验令牌是否可用于给定项目/模型。
func (c *RunClaims) CheckScope(projectID, entryID string) error {
	if c == nil {
		return ErrTokenInvalid
	}
	if projectID != "" && c.ProjectID != projectID {
		return ErrTokenMismatch
	}
	if entryID == "" {
		return nil
	}
	if c.EntryID != "" && c.EntryID != entryID {
		return ErrTokenMismatch
	}
	return nil
}

func sign(secret []byte, body string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
