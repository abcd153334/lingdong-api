package middleware

import (
	"github.com/gin-gonic/gin"
)

// 应用模块用户面（`/api/apps/*`：作品分享等）的**双通道**鉴权。
//
// Bearer 优先（桌面主进程与脚本），没带 Authorization 时回落门户 Cookie 会话（Web）。
//
// 为什么单独开一组而不是改 `UserTokenAuth`：`/api/user/*` 永远不读 Cookie 是硬前提
// （见 usertoken.go 文件头：Bearer 面没有 CSRF 中间件，一旦读 Cookie 就等于开了
// 「浏览器可被第三方页面驱动」的路径）。这里只给应用模块用户面开口子，
// 并且**写面必须同时挂 `CSRFForCookie()`**，否则就是把 CSRF 漏洞放进来。
func UserTokenOrCookieAuth() gin.HandlerFunc { return tokenOrCookieAuth(true) }

// SessionTokenOrCookieAuth 给写面用：Bearer 只接受会话票（API KEY 仍 session_required），
// 或回落 Cookie 会话。
func SessionTokenOrCookieAuth() gin.HandlerFunc { return tokenOrCookieAuth(false) }

func tokenOrCookieAuth(allowKey bool) gin.HandlerFunc {
	bearer := userTokenAuth(allowKey)
	cookie := UserAuth()
	return func(c *gin.Context) {
		if bearerToken(c) != "" || hasMediaTicket(c) {
			bearer(c)
			return
		}
		cookie(c)
	}
}
