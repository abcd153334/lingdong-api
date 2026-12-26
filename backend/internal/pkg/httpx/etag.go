package httpx

import "strings"

// ETagMatch 按 RFC 9110 弱比较判断 If-None-Match 是否命中：
// 支持 `*`、逗号列表、忽略两侧 `W/` 前缀与空白；空值不命中。
func ETagMatch(header, tag string) bool {
	header = strings.TrimSpace(header)
	if header == "" || tag == "" {
		return false
	}
	bare := stripWeak(tag)
	for _, part := range strings.Split(header, ",") {
		candidate := strings.TrimSpace(part)
		if candidate == "*" {
			return true
		}
		if candidate != "" && stripWeak(candidate) == bare {
			return true
		}
	}
	return false
}

func stripWeak(tag string) string {
	return strings.TrimPrefix(strings.TrimSpace(tag), "W/")
}
