package session

import (
	"testing"
	"time"

	"lingdong-api/internal/model"
)

func TestRemainingTTLAndIdleExpiresAt(t *testing.T) {
	now := time.Now()
	row := &model.UserSession{
		ID:         1,
		LastSeenAt: now,
		ExpiresAt:  now.Add(10 * time.Minute),
	}
	if got := RemainingTTL(row); got <= 0 || got > 600 {
		t.Fatalf("RemainingTTL 应返回 0..600 秒，实际 %d", got)
	}
	if got := IdleExpiresAt(row); !got.After(now) {
		t.Fatalf("IdleExpiresAt 应在未来，实际 %v", got)
	}
	expired := &model.UserSession{ExpiresAt: now.Add(-time.Second)}
	if got := RemainingTTL(expired); got != 0 {
		t.Fatalf("已过期 RemainingTTL 应为 0，实际 %d", got)
	}
}
