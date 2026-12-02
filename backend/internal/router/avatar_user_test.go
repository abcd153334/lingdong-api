package router_test

// 开放面的头像端点（/api/user/me/avatar）：与门户面共用 avatarApply/avatarClear，
// 这里守的是「凭证面」语义 —— 仅会话票可达，API KEY/托管密钥一律 403 session_required
// （头像属用户 PII，与 self 的 avatar_url 置空同一条边界，user_api.go）。
// multipart 的 Bearer 请求没有现成 helper，本文件自带 avatarUserDo。

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/router"
)

// avatarUserDo 发一个 Bearer multipart 请求（开放面上传没有 JSON 体可走 doAPI）。
func avatarUserDo(t *testing.T, r *gin.Engine, method, path, token, contentType string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, "http://example.com"+path, reader)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestUserAvatarLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r, token := setupUserAPI(t)

	// ① 上传：200 + webp data URL（与门户面同形）。
	body, ct := avatarMultipart(t, "file", "a.png", pngBytes(t, 200, 120))
	rec := avatarUserDo(t, r, http.MethodPost, "/api/user/me/avatar", token, ct, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("开放面上传应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	saved := avatarURLOf(t, rec)
	if !strings.HasPrefix(saved, "data:image/webp;base64,") {
		t.Fatalf("入库值必须是 webp data URL，实际前缀 %q", saved[:min(len(saved), 32)])
	}
	// 开放 API 硬约束：不得下发会话类 Cookie（expectNoAuthCookie 的存在理由）。
	expectNoAuthCookie(t, rec, "开放面上传头像")

	// ② 投影：/api/user/self 回同一个值（会话票与自建 KEY 不受 PII 置空影响）。
	self := doAPI(t, r, http.MethodGet, "/api/user/self", token, nil)
	if self.Code != http.StatusOK {
		t.Fatalf("/self 应 200，实际 %d %s", self.Code, self.Body.String())
	}
	if got := avatarURLOf(t, self); got != saved {
		t.Fatalf("/self 的 avatar_url 应与上传返回值一致")
	}

	// ③ 删除：200 + 空串；重复删除同样 200（幂等，无头像时不是 404）。
	del := avatarUserDo(t, r, http.MethodDelete, "/api/user/me/avatar", token, "", nil)
	if del.Code != http.StatusOK || avatarURLOf(t, del) != "" {
		t.Fatalf("DELETE 应 200+空串，实际 %d %s", del.Code, del.Body.String())
	}
	del2 := avatarUserDo(t, r, http.MethodDelete, "/api/user/me/avatar", token, "", nil)
	if del2.Code != http.StatusOK || avatarURLOf(t, del2) != "" {
		t.Fatalf("幂等 DELETE 应 200+空串，实际 %d %s", del2.Code, del2.Body.String())
	}
}

func TestUserAvatarValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r, token := setupUserAPI(t)

	// ① 格式拒：svg（可内嵌脚本）→ 415 file_type_unsupported。
	svgBody, svgType := avatarMultipart(t, "file", "a.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`))
	rec := avatarUserDo(t, r, http.MethodPost, "/api/user/me/avatar", token, svgType, svgBody)
	if rec.Code != http.StatusUnsupportedMediaType || decodeEnv(t, rec).ErrorCode != "file_type_unsupported" {
		t.Fatalf("svg 应 415 file_type_unsupported，实际 %d %s", rec.Code, rec.Body.String())
	}

	// ② 空文件 → 400 file_empty。
	emptyBody, emptyType := avatarMultipart(t, "file", "a.png", nil)
	rec = avatarUserDo(t, r, http.MethodPost, "/api/user/me/avatar", token, emptyType, emptyBody)
	if rec.Code != http.StatusBadRequest || decodeEnv(t, rec).ErrorCode != "file_empty" {
		t.Fatalf("空文件应 400 file_empty，实际 %d %s", rec.Code, rec.Body.String())
	}

	// ③ 超 2MB → 413 file_too_large（MaxBytesReader 在读流时截断，声明值不可信）。
	big := make([]byte, 3<<20)
	copy(big, []byte("\x89PNG\r\n\x1a\n")) // 头部伪装成 png 也必须被体积门拦住
	bigBody, bigType := avatarMultipart(t, "file", "big.png", big)
	rec = avatarUserDo(t, r, http.MethodPost, "/api/user/me/avatar", token, bigType, bigBody)
	if rec.Code != http.StatusRequestEntityTooLarge || decodeEnv(t, rec).ErrorCode != "file_too_large" {
		t.Fatalf("超限应 413 file_too_large，实际 %d %s", rec.Code, rec.Body.String())
	}
}

func TestUserAvatarRejectsAPIKeys(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r, token := setupUserAPI(t)

	// 自建 KEY：SessionTokenAuth 自动拒（403 session_required），handler 不参与。
	rec := postJSON(t, r, "/api/user/keys", map[string]any{"name": "k"}, token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("建 KEY 应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	var keyEnv struct {
		Data struct {
			Plaintext string `json:"plaintext"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &keyEnv); err != nil || keyEnv.Data.Plaintext == "" {
		t.Fatalf("建 KEY 必须返回明文: %s", rec.Body.String())
	}
	body, ct := avatarMultipart(t, "file", "a.png", pngBytes(t, 10, 10))
	rec = avatarUserDo(t, r, http.MethodPost, "/api/user/me/avatar", keyEnv.Data.Plaintext, ct, body)
	env := decodeEnv(t, rec)
	if rec.Code != http.StatusForbidden || env.ErrorCode != "session_required" {
		t.Fatalf("自建 KEY 应 403 session_required，实际 %d %s", rec.Code, rec.Body.String())
	}

	// 托管密钥：同一道中间件，同样拒（PII 不因凭证升级而暴露）。
	rec = doAPI(t, r, http.MethodPost, "/api/user/apps/default/hosted-key", token, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("签发托管密钥应 200，实际 %d %s", rec.Code, rec.Body.String())
	}
	hosted := dataOf(t, rec)["plaintext"].(string)
	rec = avatarUserDo(t, r, http.MethodPost, "/api/user/me/avatar", hosted, ct, body)
	env = decodeEnv(t, rec)
	if rec.Code != http.StatusForbidden || env.ErrorCode != "session_required" {
		t.Fatalf("托管密钥应 403 session_required，实际 %d %s", rec.Code, rec.Body.String())
	}
}
