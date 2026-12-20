// Package originallow 是浏览器 Origin 白名单（LD_ALLOWED_ORIGINS）的唯一解析与匹配点。
//
// 为什么独立成包：CORS、CSRF、WebSocket 三处都需要判断“这个 Origin 是否被允许”，
// 各自 Split 一次迟早出现一处认尾斜杠、一处不认，导致预检通过但写请求 403 的怪现象。
package originallow

import (
	"fmt"
	"net/url"
	"strings"
)

// Normalize 把 origin 归一为 `scheme://host[:port]`；非法（带路径/查询/锚点/账号/非 http(s)）返回 false。
func Normalize(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "*") {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", false
	}
	return scheme + "://" + strings.ToLower(u.Host), true
}

// ValidateList 解析逗号分隔的白名单并校验每一项；返回归一后的列表。
func ValidateList(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			return nil, fmt.Errorf("LD_ALLOWED_ORIGINS 含空项")
		}
		norm, ok := Normalize(trimmed)
		if !ok {
			return nil, fmt.Errorf("LD_ALLOWED_ORIGINS 的「%s」不是合法的 http(s) origin（不能带路径、尾斜杠或 *）", trimmed)
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out, nil
}

// Allowed 判断 origin 是否在逗号分隔的白名单内（精确 origin 比较）。
func Allowed(rawList, origin string) bool {
	want, ok := Normalize(origin)
	if !ok {
		return false
	}
	for _, part := range strings.Split(rawList, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if got, ok := Normalize(part); ok && got == want {
			return true
		}
	}
	return false
}
