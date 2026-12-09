package upgrader

import (
	"strings"
	"testing"
)

// TestUpdaterDSNCandidates 守住配置漂移自愈的取数口径：
//   - 内置库必须用宿主回环 + PG_HOST_PORT，忽略可能是容器地址的 DATABASE_URL；
//   - 外置库必须用 .env 的 DATABASE_URL；
//   - 现有配置排在第一位，且去重。
func TestUpdaterDSNCandidates(t *testing.T) {
	t.Run("内置库", func(t *testing.T) {
		got := updaterDSNCandidatesFromKV("postgres://old:old@127.0.0.1:55432/old?sslmode=disable", map[string]string{
			"DEPENDENCY_MODE":   "builtin",
			"DATABASE_URL":      "postgres://x:y@postgres:5432/lingdong?sslmode=disable",
			"POSTGRES_USER":     "lingdong",
			"POSTGRES_PASSWORD": "secret",
			"POSTGRES_DB":       "lingdong",
			"PG_HOST_PORT":      "55432",
		})
		if len(got) != 2 {
			t.Fatalf("应保留现有配置并追加派生 DSN，实际 %+v", got)
		}
		want := "postgres://lingdong:secret@127.0.0.1:55432/lingdong?sslmode=disable"
		if got[1] != want {
			t.Fatalf("内置库派生 DSN 不符：%s", got[1])
		}
		for _, dsn := range got {
			if dsn == "postgres://x:y@postgres:5432/lingdong?sslmode=disable" {
				t.Fatal("内置库不能使用容器地址 DATABASE_URL")
			}
		}
	})

	t.Run("外置库", func(t *testing.T) {
		got := updaterDSNCandidatesFromKV("", map[string]string{
			"DEPENDENCY_MODE": "external",
			"DATABASE_URL":    "postgres://u:p@db.example.com:5432/ld?sslmode=disable",
		})
		if len(got) != 1 || got[0] != "postgres://u:p@db.example.com:5432/ld?sslmode=disable" {
			t.Fatalf("外置库候选不符: %+v", got)
		}
	})

	t.Run("旧配置自动识别外置库", func(t *testing.T) {
		got := updaterDSNCandidatesFromKV("", map[string]string{
			"DATABASE_URL": "postgres://u:p@db.example.com:5432/ld?sslmode=disable",
		})
		if len(got) != 1 {
			t.Fatalf("有 DATABASE_URL 且无 POSTGRES_PASSWORD 应按外置库: %+v", got)
		}
	})

	t.Run("空配置", func(t *testing.T) {
		if got := updaterDSNCandidatesFromKV("", map[string]string{}); len(got) != 0 {
			t.Fatalf("空配置不应产出候选: %+v", got)
		}
	})
}

// TestMaskDSN 确保日志里不出现口令。
func TestMaskDSN(t *testing.T) {
	got := maskDSN("postgres://user:secret@127.0.0.1:55432/lingdong?sslmode=disable")
	if got != "postgres@127.0.0.1:55432/lingdong" {
		t.Fatalf("脱敏结果不符: %s", got)
	}
	if got == "" || strings.Contains(got, "secret") {
		t.Fatalf("脱敏后仍含口令: %s", got)
	}
}
