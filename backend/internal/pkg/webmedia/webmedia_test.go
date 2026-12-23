package webmedia

import (
	"strings"
	"testing"
	"time"

	"lingdong-api/internal/conf"
)

func withKey(t *testing.T) {
	t.Helper()
	t.Setenv("APP_ENCRYPTION_KEY", "unit-test-secret")
	conf.Load()
}

func TestIssueVerifyRoundTrip(t *testing.T) {
	withKey(t)
	tok, err := Issue(42, 7, time.Minute)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if !strings.HasPrefix(tok, Prefix) {
		t.Fatalf("token prefix: %q", tok)
	}
	uid, sid, err := Verify(tok)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if uid != 42 || sid != 7 {
		t.Fatalf("claims = %d/%d", uid, sid)
	}
}

func TestVerifyRejectsTamperedAndExpired(t *testing.T) {
	withKey(t)
	tok, _ := Issue(1, 2, time.Minute)
	if _, _, err := Verify(tok + "x"); err == nil {
		t.Fatal("tampered ticket should fail")
	}
	expired, err := Issue(1, 2, -time.Second)
	if err != nil {
		t.Fatalf("Issue expired: %v", err)
	}
	if _, _, err := Verify(expired); err != ErrExpired {
		t.Fatalf("want ErrExpired, got %v", err)
	}
	if _, _, err := Verify("other_token"); err == nil {
		t.Fatal("non-prefix ticket should fail")
	}
}
