package canvasjob

import (
	"errors"
	"testing"
	"time"
)

func testClaims() RunClaims {
	return RunClaims{UserID: 42, ProjectID: "p1", RunID: "r1", TaskID: "t1", EntryID: "cloud:demo"}
}

func TestRunTokenRoundTrip(t *testing.T) {
	secret := []byte("s3cret")
	token, err := IssueRunToken(secret, testClaims(), time.Hour)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	claims, err := ParseRunToken(secret, token)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if claims.UserID != 42 || claims.ProjectID != "p1" || claims.RunID != "r1" || claims.TaskID != "t1" {
		t.Fatalf("claims mismatch: %+v", claims)
	}
	if err := claims.CheckScope("p1", "cloud:demo"); err != nil {
		t.Fatalf("scope should pass: %v", err)
	}
	if !errors.Is(claims.CheckScope("p2", ""), ErrTokenMismatch) {
		t.Fatal("cross-project must be rejected")
	}
	if !errors.Is(claims.CheckScope("p1", "cloud:other"), ErrTokenMismatch) {
		t.Fatal("cross-model must be rejected")
	}
}

func TestRunTokenRejectsTamperedAndExpired(t *testing.T) {
	secret := []byte("s3cret")
	token, err := IssueRunToken(secret, testClaims(), time.Hour)
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	// 篡改载荷（换一个 base64 段）必须验签失败。
	if _, err := ParseRunToken(secret, token[:len(token)-2]+"xx"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("tampered token must be invalid, got %v", err)
	}
	if _, err := ParseRunToken([]byte("other"), token); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("wrong secret must be invalid, got %v", err)
	}

	expired, err := IssueRunToken(secret, testClaims(), -time.Minute)
	if err != nil {
		t.Fatalf("issue expired: %v", err)
	}
	if _, err := ParseRunToken(secret, expired); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("expired token must be rejected, got %v", err)
	}
}

func TestRunTokenRequiresIdentity(t *testing.T) {
	if _, err := IssueRunToken([]byte("k"), RunClaims{ProjectID: "p"}, time.Hour); err == nil {
		t.Fatal("missing uid must fail")
	}
	if _, err := IssueRunToken(nil, testClaims(), time.Hour); !errors.Is(err, ErrSecretMissing) {
		t.Fatalf("empty secret must fail, got %v", err)
	}
}
