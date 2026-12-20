package canvasapi

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
)

func TestIdentifierNormalizationAndMasking(t *testing.T) {
	if got := normalizeEmail("  Alice@Example.COM "); got != "alice@example.com" {
		t.Fatalf("邮箱归一错误: %q", got)
	}
	if got := normalizePhone("+86 138-0013-8000"); got != "8613800138000" {
		t.Fatalf("手机归一错误: %q", got)
	}
	if got := maskEmail("alice@example.com"); got != "a***@example.com" {
		t.Fatalf("邮箱脱敏错误: %q", got)
	}
	if got := maskPhone("+8613800138000"); got != "861****8000" {
		t.Fatalf("手机脱敏错误: %q", got)
	}
	if got := maskPhone("12345"); got != "12***45" {
		t.Fatalf("短手机脱敏错误: %q", got)
	}
}

func TestInviteTokenGenerationAndHash(t *testing.T) {
	token, hash, prefix, err := generateInviteToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(token) < 40 || len(prefix) != 8 || len(hash) != 32 {
		t.Fatalf("令牌参数不符: tokenLen=%d prefix=%q hashLen=%d", len(token), prefix, len(hash))
	}
	if string(hash) != string(hashInviteToken(token)) {
		t.Fatal("哈希不一致")
	}
	token2, _, _, _ := generateInviteToken()
	if token == token2 {
		t.Fatal("令牌必须随机")
	}
}

func TestValidateLinkInvitationErrors(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Minute)
	future := now.Add(time.Hour)
	revoked := now.Add(-time.Second)
	max1 := 1

	base := model.ProjectInvitation{Kind: model.InvitationKindLink, TokenHash: []byte{1}, Role: model.ProjectRoleEditor}
	if err := validateLinkInvitation(&base, now); err != nil {
		t.Fatalf("有效邀请不应失败: %v", err)
	}
	inv := base
	inv.RevokedAt = &revoked
	if !errors.Is(validateLinkInvitation(&inv, now), errs.CanvasInvitationRevoked) {
		t.Fatal("撤销应返回 revoked")
	}
	inv = base
	inv.ExpiresAt = &past
	if !errors.Is(validateLinkInvitation(&inv, now), errs.CanvasInvitationExpired) {
		t.Fatal("过期应返回 expired")
	}
	inv = base
	inv.ExpiresAt = &future
	inv.MaxUses = &max1
	inv.UsedCount = 1
	if !errors.Is(validateLinkInvitation(&inv, now), errs.CanvasInvitationExhausted) {
		t.Fatal("用尽应返回 exhausted")
	}
	inv = base
	inv.Kind = model.InvitationKindDirect
	if !errors.Is(validateLinkInvitation(&inv, now), errs.CanvasInvitationInvalid) {
		t.Fatal("直接邀请不能走链接校验")
	}
}

func TestMemberGenerationPolicyValidation(t *testing.T) {
	okPolicy := `{"allowedRoles":["admin","editor"],"dailyAmountMicro":100,"dailyCount":2}`
	p, err := ParseMemberGenerationPolicy([]byte(okPolicy))
	if err != nil || len(p.AllowedRoles) != 2 || p.DailyAmountMicro != 100 || p.PayerMode != "member" {
		t.Fatalf("合法策略解析失败: %+v %v", p, err)
	}
	for _, bad := range []string{
		`{"allowedRoles":["owner"]}`,
		`{"allowedRoles":["viewer"]}`,
		`{"dailyAmountMicro":-1}`,
		`{"monthlyCount":-2}`,
		`{"allowedRoles":`,
	} {
		if _, err := ParseMemberGenerationPolicy([]byte(bad)); err == nil {
			t.Fatalf("非法策略应拒绝: %s", bad)
		}
	}
}

func TestHasPermUsesACLMatrix(t *testing.T) {
	if !acl.CanEdit("editor") || acl.CanEdit("viewer") {
		t.Fatal("编辑权限矩阵错误")
	}
	if acl.CanManageMembers("editor") || !acl.CanManageMembers("admin") {
		t.Fatal("成员管理权限矩阵错误")
	}
	if !acl.CanManageMember("admin", "viewer") || acl.CanManageMember("admin", "admin") {
		t.Fatal("管理员成员管理边界错误")
	}
	raw, _ := model.NewJSON(map[string]any{"k": "v"})
	if json.Valid(raw) == false {
		t.Fatal("JSON 序列化异常")
	}
}
