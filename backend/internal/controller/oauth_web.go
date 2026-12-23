package controller

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/authcookie"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/originallow"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/siteurl"
	"lingdong-api/internal/pkg/webmedia"
	"lingdong-api/internal/service/session"
	"lingdong-api/internal/service/webauth"
)

// 独立 Web 应用 OAuth 2.0 Authorization Code + PKCE 授权端点。
// 浏览器顶层跳转完成登录（API 域第一方会话），再用 code+verifier 换内存访问令牌；
// 业务 API 不走第三方 Cookie。

func oauthRequestOrigin(c *gin.Context) string {
	return strings.ToLower(siteurl.FromRequest(c))
}

func oauthRedirectAllowed(c *gin.Context, redirectURI string) bool {
	u, err := url.Parse(redirectURI)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	reqOrigin := oauthRequestOrigin(c)
	if origin == reqOrigin {
		return u.Path == "/" || u.Path == "/canvas/"
	}
	if !originallow.Allowed(conf.EnvConfig().AllowedOrigins, origin) {
		return false
	}
	// 跨站回调只允许部署在 origin 根路径；生产必须 https。
	if u.Path != "/" {
		return false
	}
	if !strings.HasPrefix(origin, "https://") {
		switch strings.ToLower(strings.TrimSpace(conf.EnvConfig().AppEnv)) {
		case "", "dev", "test":
		default:
			return false
		}
	}
	return true
}

// OAuthAuthorize GET /api/oauth/authorize
func OAuthAuthorize(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	q := c.Request.URL.Query()
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")
	state := q.Get("state")
	challenge := q.Get("code_challenge")
	method := q.Get("code_challenge_method")
	if q.Get("response_type") != "code" || clientID != webauth.ClientID || len(state) == 0 || len(state) > 256 ||
		len(challenge) < 43 || len(challenge) > 128 || method != "S256" {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if !oauthRedirectAllowed(c, redirectURI) {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	sess, err := session.New(db.DB).Authenticate(c.Request.Context(), authcookie.Ticket(c))
	if err != nil {
		// 顶层跳转门户登录页；Login.tsx 只接受站内相对 redirect。
		target := "/login?redirect=" + url.QueryEscape(c.Request.URL.RequestURI())
		c.Redirect(http.StatusFound, target)
		return
	}
	var u model.User
	if err := db.DB.WithContext(c.Request.Context()).Omit("avatar").First(&u, sess.UID).Error; err != nil {
		c.Redirect(http.StatusFound, "/login?redirect="+url.QueryEscape(c.Request.URL.RequestURI()))
		return
	}
	if u.Status == 2 {
		redirectOAuthError(c, redirectURI, state, "user_disabled")
		return
	}
	if int(u.Role) != 0 && !conf.PortalEnabled() {
		redirectOAuthError(c, redirectURI, state, "portal_disabled")
		return
	}
	if u.MustChangePassword {
		redirectOAuthError(c, redirectURI, state, "password_change_required")
		return
	}
	code, err := webauth.IssueCode(c.Request.Context(), db.DB, u.ID, sess.ID, redirectURI, challenge)
	if err != nil {
		response.FailDef(c, errs.AuthUnavailable)
		return
	}
	u2, _ := url.Parse(redirectURI)
	vals := u2.Query()
	vals.Set("code", code)
	vals.Set("state", state)
	u2.RawQuery = vals.Encode()
	c.Redirect(http.StatusFound, u2.String())
}

func redirectOAuthError(c *gin.Context, redirectURI, state, code string) {
	u, err := url.Parse(redirectURI)
	if err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	vals := u.Query()
	vals.Set("error", code)
	if state != "" {
		vals.Set("state", state)
	}
	u.RawQuery = vals.Encode()
	c.Redirect(http.StatusFound, u.String())
}

type oauthTokenReq struct {
	GrantType    string `json:"grant_type" form:"grant_type"`
	Code         string `json:"code" form:"code"`
	RedirectURI  string `json:"redirect_uri" form:"redirect_uri"`
	ClientID     string `json:"client_id" form:"client_id"`
	CodeVerifier string `json:"code_verifier" form:"code_verifier"`
}

// OAuthToken POST /api/oauth/token
func OAuthToken(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var req oauthTokenReq
	if err := c.ShouldBind(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if req.GrantType != "authorization_code" || req.ClientID != webauth.ClientID {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	token, tok, err := webauth.ExchangeCode(c.Request.Context(), db.DB, req.Code, req.CodeVerifier, req.RedirectURI)
	if err != nil {
		if def, ok := errs.AsDef(err); ok {
			response.FailDef(c, def)
		} else {
			response.FailDef(c, errs.Internal)
		}
		return
	}
	mediaTicket, _ := webmedia.Issue(tok.UID, tok.SessionID, webmedia.DefaultTTL)
	expiresIn := int(time.Until(tok.ExpiresAt).Seconds())
	if expiresIn < 0 {
		expiresIn = 0
	}
	response.OK(c, gin.H{
		"access_token":            token,
		"token_type":              "Bearer",
		"expires_in":              expiresIn,
		"media_ticket":            mediaTicket,
		"media_ticket_expires_in": int(webmedia.DefaultTTL.Seconds()),
	})
}

// OAuthMediaTicket POST /api/oauth/media-ticket（WebTokenAuth）
func OAuthMediaTicket(c *gin.Context) {
	uid := c.GetUint64("user_id")
	sid := middleware.SessionID(c)
	ticket, err := webmedia.Issue(uid, sid, webmedia.DefaultTTL)
	if err != nil {
		response.FailDef(c, errs.AuthUnavailable)
		return
	}
	c.Header("Cache-Control", "no-store")
	response.OK(c, gin.H{"media_ticket": ticket, "expires_in": int(webmedia.DefaultTTL.Seconds())})
}

// OAuthLogout POST /api/oauth/logout（WebTokenAuth）：撤销令牌与底层会话，Web 登出不再静默自动登录。
func OAuthLogout(c *gin.Context) {
	token := middleware.BearerToken(c)
	ctx := c.Request.Context()
	sid := middleware.SessionID(c)
	_ = webauth.RevokeByToken(ctx, db.DB, token)
	if sid != 0 {
		_ = webauth.RevokeBySession(ctx, db.DB, sid)
		_ = session.New(db.DB).Revoke(ctx, sid, model.SessionRevokeLogout)
	}
	authcookie.Clear(c)
	c.Header("Cache-Control", "no-store")
	response.OK(c, nil)
}
