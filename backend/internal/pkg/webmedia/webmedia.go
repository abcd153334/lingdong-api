// Package webmedia 是独立 Web 应用 DOM 媒体 URL 的短时效访问票据。
//
// 与 pkg/mediaurl 严格隔离：mediaurl 是上游直链/产物能力 URL（24h、无 ACL），
// 本包只签发「用户 + 会话 + 短过期」的媒体访问参数（mt），媒体 handler 仍需按
// 资源做 ACL 校验；用于 <img>/<video>/<audio> 无法携带 Authorization 的场景。
package webmedia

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
	Prefix     = "ldm_"
	DefaultTTL = 10 * time.Minute
	hkdfInfo   = "lingdong/web-media/v1"
)

var (
	ErrInvalid = errors.New("webmedia: invalid ticket")
	ErrExpired = errors.New("webmedia: ticket expired")
	ErrNoKey   = errors.New("webmedia: APP_ENCRYPTION_KEY not configured")
)

type claims struct {
	UID uint64 `json:"u"`
	SID uint64 `json:"s"`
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

// Issue 签发短时效媒体票据（绑定 uid + API 会话）。
func Issue(uid, sessionID uint64, ttl time.Duration) (string, error) {
	key, err := deriveKey()
	if err != nil {
		return "", err
	}
	if ttl == 0 {
		ttl = DefaultTTL
	}
	payload, err := json.Marshal(claims{UID: uid, SID: sessionID, Exp: time.Now().Add(ttl).Unix()})
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
	return Prefix + body + "." + sig, nil
}

// Verify 校验签名与过期，返回 uid/sessionID。
func Verify(token string) (uint64, uint64, error) {
	token = strings.TrimSpace(token)
	if !strings.HasPrefix(token, Prefix) {
		return 0, 0, ErrInvalid
	}
	key, err := deriveKey()
	if err != nil {
		return 0, 0, err
	}
	rest := strings.TrimPrefix(token, Prefix)
	i := strings.LastIndexByte(rest, '.')
	if i <= 0 || i == len(rest)-1 {
		return 0, 0, ErrInvalid
	}
	body, sig := rest[:i], rest[i+1:]
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return 0, 0, ErrInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return 0, 0, ErrInvalid
	}
	var c claims
	if err := json.Unmarshal(raw, &c); err != nil || c.UID == 0 || c.SID == 0 {
		return 0, 0, ErrInvalid
	}
	if time.Now().Unix() > c.Exp {
		return 0, 0, ErrExpired
	}
	return c.UID, c.SID, nil
}
