// Package webtoken 是独立 Web 应用会话引用令牌（lda_）的唯一签发与校验点。
//
// 令牌不携带用户资料，只引用 user_sessions 中的一条会话；每次鉴权仍回查会话表，
// 因此撤销、改密、空闲/绝对过期都即时生效。客户端仅作 Bearer 使用：
// 同源部署经 Cookie 桥换取且只留内存；跨域部署登录直接下发并按部署作用于
// IndexedDB 保存，退出/失效/改密时立即清理，不写 localStorage/sessionStorage。
package webtoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"golang.org/x/crypto/hkdf"

	"lingdong-api/internal/conf"
)

const (
	Prefix   = "lda_"
	Version  = 1
	hkdfInfo = "lingdong/lda/v1"
)

var (
	ErrInvalid = errors.New("webtoken: invalid token")
	ErrExpired = errors.New("webtoken: token expired")
	ErrNoKey   = errors.New("webtoken: APP_ENCRYPTION_KEY not configured")
)

// Claims 是令牌载荷；不包含用户名/角色等可陈旧资料。
type Claims struct {
	V   int    `json:"v"`
	UID uint64 `json:"u"`
	SID uint64 `json:"s"`
	Iat int64  `json:"i"`
	Exp int64  `json:"e"`
}

func deriveKey() ([]byte, error) {
	secret := strings.TrimSpace(conf.EnvConfig().AppEncryptionKey)
	if secret == "" {
		return nil, ErrNoKey
	}
	k := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, []byte(secret), nil, []byte(hkdfInfo)), k); err != nil {
		return nil, err
	}
	return k, nil
}

// IsToken 判断形态是否为 Web 会话引用令牌。
func IsToken(s string) bool { return strings.HasPrefix(strings.TrimSpace(s), Prefix) }

// Issue 签发绑定 uid + session 的令牌，exp 使用会话的绝对过期时间。
func Issue(uid, sessionID uint64, expiresAt time.Time) (string, error) {
	if uid == 0 || sessionID == 0 || expiresAt.IsZero() {
		return "", ErrInvalid
	}
	key, err := deriveKey()
	if err != nil {
		return "", err
	}
	now := time.Now()
	payload, err := json.Marshal(Claims{
		V: Version, UID: uid, SID: sessionID, Iat: now.Unix(), Exp: expiresAt.Unix(),
	})
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return Prefix + body + "." + sig, nil
}

// Parse 校验签名、版本与过期时间。
func Parse(token string) (*Claims, error) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, Prefix) {
		return nil, ErrInvalid
	}
	key, err := deriveKey()
	if err != nil {
		return nil, err
	}
	rest := strings.TrimPrefix(token, Prefix)
	i := strings.LastIndexByte(rest, '.')
	if i <= 0 || i == len(rest)-1 {
		return nil, ErrInvalid
	}
	body, sig := rest[:i], rest[i+1:]
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return nil, ErrInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil, ErrInvalid
	}
	var c Claims
	if err := json.Unmarshal(raw, &c); err != nil || c.V != Version || c.UID == 0 || c.SID == 0 || c.Exp <= 0 {
		return nil, ErrInvalid
	}
	if time.Now().Unix() > c.Exp {
		return nil, ErrExpired
	}
	return &c, nil
}
