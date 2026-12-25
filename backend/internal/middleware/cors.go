package middleware

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/pkg/siteurl"
)

// CORS 设置跨域响应头并处理预检请求。
//
//   - 不允许 `Access-Control-Allow-Origin: *`；只对精确匹配的来源回显。
//   - 独立 Web 端统一 Bearer + `credentials:'omit'`，因此不返回 Allow-Credentials；
//     门户/管理台是 Cookie 面且同源，不经跨域 CORS。
//   - 同源请求不返回 CORS 头，避免把“看似允许所有来源”的响应留在网关日志里。
//
// 白名单来自 LD_ALLOWED_ORIGINS；为空表示只允许同源。
func CORS() gin.HandlerFunc {
	return func(c *gin.Context) {
		origin := strings.TrimSpace(c.GetHeader("Origin"))
		// Vary 必须始终带上：否则中间缓存会把「带 CORS 头」的响应
		// 复用给另一个来源，或反之。
		c.Header("Vary", "Origin")

		if origin != "" && !strings.EqualFold(origin, "null") &&
			originMatches(c, origin) {
			c.Header("Access-Control-Allow-Origin", origin)
			// 独立 Web 端全部业务请求走 Bearer + credentials:'omit'，不使用跨域 Cookie；
			// 门户/管理台为同源 Cookie 面，不需要 Allow-Credentials。
			c.Header("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,HEAD,OPTIONS")
			// Anthropic SDK（浏览器版）会带 x-api-key 与 anthropic-version，
			// 部分客户端还会带 anthropic-beta。少一个就会在预检阶段被浏览器拦下，
			// 而预检失败在页面上只表现为"请求没发出去"，看不出是 CORS。
			c.Header("Access-Control-Allow-Headers", "Authorization,Content-Type,X-API-Key,X-CSRF-Token,X-LD-Auth-Mode,Idempotency-Key,If-None-Match,If-Modified-Since,Anthropic-Version,Anthropic-Beta,Range,Cache-Control,Pragma")
			// 跨域 JS 只能读取 safelisted 响应头；请求 ID / CSRF 令牌 / ETag / 429 退避 /
			// 下载文件名与 Range 信息必须显式暴露，否则浏览器读到 null（表现为下载失败/重试失效）。
			c.Header("Access-Control-Expose-Headers", "X-Request-ID,X-CSRF-Token,ETag,Retry-After,Content-Range,Content-Disposition")
			c.Header("Access-Control-Max-Age", "86400")
		}

		if c.Request.Method == http.MethodOptions {
			// 预检不携带 Cookie，也不应该触发任何业务逻辑。
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// originMatches 判断来源是否同源或在白名单内。
func originMatches(c *gin.Context, origin string) bool {
	host := c.Request.Host
	if strings.EqualFold(origin, "http://"+host) || strings.EqualFold(origin, "https://"+host) {
		return true
	}
	return siteurl.BrowserOriginAllowed(origin)
}
