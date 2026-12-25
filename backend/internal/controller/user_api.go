package controller

// 本文件是**对外开放用户 API**（`/api/user/*`）的控制器。
//
// 它与 `/api/portal/*` 的关系，一句话：**同一套 service，不同的凭证面**。
//   - `/api/portal/*`：浏览器，凭证是 HttpOnly Cookie，整组挂 CSRF 双提交；
//   - `/api/user/*`  ：脚本/第三方服务，凭证是 `Authorization: Bearer`，不读 Cookie。
//
// 因此这里刻意**没有一行是"另一套业务逻辑"**：注册走 auth.Register、登录走
// auth.Login、改密走 auth.ChangePassword、设备走 session.Service。这里只负责
// 「把凭证换成响应体的 token、把错误换成统一错误体」。
//
// 为什么不在门户 handler 里加一个 `if 是 API 请求 { 回 token } else { 发 Cookie }`：
// 那种写法会让「发不发 Cookie」变成一个运行期分支，而 CSRF 是**路由组的静态属性**。
// 分支一旦写反，浏览器拿到的 Cookie 就出现在一个没有 CSRF 校验的组里。

import (
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/authcookie"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/keyscope"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/auth"
	"lingdong-api/internal/service/authevent"
	"lingdong-api/internal/service/session"
	"lingdong-api/internal/service/webauth"
)

// UserRegister 处理 POST /api/user/register。
//
// 语义与 `/api/portal/auth/register` 完全一致（同一 service），区别只有两点：
// 验证码 id 可以从请求体传（无 Cookie 罐），且**响应里没有任何 Cookie**。
func UserRegister(c *gin.Context) {
	var req registerReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	u, err := auth.New(db.DB).Register(c.Request.Context(), auth.RegisterInput{
		Username:        req.Username,
		Channel:         req.Channel,
		Target:          req.Target,
		Code:            req.Code,
		Password:        req.Password,
		ConfirmPassword: req.ConfirmPassword,
		AffCode:         req.AffCode,
		Agreed:          req.Agreed,
		CaptchaID:       req.CaptchaID,
		CaptchaAnswer:   req.CaptchaAnswer,
		IP:              c.ClientIP(),
	})
	if err != nil {
		respondErr(c, err)
		return
	}
	bindAffiliate(c.Request.Context(), u.ID, req.AffCode)
	response.OK(c, gin.H{"id": u.ID, "username": u.Username})
}

// UserLogin 处理 POST /api/user/login：**只在响应体里回 token，不发 Cookie**。
//
// 响应形态按 `X-LD-Auth-Mode` 分流，避免浏览器/桌面互相污染：
//   - `cookie`（仅精确同源）：写 HttpOnly Cookie + CSRF，供同源 Web 通过
//     `/api/session/bridge` 桥接内存 lda_；
//   - `web`（独立 Web 应用）：直接返回 lda_ 会话引用令牌，由 Web 按部署关系
//     保存（同源走 Cookie 桥、跨域存 IndexedDB），不写任何 Cookie；
//   - 无头（桌面/CLI/第三方）：保持原 lds_ 会话票响应。
//
// 门户登录页仍必须走 `/api/portal/auth/login`；本接口不提供任何顶层跳转或授权页。
//
// 会话固定防护仍然成立：若客户端带着旧票（`Authorization: Bearer lds_...`）重新登录，
// 旧会话会在新会话建立时被撤销 —— 与 Cookie 路径共用 `auth.Login` 的同一段逻辑。
func UserLogin(c *gin.Context) {
	var req loginReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	cookieMode := cookieModeRequested(c)
	webMode := !cookieMode && webModeRequested(c)
	// 只把会话票当作"旧票"：Bearer 里若是一把 API KEY，它不是会话，谈不上取代。
	oldTicket := middleware.BearerToken(c)
	if !session.IsTicket(oldTicket) {
		oldTicket = ""
	}
	if cookieMode && oldTicket == "" {
		if t := authcookie.Ticket(c); session.IsTicket(t) {
			oldTicket = t
		}
	}
	res, err := auth.New(db.DB).Login(c.Request.Context(), auth.LoginInput{
		Account:       req.Account,
		Password:      req.Password,
		IP:            c.ClientIP(),
		UA:            c.Request.UserAgent(),
		CaptchaID:     req.CaptchaID,
		CaptchaAnswer: req.CaptchaAnswer,
		CurrentTicket: oldTicket,
	})
	if err != nil {
		respondErr(c, err)
		return
	}
	respondUserToken(c, res, cookieMode, webMode)
}

// cookieModeRequested 只在精确同源浏览器请求上下文中允许 Cookie 登录模式；
// 桌面、CLI、跨域页面不会因这个头改变原有 Bearer 响应。
// 与 SameOriginCSRF 共用 middleware.ExactSameOrigin，保证登录与会话桥判据一致。
func cookieModeRequested(c *gin.Context) bool {
	if !strings.EqualFold(strings.TrimSpace(c.GetHeader("X-LD-Auth-Mode")), "cookie") {
		return false
	}
	return middleware.ExactSameOrigin(c)
}

// webModeRequested 识别独立 Web 应用的登录请求，返回 lda_ 会话引用令牌。
// 不写 Cookie；跨域来源由全局 CORS 白名单与 CSRFPublic 约束。
func webModeRequested(c *gin.Context) bool {
	return strings.EqualFold(strings.TrimSpace(c.GetHeader("X-LD-Auth-Mode")), "web")
}

// UserLoginMFA 处理 POST /api/user/login/mfa：登录第二步（同 Cookie 路径的语义）。
func UserLoginMFA(c *gin.Context) {
	var req loginMFAReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	res, err := auth.New(db.DB).LoginMFA(c.Request.Context(), req.Challenge, req.Code,
		c.ClientIP(), c.Request.UserAgent())
	if err != nil {
		respondErr(c, err)
		return
	}
	cookieMode := cookieModeRequested(c)
	respondUserToken(c, res, cookieMode, !cookieMode && webModeRequested(c))
}

// respondUserToken 是 token 形态登录的统一出口。
//
// `csrf_token` 刻意不下发：它对 Bearer 客户端没有任何用处（CSRF 只与
// "浏览器自动附带凭证"有关），发出去只会诱使有人把它当第二个密钥存起来。
func respondUserToken(c *gin.Context, res *auth.LoginResult, cookieMode, webMode bool) {
	// 凭证/挑战都不允许被浏览器或中间代理缓存。
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	if res.MFARequired {
		// 与门户一致：2FA 未完成时**不发放任何凭证**，只回挑战。
		response.OK(c, gin.H{
			"mfa_required": true,
			"challenge":    res.Challenge,
			"expires_in":   res.ExpiresIn,
		})
		return
	}
	ttl := session.RemainingTTL(res.Session)
	if ttl <= 0 {
		if cookieMode {
			authcookie.Clear(c)
		}
		response.FailDef(c, errs.SessionExpired)
		return
	}
	if res.Session != nil {
		c.Set("session_expires_at", res.Session.ExpiresAt)
		c.Set("session_idle_expires_at", session.IdleExpiresAt(res.Session))
	}
	if cookieMode {
		// 同源 Web：长期凭证只进 HttpOnly Cookie，响应体不暴露 lds_。
		authcookie.SetSession(c, res.Ticket, res.CSRF, ttl)
		payload := gin.H{
			"auth_mode":  "cookie",
			"expires_in": ttl,
			"user":       auth.ViewOf(res.User),
		}
		appendSessionExpiry(c, payload)
		response.OK(c, payload)
		return
	}
	if webMode {
		// 独立 Web：返回与会话绑定的 lda_ 引用令牌；每次请求仍回查 user_sessions。
		token, err := webauth.IssueToken(res.User.ID, res.Session.ID, res.Session.ExpiresAt)
		if err != nil {
			response.FailDef(c, errs.AuthUnavailable)
			return
		}
		payload := gin.H{
			"auth_mode":  "web",
			"token":      token,
			"token_type": "Bearer",
			"expires_in": ttl,
			"user":       auth.ViewOf(res.User),
		}
		appendSessionExpiry(c, payload)
		response.OK(c, payload)
		return
	}
	payload := gin.H{
		"token":      res.Ticket,
		"token_type": "Bearer",
		"expires_in": ttl,
		"user":       auth.ViewOf(res.User),
	}
	appendSessionExpiry(c, payload)
	response.OK(c, payload)
}

// UserLogout 处理 POST /api/user/logout：撤销**当前这张票**。
//
// 只能拿到会话票的请求（SessionTokenAuth），所以这里不会有 API KEY 走空的情况。
func UserLogout(c *gin.Context) {
	ctx := c.Request.Context()
	uid := c.GetUint64("user_id")
	sid := middleware.SessionID(c)
	if sid != 0 {
		if err := session.New(db.DB).Revoke(ctx, sid, model.SessionRevokeLogout); err != nil {
			respondErr(c, err)
			return
		}
	}
	// 同源 Web 的 Cookie 模式会随响应清 Cookie；未携带 Cookie 的桌面/脚本路径不受影响。
	if authcookie.Ticket(c) != "" {
		authcookie.Clear(c)
	}
	authevent.Record(ctx, authevent.Event{
		UID: uid, Event: authevent.EventLogout, Result: authevent.ResultSuccess,
		IP: c.ClientIP(), SessionID: sid,
	})
	response.OK(c, nil)
}

// UserSelf 处理 GET /api/user/self：账户概览（与门户 /me 同一投影）。
func UserSelf(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	// 用 API KEY 访问时，这里读的是**账户级**余额，必须尊重建 KEY 时的
	// 「允许查询用户额度」开关。整个端点就是账户，所以只能直接拒；
	// 只读列表类端点则不拒，改为把余额字段置零（见 PortalTransactionList）。
	if !quotaVisible(c) {
		response.FailDef(c, errs.Forbidden.WithMessage("该 API KEY 未开启账户额度查询权限"))
		return
	}
	uid := c.GetUint64("user_id")
	var u model.User
	if err := db.DB.WithContext(c.Request.Context()).First(&u, uid).Error; err != nil {
		response.FailDef(c, errs.SessionExpired)
		return
	}
	payload, err := selfPayload(c.Request.Context(), &u)
	if err != nil {
		respondErr(c, err)
		return
	}
	// 托管密钥代表的是**应用**，不是用户本人。
	//
	// 余额/冻结必须保留：应用要靠它提示用户充值，拿掉等于让接入方无法判断
	// "还能不能用"。但邮箱/手机号/头像属于 PII，不该因为一把应用密钥泄露
	// 就跟着泄露 —— 那会把"接口凭证泄露"升级成"用户身份泄露"。
	// 会话票与自建 KEY 不受影响（同一个投影，门户仍要展示完整资料）。
	if s, _ := keyscope.Of(c); s.Hosted {
		payload["email"] = ""
		payload["phone"] = ""
		payload["avatar_url"] = ""
	}
	// 让调用方知道"这次用的是哪一类凭证"（读能力一致，写能力不同）。
	payload["auth_channel"] = c.GetString("auth_channel")
	// 会话票路径追加会话绝对过期时间；API KEY 路径上下文无该值，字段省略。
	appendSessionExpiry(c, payload)
	response.OK(c, payload)
}

// UserChangePassword 处理 POST /api/user/password/change（仅会话票）。
//
// 成功后该用户**全部会话失效**（含当前）：改密的动机通常就是怀疑凭证泄露，
// 留一张旧票等于没改。客户端应当提示用户重新登录。
func UserChangePassword(c *gin.Context) {
	var req changePasswordReq
	if err := c.ShouldBindJSON(&req); err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	uid := c.GetUint64("user_id")
	if err := auth.New(db.DB).ChangePassword(c.Request.Context(), uid, c.ClientIP(),
		req.OldPassword, req.NewPassword); err != nil {
		respondErr(c, err)
		return
	}
	authevent.Record(c.Request.Context(), authevent.Event{
		UID: uid, Event: authevent.EventPasswordChange, Result: authevent.ResultSuccess,
		IP: c.ClientIP(), SessionID: middleware.SessionID(c),
	})
	if authcookie.Ticket(c) != "" {
		authcookie.Clear(c)
	}
	response.OK(c, gin.H{"revoked_all": true})
}

// UserRevokeSession 处理 POST /api/user/sessions/:id/revoke（token 凭证，不动 Cookie）。
func UserRevokeSession(c *gin.Context) { revokeOwnedSession(c, false) }

// UserRevokeAllSessions 处理 POST /api/user/sessions/revoke-all（token 凭证）。
func UserRevokeAllSessions(c *gin.Context) { revokeAllSessions(c, false) }
