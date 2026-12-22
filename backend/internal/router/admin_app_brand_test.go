package router_test

// 管理端应用品牌接口（GET/PUT /api/admin/apps/:id/brand）的 web_url 回环用例。
//
// 为什么在 router 层而不是 service 层：品牌 PUT 是**全量提交体**，落库、
// 回显、公开 profile 失效与多应用隔离必须一起成立；只测 NormalizeBrand 抓不到
// 控制器漏传字段、漏回显或公开面快照未失效。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/session"
)

func adminPutJSON(t *testing.T, r *gin.Engine, path string, body any, sess, csrf *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("序列化请求体失败: %v", err)
	}
	req := httptest.NewRequest(http.MethodPut, "http://example.com"+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set(session.CSRFHeaderName, csrf.Value)
	req.AddCookie(sess)
	req.AddCookie(csrf)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func brandPayload(webURL string) map[string]any {
	return map[string]any{
		"display_name":   "网页端品牌",
		"tagline":        "",
		"intro":          "",
		"logo_icon":      "",
		"contact_name":   "",
		"contact_email":  "",
		"help_url":       "https://example.com/help",
		"web_url":        webURL,
		"wechat_qr_icon": "",
		"qq":             "",
		"icp_filing":     "",
		"wangxin_filing": "",
		"model_filing":   "",
	}
}

func TestAdminAppBrandWebURL(t *testing.T) {
	gdb, r := authTestEnv(t)
	seedAuthConfig(t, "optional")
	registerUser(t, r, "brandadmin")
	promoteAdmin(t, gdb, "brandadmin")
	sess, csrf, _ := loginAs(t, r, "brandadmin", "UA/brand", nil)

	appA := seedApp(t, "brand-web-a")
	appB := seedApp(t, "brand-web-b")
	appsvc.ResetPublicCacheForTest()

	brandPath := func(id uint64) string {
		return "/api/admin/apps/" + jsonNumber(id) + "/brand"
	}
	profilePath := func(slug string) string {
		return "/api/apps/" + slug + "/profile"
	}
	publicWebURL := func(slug string) string {
		rec := publicGet(t, r, profilePath(slug), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("公开 profile(%s) 应 200，实际 %d %s", slug, rec.Code, rec.Body.String())
		}
		brand, _ := dataOf(t, rec)["brand"].(map[string]any)
		value, _ := brand["web_url"].(string)
		return value
	}

	// ① 保存合法 web_url：PUT 回显归一化值、GET 回填一致、公开 profile 立即生效。
	put := adminPutJSON(t, r, brandPath(appA.ID), brandPayload("https://app-a.example.com"), sess, csrf)
	if put.Code != http.StatusOK {
		t.Fatalf("保存品牌应 200，实际 %d %s", put.Code, put.Body.String())
	}
	if got := dataOf(t, put)["web_url"]; got != "https://app-a.example.com" {
		t.Fatalf("PUT 回显 web_url = %v，期望 https://app-a.example.com", got)
	}
	getA := adminGET(t, r, brandPath(appA.ID), sess)
	if getA.Code != http.StatusOK {
		t.Fatalf("读取品牌应 200，实际 %d %s", getA.Code, getA.Body.String())
	}
	if got := dataOf(t, getA)["web_url"]; got != "https://app-a.example.com" {
		t.Fatalf("GET 回填 web_url = %v，期望 https://app-a.example.com", got)
	}
	if got := publicWebURL(appA.Slug); got != "https://app-a.example.com" {
		t.Fatalf("公开 profile 应立刻下发 web_url，实际 %q", got)
	}

	// ② 多应用隔离：两个应用各自保存/返回各自 web_url，不串值。
	putB := adminPutJSON(t, r, brandPath(appB.ID), brandPayload("https://app-b.example.com"), sess, csrf)
	if putB.Code != http.StatusOK {
		t.Fatalf("保存 B 品牌应 200，实际 %d %s", putB.Code, putB.Body.String())
	}
	if got := publicWebURL(appB.Slug); got != "https://app-b.example.com" {
		t.Fatalf("B 的公开 web_url = %q，期望 https://app-b.example.com", got)
	}
	if got := publicWebURL(appA.Slug); got != "https://app-a.example.com" {
		t.Fatalf("保存 B 后 A 的公开 web_url 被串值：%q", got)
	}

	// ③ 清空保存：回显与公开面都回到空串。
	clear := adminPutJSON(t, r, brandPath(appA.ID), brandPayload(""), sess, csrf)
	if clear.Code != http.StatusOK {
		t.Fatalf("清空 web_url 应 200，实际 %d %s", clear.Code, clear.Body.String())
	}
	if got := dataOf(t, clear)["web_url"]; got != "" {
		t.Fatalf("清空后回显 web_url = %v，期望空串", got)
	}
	if got := publicWebURL(appA.Slug); got != "" {
		t.Fatalf("清空后公开 web_url = %q，期望空串", got)
	}

	// ④ 非法 web_url：协议非法/相对路径/超长均 400，且错误文案指明字段。
	for _, tc := range []struct {
		name string
		url  string
		want string
	}{
		{"非法协议", "javascript:alert(1)", "网页端链接必须是 http(s) 地址"},
		{"相对路径", "/app", "网页端链接必须是 http(s) 地址"},
		{"超长", "https://x.com/" + strings.Repeat("a", 500), "网页端链接不超过 512 个字符"},
	} {
		rec := adminPutJSON(t, r, brandPath(appB.ID), brandPayload(tc.url), sess, csrf)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s：应 400，实际 %d %s", tc.name, rec.Code, rec.Body.String())
		}
		env := decodeEnv(t, rec)
		if env.ErrorCode != "invalid_param" || env.Message != tc.want {
			t.Fatalf("%s：错误应为 invalid_param / %q，实际 %q / %q", tc.name, tc.want, env.ErrorCode, env.Message)
		}
	}
	// 非法请求不得写入：B 仍保有上一次的合法值。
	if got := publicWebURL(appB.Slug); got != "https://app-b.example.com" {
		t.Fatalf("非法保存后 B 的 web_url 被改动：%q", got)
	}
}

func jsonNumber(id uint64) string {
	raw, _ := json.Marshal(id)
	return string(raw)
}
