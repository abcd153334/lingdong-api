package policy

import "testing"

func TestParseAndRoleAllowed(t *testing.T) {
	p, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.PayerMode != PayerModeMember {
		t.Fatalf("空策略默认付费方式应为 member，实际 %q", p.PayerMode)
	}
	if !p.RoleAllowed("admin") || !p.RoleAllowed("editor") || !p.RoleAllowed("owner") || p.RoleAllowed("viewer") {
		t.Fatal("空策略默认规则不符")
	}
	p, err = Parse([]byte(`{"allowedRoles":["editor"],"dailyCount":2,"monthlyAmountMicro":1000,"projectTotalAmountMicro":5000}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.RoleAllowed("admin") || !p.RoleAllowed("editor") || !p.RoleAllowed("owner") {
		t.Fatal("指定角色过滤不符")
	}
	for _, bad := range []string{`{"allowedRoles":["viewer"]}`, `{"allowedRoles":["owner"]}`, `{"dailyCount":-1}`, `{"monthlyAmountMicro":-1}`, `{"projectTotalAmountMicro":-1}`, `{"payerMode":"other"}`, `{bad`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Fatalf("非法策略应拒绝: %s", bad)
		}
	}
}

func TestAuthorizePayerModes(t *testing.T) {
	pol, err := Parse([]byte(`{"allowedRoles":["editor"],"payerMode":"owner"}`))
	if err != nil {
		t.Fatal(err)
	}
	// owner 恒允许且付费人为 owner。
	dec, err := Authorize("owner", false, pol, 10, 10)
	if err != nil || dec.PayerUserID != 10 {
		t.Fatalf("owner 授权不符: %+v err=%v", dec, err)
	}
	// 成员：开关关闭拒绝。
	if _, err := Authorize("editor", false, pol, 20, 10); err == nil {
		t.Fatal("成员生成关闭时应拒绝")
	}
	// owner 付费模式：扣 owner。
	dec, err = Authorize("editor", true, pol, 20, 10)
	if err != nil || dec.PayerUserID != 10 {
		t.Fatalf("owner 付费模式不符: %+v err=%v", dec, err)
	}
	// 成员自付模式：扣操作成员。
	pol.PayerMode = PayerModeMember
	dec, err = Authorize("editor", true, pol, 20, 10)
	if err != nil || dec.PayerUserID != 20 {
		t.Fatalf("成员自付模式不符: %+v err=%v", dec, err)
	}
	// 未授权角色（admin 不在 allowedRoles）拒绝；viewer 拒绝。
	if _, err := Authorize("admin", true, pol, 20, 10); err == nil {
		t.Fatal("未授权角色应拒绝")
	}
	if _, err := Authorize("viewer", true, pol, 20, 10); err == nil {
		t.Fatal("viewer 应拒绝")
	}
}
