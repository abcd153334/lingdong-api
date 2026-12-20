// Package safecontent 统一归一用户/上游可控的 Content-Type，决定是否可安全内联。
//
// 这是全仓唯一实现：controller 的产物/代理出口与 canvasapi 的 blob 出口必须共用，
// 避免一处收紧、另一处遗漏导致 text/html 在同源下执行脚本（存储型 XSS）。
package safecontent

import "strings"

// ContentType 归一 Content-Type，返回「可安全内联的类型」与是否内联。
//
// image/svg+xml 刻意**不**内联：SVG 可内嵌 <script>，内联渲染等于把产物变成可执行页面。
func ContentType(ct string) (string, bool) {
	base := strings.ToLower(strings.TrimSpace(ct))
	if i := strings.IndexByte(base, ';'); i >= 0 {
		base = strings.TrimSpace(base[:i])
	}
	switch {
	case base == "image/svg+xml":
		return "application/octet-stream", false
	case strings.HasPrefix(base, "image/"), strings.HasPrefix(base, "video/"), strings.HasPrefix(base, "audio/"):
		return base, true
	case base == "text/plain":
		return "text/plain; charset=utf-8", true
	default:
		// application/octet-stream、未知类型、以及 html/js/pdf 等一律按附件下载。
		return "application/octet-stream", false
	}
}
