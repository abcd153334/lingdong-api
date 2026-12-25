package router_test

// 本文件覆盖 Phase 4（跨仓鉴权与登录态整改）的服务端契约：
//   1. 账号禁用统一返回 user_disabled（403），四条鉴权路径一致；
//   2. 同源登出不依赖双提交 CSRF 令牌，跨站仍被 Origin 校验拒绝，过期会话登出清 Cookie；
//   3. /api/portal/me 与 /api/user/self 返回 session_expires_at，门户刷新会话 Cookie 的 MaxAge；
//      API KEY / 无会话路径不出现该字段。

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/authcfg"
	"lingdong-api/internal/service/session"
)

// getWithCookies 发 GET 请求（带同源 Origin 与指定 Cookie）。
func getWithCookies(t *testing.T, r *gin.Engine, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://example.com"+path, nil)
	req.Header.Set("Origin", "http://example.com")
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// logoutWithOrigin 发登出请求并指定 Origin，用于验证跨站拒绝。
func logoutWithOrigin(t *testing.T, r *gin.Engine, origin string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://example.com/api/portal/auth/logout", bytes.NewReader(nil))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// mustParseExpiry 解析 session_expires_at 并确保在未来。
func mustParseExpiry(t *testing.T, data map[string]any, what string) time.Time {
	t.Helper()
	raw, ok := data["session_expires_at"].(string)
	if !ok || raw == "" {
		t.Fatalf("%s 响应必须包含 session_expires_at，实际 data=%v", what, data)
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		t.Fatalf("%s 的 session_expires_at 不是 RFC3339（%q）: %v", what, raw, err)
	}
	if !parsed.After(time.Now()) {
		t.Fatalf("%s 的 session_expires_at 必须在未来，实际 %s", what, raw)
	}
	return parsed
}

// TestDisabledUserReturnsUserDisabledCode 守「账号禁用」在四条鉴权路径上给同一个可识别错误码。
//
// 门户 Cookie、Bearer 会话票、用户 API KEY、/v1 API KEY 都走账号状态判定；
// 若任一路径仍回通用 forbidden，前端就无法区分「权限不足」与「账号被封禁」，
// 只能提示一句含糊的失败。
func TestDisabledUserReturnsUserDisabledCode(t *testing.T) {
	gdb, r := authTestEnv(t)
	registerUser(t, r, "disableduser")
	sess, _, _ := loginAs(t, r, "disableduser", "UA/Phase4", nil)

	loginRec := doAPI(t, r, http.MethodPost, "/api/user/login", "", map[string]any{
		"account": "disableduser", "password": testPassword,
	})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("用户 API 登录应 200，实际 %d %s", loginRec.Code, loginRec.Body.String())
	}
	token, _ := dataOf(t, loginRec)["token"].(string)
	if token == "" {
		t.Fatalf("用户 API 登录必须返回 token: %s", loginRec.Body.String())
	}

	keyRec := doAPI(t, r, http.MethodPost, "/api/user/keys", token, map[string]any{"name": "phase4"})
	if keyRec.Code != http.StatusOK {
		t.Fatalf("创建 API KEY 应 200，实际 %d %s", keyRec.Code, keyRec.Body.String())
	}
	plain, _ := dataOf(t, keyRec)["plaintext"].(string)
	if plain == "" {
		t.Fatalf("创建 API KEY 必须返回明文: %s", keyRec.Body.String())
	}

	if err := gdb.Model(&model.User{}).Where("username = ?", "disableduser").
		Update("status", 2).Error; err != nil {
		t.Fatalf("更新用户状态失败: %v", err)
	}

	// ① 门户 Cookie 会话
	portalRec := getWithCookies(t, r, "/api/portal/me", sess)
	if portalRec.Code != http.StatusForbidden {
		t.Fatalf("禁用账号访问门户应 403，实际 %d %s", portalRec.Code, portalRec.Body.String())
	}
	if code := decodeEnv(t, portalRec).ErrorCode; code != "user_disabled" {
		t.Fatalf("门户禁用错误码必须是 user_disabled，实际 %q", code)
	}

	// ② 用户 API Bearer 会话票
	userBearerRec := doAPI(t, r, http.MethodGet, "/api/user/self", token, nil)
	if userBearerRec.Code != http.StatusForbidden {
		t.Fatalf("禁用账号用会话票访问 /api/user/self 应 403，实际 %d %s", userBearerRec.Code, userBearerRec.Body.String())
	}
	if code := decodeEnv(t, userBearerRec).ErrorCode; code != "user_disabled" {
		t.Fatalf("会话票禁用错误码必须是 user_disabled，实际 %q", code)
	}

	// ③ 用户 API KEY
	userKeyRec := doAPI(t, r, http.MethodGet, "/api/user/self", plain, nil)
	if userKeyRec.Code != http.StatusForbidden {
		t.Fatalf("禁用账号用 API KEY 访问 /api/user/self 应 403，实际 %d %s", userKeyRec.Code, userKeyRec.Body.String())
	}
	if code := decodeEnv(t, userKeyRec).ErrorCode; code != "user_disabled" {
		t.Fatalf("API KEY 禁用错误码必须是 user_disabled，实际 %q", code)
	}

	// ④ /v1 网关 API KEY
	v1Rec := doAPI(t, r, http.MethodGet, "/v1/models", plain, nil)
	if v1Rec.Code != http.StatusForbidden {
		t.Fatalf("禁用账号访问 /v1 应 403，实际 %d %s", v1Rec.Code, v1Rec.Body.String())
	}
	if code := v1Error(t, v1Rec)["code"]; code != "user_disabled" {
		t.Fatalf("/v1 禁用错误码必须是 user_disabled，实际 %v", code)
	}
}

// TestPortalLogoutWithoutCSRFToken 守登出的三种边界：
// 同源无 CSRF 令牌可登出并清 Cookie；跨站仍 403 且会话保留；过期会话登出也清 Cookie。
func TestPortalLogoutWithoutCSRFToken(t *testing.T) {
	gdb, r := authTestEnv(t)
	registerUser(t, r, "logoutuser")

	// ① 同源请求只带会话 Cookie（ld_csrf 丢失/未带）也能登出
	sess, _, _ := loginAs(t, r, "logoutuser", "UA/Logout1", nil)
	rec := postJSON(t, r, "/api/portal/auth/logout", nil, []*http.Cookie{sess}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("同源无 CSRF 令牌登出应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	clearedSess := cookieOf(rec, session.CookieName)
	if clearedSess == nil || clearedSess.MaxAge >= 0 {
		t.Fatalf("登出必须清除 %s Cookie，实际 %+v", session.CookieName, clearedSess)
	}
	if clearedCSRF := cookieOf(rec, session.CSRFCookieName); clearedCSRF == nil || clearedCSRF.MaxAge >= 0 {
		t.Fatalf("登出必须清除 %s Cookie，实际 %+v", session.CSRFCookieName, clearedCSRF)
	}
	if got := sessionState(t, r, sess); got != http.StatusUnauthorized {
		t.Fatalf("登出后旧会话必须失效（401），实际 %d", got)
	}

	// ② 跨站 Origin 的登出必须被拒绝，且会话保持有效
	sess2, csrf2, _ := loginAs(t, r, "logoutuser", "UA/Logout2", nil)
	crossRec := logoutWithOrigin(t, r, "http://evil.example", sess2)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("跨站登出必须 403，实际 %d %s", crossRec.Code, crossRec.Body.String())
	}
	if code := decodeEnv(t, crossRec).ErrorCode; code != "csrf_rejected" {
		t.Fatalf("跨站登出错误码必须是 csrf_rejected，实际 %q", code)
	}
	if got := sessionState(t, r, sess2); got != http.StatusOK {
		t.Fatalf("跨站登出被拒后会话必须仍有效（200），实际 %d", got)
	}

	// ③ 已过期会话登出仍必须清 Cookie（authenticate 在 401 前已 Clear）
	if err := gdb.Model(&model.UserSession{}).
		Where("expires_at > ?", time.Now()).
		Update("expires_at", time.Now().Add(-time.Hour)).Error; err != nil {
		t.Fatalf("把会话置为过期失败: %v", err)
	}
	expiredRec := postJSON(t, r, "/api/portal/auth/logout", nil, []*http.Cookie{sess2, csrf2}, "")
	if expiredRec.Code != http.StatusUnauthorized {
		t.Fatalf("过期会话登出应返回 401，实际 %d %s", expiredRec.Code, expiredRec.Body.String())
	}
	if code := decodeEnv(t, expiredRec).ErrorCode; code != "session_expired" {
		t.Fatalf("过期会话登出错误码必须是 session_expired，实际 %q", code)
	}
	if cleared := cookieOf(expiredRec, session.CookieName); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("过期会话登出必须清除 %s Cookie，实际 %+v", session.CookieName, cleared)
	}
}

// TestSessionExpiresAtAndCookieSliding 守会话过期时间下发与 Cookie MaxAge 滑动。
func TestSessionExpiresAtAndCookieSliding(t *testing.T) {
	_, r := authTestEnv(t)
	registerUser(t, r, "expiryuser")
	sess, csrf, _ := loginAs(t, r, "expiryuser", "UA/Expiry", nil)

	ttl := int(authcfg.Session().AbsoluteTTL.Seconds())
	if ttl <= 0 {
		t.Fatalf("会话绝对有效期必须为正，实际 %d 秒", ttl)
	}

	// ① 门户 /me：返回 session_expires_at，并按会话剩余绝对有效期刷新会话/CSRF Cookie 的 MaxAge
	meRec := getWithCookies(t, r, "/api/portal/me", sess, csrf)
	if meRec.Code != http.StatusOK {
		t.Fatalf("/api/portal/me 应 200，实际 %d %s", meRec.Code, meRec.Body.String())
	}
	mustParseExpiry(t, dataOf(t, meRec), "/api/portal/me")
	refreshed := cookieOf(meRec, session.CookieName)
	if refreshed == nil || refreshed.Value != sess.Value {
		t.Fatalf("/api/portal/me 必须原值刷新 %s Cookie，实际 %+v", session.CookieName, refreshed)
	}
	if refreshed.MaxAge > ttl || refreshed.MaxAge < ttl-5 {
		t.Fatalf("%s Cookie MaxAge 应在剩余绝对有效期内（%d~%d），实际 %d", session.CookieName, ttl-5, ttl, refreshed.MaxAge)
	}
	refreshedCSRF := cookieOf(meRec, session.CSRFCookieName)
	if refreshedCSRF == nil || refreshedCSRF.Value != csrf.Value {
		t.Fatalf("/api/portal/me 必须原值刷新 %s Cookie，实际 %+v", session.CSRFCookieName, refreshedCSRF)
	}
	if refreshedCSRF.MaxAge > ttl || refreshedCSRF.MaxAge < ttl-5 {
		t.Fatalf("%s Cookie MaxAge 应在剩余绝对有效期内（%d~%d），实际 %d", session.CSRFCookieName, ttl-5, ttl, refreshedCSRF.MaxAge)
	}

	// ② 没有 CSRF Cookie 时跳过刷新，不能生成不匹配的新令牌
	noCSRFRec := getWithCookies(t, r, "/api/portal/me", sess)
	if noCSRFRec.Code != http.StatusOK {
		t.Fatalf("缺 CSRF Cookie 的 /api/portal/me 应 200，实际 %d %s", noCSRFRec.Code, noCSRFRec.Body.String())
	}
	if refreshed := cookieOf(noCSRFRec, session.CookieName); refreshed != nil {
		t.Fatalf("缺 CSRF Cookie 时不应刷新会话 Cookie，实际 %+v", refreshed)
	}

	// ③ 无会话请求不出现 session_expires_at 字段
	anonReq := httptest.NewRequest(http.MethodGet, "http://example.com/api/portal/me", nil)
	anonRec := httptest.NewRecorder()
	r.ServeHTTP(anonRec, anonReq)
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("无会话访问 /api/portal/me 应 401，实际 %d", anonRec.Code)
	}
	if strings.Contains(anonRec.Body.String(), "session_expires_at") {
		t.Fatalf("无会话响应不得出现 session_expires_at: %s", anonRec.Body.String())
	}

	// ④ 用户 API Bearer 会话票：返回 session_expires_at
	loginRec := doAPI(t, r, http.MethodPost, "/api/user/login", "", map[string]any{
		"account": "expiryuser", "password": testPassword,
	})
	if loginRec.Code != http.StatusOK {
		t.Fatalf("用户 API 登录应 200，实际 %d %s", loginRec.Code, loginRec.Body.String())
	}
	token, _ := dataOf(t, loginRec)["token"].(string)
	if token == "" {
		t.Fatalf("用户 API 登录必须返回 token: %s", loginRec.Body.String())
	}
	selfRec := doAPI(t, r, http.MethodGet, "/api/user/self", token, nil)
	if selfRec.Code != http.StatusOK {
		t.Fatalf("会话票访问 /api/user/self 应 200，实际 %d %s", selfRec.Code, selfRec.Body.String())
	}
	selfData := dataOf(t, selfRec)
	if selfData["auth_channel"] != "session-token" {
		t.Fatalf("会话票鉴权通道应为 session-token，实际 %v", selfData["auth_channel"])
	}
	mustParseExpiry(t, selfData, "/api/user/self（会话票）")

	// ⑤ 用户 API KEY：不返回 session_expires_at
	keyRec := doAPI(t, r, http.MethodPost, "/api/user/keys", token, map[string]any{"name": "phase4"})
	if keyRec.Code != http.StatusOK {
		t.Fatalf("创建 API KEY 应 200，实际 %d %s", keyRec.Code, keyRec.Body.String())
	}
	plain, _ := dataOf(t, keyRec)["plaintext"].(string)
	if plain == "" {
		t.Fatalf("创建 API KEY 必须返回明文: %s", keyRec.Body.String())
	}
	keySelfRec := doAPI(t, r, http.MethodGet, "/api/user/self", plain, nil)
	if keySelfRec.Code != http.StatusOK {
		t.Fatalf("API KEY 访问 /api/user/self 应 200，实际 %d %s", keySelfRec.Code, keySelfRec.Body.String())
	}
	keySelfData := dataOf(t, keySelfRec)
	if keySelfData["auth_channel"] != "api-key" {
		t.Fatalf("API KEY 鉴权通道应为 api-key，实际 %v", keySelfData["auth_channel"])
	}
	if _, exists := keySelfData["session_expires_at"]; exists {
		t.Fatalf("API KEY 响应不得出现 session_expires_at: %v", keySelfData)
	}
}
