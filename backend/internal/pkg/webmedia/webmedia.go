// Package webmedia 是独立 Web 应用 DOM 媒体 URL 的会话级访问能力。
//
// 与 pkg/mediaurl 严格隔离：mediaurl 是上游直链/产物能力 URL（24h、无 ACL）；
// 本包只派生「用户 + 会话」的媒体访问参数（mt），媒体 handler 仍需按资源做 ACL 校验。
//
// 设计要点：跨域 Bearer 架构下 <img>/<video>/<audio> 与 Worker fetch 无法携带
// Authorization，因此把媒体能力放进 URL；能力按 (uid, session_id) 确定性派生，
// 无过期时间、无服务端存储、不轮换 —— 会话撤销/登出/改密/过期由 session.LookupActive
// 裁决（见 middleware.attachMediaTicket），URL 在会话内保持稳定，可安全用于缓存/租约/Range。
package webmedia

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"golang.org/x/crypto/hkdf"

	"lingdong-api/internal/conf"
)

const (
	Prefix   = "ldm_"
	hkdfInfo = "lingdong/web-media/v1"
)

var (
	ErrInvalid = errors.New("webmedia: invalid ticket")
	ErrNoKey   = errors.New("webmedia: APP_ENCRYPTION_KEY not configured")
)

// claims 为媒体能力载荷；Exp 仅用于兼容旧版带过期字段的 token（验签时忽略，不参与有效性判断）。
type claims struct {
	UID uint64 `json:"u"`
	SID uint64 `json:"s"`
	Exp int64  `json:"e,omitempty"`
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

// Capability 派生会话级媒体能力（绑定 uid + API 会话）。
// 同一 (uid, sessionID) 在密钥不变时恒返回相同值；有效期完全由会话表裁决。
func Capability(uid, sessionID uint64) (string, error) {
	key, err := deriveKey()
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims{UID: uid, SID: sessionID})
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
	return Prefix + body + "." + sig, nil
}

// Verify 校验签名与载荷，返回 uid/sessionID。
// 不校验过期时间：旧版带 e 字段的 token 验签通过即接受（会话是否有效由 LookupActive 判定）。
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
	return c.UID, c.SID, nil
}
