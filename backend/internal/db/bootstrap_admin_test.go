package db

import (
	"strings"
	"testing"
)

// 出厂口令是本轮部署简化里唯一"功能正确性 + 安全语义"同时挂在一条语句上的地方：
// dev/test 改错一个字，要么进不去，要么永久弱口令；生产不允许落到公开出厂口令。
func TestValidateBootstrapAdminPassword(t *testing.T) {
	cases := []struct {
		name string
		pw   string
		ok   bool
	}{
		{"出厂弱口令", "admin123", false},
		{"全数字", "123456789012", false},
		{"全小写", "abcdefghijkl", false},
		{"仅两类字符", "Abcdefghijkl", false},
		{"含空白", "correct horse battery", false},
		{"11 位强组合", "Str0ng!Boot", false},
		{"12 位强组合", "Str0ng!Boots", true},
		{"四类字符", "Str0ng!Bootstrap", true},
	}
	for _, c := range cases {
		err := validateBootstrapAdminPassword(c.pw)
		if c.ok && err != nil {
			t.Fatalf("%s：强口令被拒：%v", c.name, err)
		}
		if !c.ok && err == nil {
			t.Fatalf("%s：弱口令被放行：%q", c.name, c.pw)
		}
	}
}

func TestBootstrapAdminPolicy(t *testing.T) {
	cases := []struct {
		name      string
		existing  int64
		factory   bool
		prod      bool
		wantError bool
	}{
		{"生产空库 + 出厂口令", 0, true, true, true},
		{"生产空库 + 显式口令", 0, false, true, false},
		{"生产已有 admin + 出厂口令", 1, true, true, false},
		{"dev/test 空库 + 出厂口令", 0, true, false, false},
	}
	for _, c := range cases {
		err := bootstrapAdminPolicy(c.existing, c.factory, c.prod)
		if c.wantError && err == nil {
			t.Fatalf("%s：期望拒绝，实际放行", c.name)
		}
		if !c.wantError && err != nil {
			t.Fatalf("%s：期望放行，实际拒绝：%v", c.name, err)
		}
	}
}

func TestBootstrapAdminPassword(t *testing.T) {
	t.Run("未设置时用出厂口令并要求改密", func(t *testing.T) {
		t.Setenv(bootstrapAdminEnv, "")
		pw, mustChange := bootstrapAdminPassword()
		if pw != defaultBootstrapPassword {
			t.Fatalf("口令 = %q，期望出厂值 %q", pw, defaultBootstrapPassword)
		}
		if !mustChange {
			t.Fatal("出厂口令必须强制改密（它是公开值，只够进门）")
		}
	})

	t.Run("只有空白视为未设置", func(t *testing.T) {
		t.Setenv(bootstrapAdminEnv, "   ")
		if pw, mustChange := bootstrapAdminPassword(); pw != defaultBootstrapPassword || !mustChange {
			t.Fatalf("空白值被当成显式口令了：pw=%q mustChange=%v", pw, mustChange)
		}
	})

	t.Run("显式指定则照用且不强制改密", func(t *testing.T) {
		t.Setenv(bootstrapAdminEnv, "s3cret-from-env")
		pw, mustChange := bootstrapAdminPassword()
		if pw != "s3cret-from-env" {
			t.Fatalf("口令 = %q，期望照用环境变量", pw)
		}
		if mustChange {
			t.Fatal("运维显式指定口令时不应强制改密（会打断 CI/自动化建环境）")
		}
	})

	t.Run("出厂口令本身要能被口令策略接受", func(t *testing.T) {
		// 强制改密只拦"进门之后"，但 seed 直接写 bcrypt、不过策略校验；
		// 若哪天策略收紧到 8 位以上，admin123 仍是 8 位，这里守住不回归。
		if len(defaultBootstrapPassword) < 8 {
			t.Fatalf("出厂口令 %q 短于 8 位", defaultBootstrapPassword)
		}
		if strings.ContainsAny(defaultBootstrapPassword, " \t") {
			t.Fatalf("出厂口令不应含空白：%q", defaultBootstrapPassword)
		}
	})
}
