package releaseupdate

import (
	"strings"
	"testing"
)

func TestRedactSecrets(t *testing.T) {
	in := "DATABASE_URL=postgres://lingdong:s3cret@127.0.0.1:55432/lingdong\n" +
		"POSTGRES_PASSWORD=pgsecret\n" +
		"DB_PASSWORD=dbsecret\n" +
		"REDIS_PASSWORD=abc123\n" +
		"normal=value"
	got := RedactSecrets(in)
	for _, secret := range []string{"s3cret", "pgsecret", "dbsecret", "abc123"} {
		if strings.Contains(got, secret) {
			t.Fatalf("口令未脱敏：%q 仍出现在 %q", secret, got)
		}
	}
	if !strings.Contains(got, "normal=value") {
		t.Fatalf("非敏感字段不应被改动：%q", got)
	}
}

func TestClipDetail(t *testing.T) {
	if got := ClipDetail("abc", 0); got != "" {
		t.Fatalf("max=0 应返回空串，实际 %q", got)
	}
	if got := ClipDetail("abc", 5); got != "abc" {
		t.Fatalf("未超限不应截断，实际 %q", got)
	}
	got := ClipDetail(strings.Repeat("中", 10), 3)
	if !strings.HasPrefix(got, "中中中") || !strings.Contains(got, "已截断") {
		t.Fatalf("超限应按 rune 截断并标注，实际 %q", got)
	}
}
