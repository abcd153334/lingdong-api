package router_test

import (
	"context"
	"net/http"
	"testing"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/router"
	"lingdong-api/internal/service/verify"
)

// TestReauthLockBlocksCorrectPassword 锁定期内即使密码正确也必须 429，
// 防止把「旧密码 oracle」暴露成错误/正确两种响应差异。
func TestReauthLockBlocksCorrectPassword(t *testing.T) {
	r, token := setupUserAPI(t)
	seedAuthConfig(t, "optional")

	for i := 0; i < 5; i++ {
		rec := doAPI(t, r, http.MethodPost, "/api/user/password/change", token, map[string]any{
			"old_password": "wrong-password",
			"new_password": "NewPassw0rd!",
		})
		if rec.Code == http.StatusUnauthorized {
			if code := decodeEnv(t, rec).ErrorCode; code != "invalid_credential" {
				t.Fatalf("第 %d 次错旧密码应为 invalid_credential，实际 %q", i+1, code)
			}
			continue
		}
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("第 %d 次错旧密码应 401 或 429，实际 %d %s", i+1, rec.Code, rec.Body.String())
		}
	}

	rec := doAPI(t, r, http.MethodPost, "/api/user/password/change", token, map[string]any{
		"old_password": testPassword,
		"new_password": "NewPassw0rd!",
	})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("锁定期内正确旧密码也必须 429，实际 %d %s", rec.Code, rec.Body.String())
	}
}

// TestResetWeakPasswordKeepsTicket 弱密码失败后同一 reset_ticket 仍可改强密码。
func TestResetWeakPasswordKeepsTicket(t *testing.T) {
	gdb, r := authTestEnv(t)
	registerUser(t, r, "resetweak")

	var u model.User
	if err := gdb.Where("username = ?", "resetweak").First(&u).Error; err != nil {
		t.Fatalf("读取测试用户失败: %v", err)
	}
	ticket, _, err := verify.IssueTicket(context.Background(), u.ID)
	if err != nil {
		t.Fatalf("签发 reset ticket 失败: %v", err)
	}

	weak := doAPI(t, r, http.MethodPost, "/api/user/password/reset", "", map[string]any{
		"reset_ticket": ticket,
		"new_password": "short",
	})
	if weak.Code != http.StatusBadRequest {
		t.Fatalf("弱密码应 400，实际 %d %s", weak.Code, weak.Body.String())
	}
	if code := decodeEnv(t, weak).ErrorCode; code != "weak_password" {
		t.Fatalf("弱密码错误码应为 weak_password，实际 %q", code)
	}

	strong := doAPI(t, r, http.MethodPost, "/api/user/password/reset", "", map[string]any{
		"reset_ticket": ticket,
		"new_password": "NewPassw0rd!",
	})
	if strong.Code != http.StatusOK {
		t.Fatalf("同一 ticket 用强密码应成功，实际 %d %s", strong.Code, strong.Body.String())
	}
}

// TestRegisterContactCodeRequiresCaptcha 注册发码必须带图形验证码，且拒绝时不写冷却键。
func TestRegisterContactCodeRequiresCaptcha(t *testing.T) {
	authFlowRedis(t)
	setupTestCaptcha(t)
	t.Cleanup(seedAuthConfigDefaults)
	r := router.New()

	clearCool := func() {
		if db.RDB == nil {
			return
		}
		ctx := context.Background()
		keys, err := db.RDB.Keys(ctx, "vc:cool:register:*").Result()
		if err == nil && len(keys) > 0 {
			db.RDB.Del(ctx, keys...)
		}
	}
	clearCool()
	t.Cleanup(clearCool)

	rec := doAPI(t, r, http.MethodPost, "/api/user/register/contact-code", "", map[string]any{
		"channel": "sms",
		"target":  "13800138000",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("无图形验证码发码应 400，实际 %d %s", rec.Code, rec.Body.String())
	}
	if code := decodeEnv(t, rec).ErrorCode; code != "captcha_required" && code != "captcha_invalid" {
		t.Fatalf("应返回 captcha_required/captcha_invalid，实际 %q", code)
	}
	if db.RDB == nil {
		return
	}
	keys, err := db.RDB.Keys(context.Background(), "vc:cool:register:*").Result()
	if err != nil {
		t.Fatalf("读取冷却键失败: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("被验证码拒绝的发码请求不该写冷却键，实际 %v", keys)
	}
}
