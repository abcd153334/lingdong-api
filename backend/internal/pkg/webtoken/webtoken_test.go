package webtoken

import (
	"strings"
	"testing"
	"time"

	"lingdong-api/internal/conf"
)

func withTestKey(t *testing.T, key string) {
	t.Helper()
	t.Setenv("APP_ENV", "dev")
	t.Setenv("APP_ENCRYPTION_KEY", key)
	conf.Load()
	t.Cleanup(func() {
		conf.Load()
	})
}

func TestIssueAndParse(t *testing.T) {
	withTestKey(t, strings.Repeat("k", 64))
	tok, err := Issue(7, 9, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	if !IsToken(tok) {
		t.Fatalf("令牌形态错误: %q", tok)
	}
	claims, err := Parse(tok)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if claims.UID != 7 || claims.SID != 9 || claims.V != Version {
		t.Fatalf("claims 不匹配: %+v", claims)
	}
}

func TestParseRejectsTamperExpiryAndWrongKey(t *testing.T) {
	withTestKey(t, strings.Repeat("k", 64))
	tok, err := Issue(1, 2, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	tampered := tok[:len(tok)-1] + "x"
	if _, err := Parse(tampered); err == nil {
		t.Fatal("篡改签名必须失败")
	}

	expired, err := Issue(1, 2, time.Now().Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(expired); err != ErrExpired {
		t.Fatalf("过期令牌应返回 ErrExpired，实际 %v", err)
	}

	withTestKey(t, strings.Repeat("z", 64))
	if _, err := Parse(tok); err == nil {
		t.Fatal("更换密钥后旧令牌必须失效")
	}
}

func TestIssueRejectsInvalidClaims(t *testing.T) {
	withTestKey(t, strings.Repeat("k", 64))
	if _, err := Issue(0, 1, time.Now().Add(time.Hour)); err == nil {
		t.Fatal("uid=0 必须拒绝")
	}
	if _, err := Issue(1, 0, time.Now().Add(time.Hour)); err == nil {
		t.Fatal("session=0 必须拒绝")
	}
}
