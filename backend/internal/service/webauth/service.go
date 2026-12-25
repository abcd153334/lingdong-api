// Package webauth 实现独立 Web 应用的 lda_ 会话引用令牌鉴权。
//
// 不存独立访问令牌表：lda_ 是 HMAC 签名的会话引用，每次鉴权回查 user_sessions，
// 因此撤销/改密/空闲/绝对过期都由会话表唯一裁决。
// 登录/注册/MFA/找回密码全部走应用内 AuthModal 与开放接口 `/api/user/*`，
// 本包不再包含 OAuth 授权码或跳转端点。
package webauth

import (
	"context"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/webtoken"
	"lingdong-api/internal/service/session"
)

func IsToken(s string) bool { return webtoken.IsToken(s) }

// Authenticate 校验 lda_ 并回溯底层会话是否仍活跃。
func Authenticate(ctx context.Context, gdb *gorm.DB, token string) (*model.UserSession, uint64, error) {
	claims, err := webtoken.Parse(token)
	if err != nil {
		return nil, 0, errs.SessionExpired
	}
	sess, err := session.New(gdb).LookupActive(ctx, claims.SID)
	if err != nil || sess.UID != claims.UID {
		return nil, 0, errs.SessionExpired
	}
	return sess, claims.UID, nil
}

// IssueToken 为已校验的会话签发 lda_，有效期跟随会话 expires_at。
func IssueToken(uid, sessionID uint64, expiresAt time.Time) (string, error) {
	return webtoken.Issue(uid, sessionID, expiresAt)
}
