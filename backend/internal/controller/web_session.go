package controller

import (
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/authcookie"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/session"
	"lingdong-api/internal/service/webauth"
)

// WebSession POST /api/session/bridge：同源 Web 用 HttpOnly Cookie + CSRF 换 lda_。
//
// 仅服务同源部署：跨域 Web 登录直接由 `/api/user/login` 的 web 模式下发 lda_，
// 不存在任何授权页/顶层跳转端点。
func WebSession(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ticket := authcookie.Ticket(c)
	if strings.TrimSpace(ticket) == "" {
		response.FailDef(c, errs.SessionExpired)
		return
	}
	sess, u, reason := webSessionCookie(c, ticket)
	if reason != "" {
		response.FailDef(c, webSessionReasonError(reason))
		return
	}
	// 强制改密账号也必须允许桥接：前端需要 lda_ 拉 /self 并进入改密面板；
	// 其它业务接口仍由 mustChangeGate 精确白名单拦截。
	ctx := c.Request.Context()
	session.New(db.DB).Touch(ctx, sess)
	remaining := session.RemainingTTL(sess)
	if remaining <= 0 {
		authcookie.Clear(c)
		response.FailDef(c, errs.SessionExpired)
		return
	}
	csrf := authcookie.CSRF(c)
	if csrf == "" {
		response.FailDef(c, errs.SessionExpired)
		return
	}
	authcookie.SetSession(c, ticket, csrf, remaining)
	issueWebTokenResponse(c, u.ID, sess)
}

// webSessionCookie 校验同源 Cookie 会话与用户状态。
// reason 为空表示成功；否则为 user_disabled/portal_disabled/no_session。
func webSessionCookie(c *gin.Context, ticket string) (*model.UserSession, *model.User, string) {
	if strings.TrimSpace(ticket) == "" {
		return nil, nil, "no_session"
	}
	ctx := c.Request.Context()
	sess, err := session.New(db.DB).Authenticate(ctx, ticket)
	if err != nil {
		authcookie.Clear(c)
		return nil, nil, "no_session"
	}
	var u model.User
	if err := db.DB.WithContext(ctx).Omit("avatar").First(&u, sess.UID).Error; err != nil {
		authcookie.Clear(c)
		return nil, nil, "no_session"
	}
	if u.Status == 2 {
		authcookie.Clear(c)
		return nil, nil, "user_disabled"
	}
	if int(u.Role) != 0 && !conf.PortalEnabled() {
		authcookie.Clear(c)
		return nil, nil, "portal_disabled"
	}
	return sess, &u, ""
}

func webSessionReasonError(reason string) errs.Def {
	switch reason {
	case "user_disabled":
		return errs.UserDisabled
	case "portal_disabled":
		return errs.PortalDisabled
	default:
		return errs.SessionExpired
	}
}

func issueWebTokenResponse(c *gin.Context, uid uint64, sess *model.UserSession) {
	token, err := webauth.IssueToken(uid, sess.ID, sess.ExpiresAt)
	if err != nil {
		response.FailDef(c, errs.AuthUnavailable)
		return
	}
	remaining := session.RemainingTTL(sess)
	if remaining <= 0 {
		response.FailDef(c, errs.SessionExpired)
		return
	}
	c.Set("session_expires_at", sess.ExpiresAt)
	c.Set("session_idle_expires_at", session.IdleExpiresAt(sess))
	payload := gin.H{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   remaining,
	}
	appendSessionExpiry(c, payload)
	response.OK(c, payload)
}

// WebSessionLogout POST /api/session/bridge/logout：同源 Web 退出（Cookie + SameOriginCSRF）。
func WebSessionLogout(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ticket := authcookie.Ticket(c)
	if ticket != "" {
		if sess, err := session.New(db.DB).Authenticate(c.Request.Context(), ticket); err == nil {
			_ = session.New(db.DB).Revoke(c.Request.Context(), sess.ID, model.SessionRevokeLogout)
		}
	}
	authcookie.Clear(c)
	response.OK(c, nil)
}
