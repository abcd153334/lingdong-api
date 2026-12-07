package db

import (
	"strings"
	"testing"
)

// 管理员初始口令统一为 admin123：所有环境一致，首次登录强制改密。
func TestDefaultBootstrapPassword(t *testing.T) {
	if defaultBootstrapPassword != "admin123" {
		t.Fatalf("出厂口令 = %q，期望 admin123", defaultBootstrapPassword)
	}
	if len(defaultBootstrapPassword) < 8 {
		t.Fatalf("出厂口令 %q 短于 8 位", defaultBootstrapPassword)
	}
	if strings.ContainsAny(defaultBootstrapPassword, " \t") {
		t.Fatalf("出厂口令不应含空白：%q", defaultBootstrapPassword)
	}
}
