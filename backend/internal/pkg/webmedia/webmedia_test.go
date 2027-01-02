package webmedia

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"lingdong-api/internal/conf"
)

func withKey(t *testing.T) {
	t.Helper()
	t.Setenv("APP_ENCRYPTION_KEY", "unit-test-secret")
	conf.Load()
}

// signRaw 用真实密钥对任意载荷签名，用于构造旧格式（含 e）/被篡改的 token。
func signRaw(t *testing.T, payload any) string {
	t.Helper()
	key, err := deriveKey()
	if err != nil {
		t.Fatalf("deriveKey: %v", err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	return Prefix + body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

func TestCapabilityDeterministicPerSession(t *testing.T) {
	withKey(t)
	a, err := Capability(42, 7)
	if err != nil {
		t.Fatalf("Capability: %v", err)
	}
	if !strings.HasPrefix(a, Prefix) {
		t.Fatalf("token prefix: %q", a)
	}
	b, err := Capability(42, 7)
	if err != nil {
		t.Fatalf("Capability again: %v", err)
	}
	if a != b {
		t.Fatalf("同 uid+session 能力必须恒定：%q != %q", a, b)
	}
	otherSession, _ := Capability(42, 8)
	otherUser, _ := Capability(43, 7)
	if otherSession == a || otherUser == a {
		t.Fatal("不同 uid/session 必须得到不同能力")
	}
	uid, sid, err := Verify(a)
	if err != nil || uid != 42 || sid != 7 {
		t.Fatalf("Verify = %d/%d, %v", uid, sid, err)
	}
	// 新格式载荷不含过期字段 e。
	body := strings.TrimPrefix(a, Prefix)
	body = body[:strings.LastIndexByte(body, '.')]
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if strings.Contains(string(raw), `"e"`) {
		t.Fatalf("能力载荷不得包含过期字段: %s", raw)
	}
}

func TestVerifyAcceptsLegacyExpiredClaim(t *testing.T) {
	withKey(t)
	// 旧版 token 带早已过期的 e：新模型只验签并忽略 e（会话有效性由 LookupActive 决定）。
	legacy := signRaw(t, map[string]any{"u": 9, "s": 3, "e": 1})
	uid, sid, err := Verify(legacy)
	if err != nil {
		t.Fatalf("Verify legacy: %v", err)
	}
	if uid != 9 || sid != 3 {
		t.Fatalf("legacy claims = %d/%d", uid, sid)
	}
}

func TestVerifyRejectsTamperedAndMalformed(t *testing.T) {
	withKey(t)
	tok, err := Capability(1, 2)
	if err != nil {
		t.Fatalf("Capability: %v", err)
	}
	if _, _, err := Verify(tok + "x"); err == nil {
		t.Fatal("tampered ticket should fail")
	}
	if _, _, err := Verify("other_token"); err == nil {
		t.Fatal("non-prefix ticket should fail")
	}
	if _, _, err := Verify(Prefix + "x.y"); err == nil {
		t.Fatal("malformed payload should fail")
	}
	zero := signRaw(t, map[string]any{"u": 0, "s": 2})
	if _, _, err := Verify(zero); err == nil {
		t.Fatal("zero uid should fail")
	}
}

func TestCapabilityRequiresKey(t *testing.T) {
	t.Setenv("APP_ENCRYPTION_KEY", "")
	conf.Load()
	if _, err := Capability(1, 2); err != ErrNoKey {
		t.Fatalf("want ErrNoKey, got %v", err)
	}
	if _, _, err := Verify(Prefix + "x.y"); err != ErrNoKey {
		t.Fatalf("Verify want ErrNoKey, got %v", err)
	}
}
