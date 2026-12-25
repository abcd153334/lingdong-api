package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	iconsvc "lingdong-api/internal/service/icon"
)

func paddedPNG(w, h uint32, total int) []byte {
	head := pngHeader(w, h)
	if len(head) >= total {
		return head
	}
	return append(head, make([]byte, total-len(head))...)
}

// TestUploadAdminIconAdBannerPurpose 守广告图片用途的独立限额与图库隔离。
func TestUploadAdminIconAdBannerPurpose(t *testing.T) {
	withIconAdminEnv(t)
	eng := iconAdminEngine()

	// 600KB：普通图标超 512KB 被拒。
	big := paddedPNG(1920, 300, 600<<10)
	w := httptest.NewRecorder()
	eng.ServeHTTP(w, uploadRequest(t, big, "banner.png"))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("普通图标 600KB 应 413，实际 %d: %s", w.Code, w.Body.String())
	}
	if env := decodeEnvelope(t, w.Body.Bytes()); !strings.Contains(env.Message, "512KB") {
		t.Fatalf("普通图标超限文案应提 512KB，实际 %q", env.Message)
	}

	// 同文件带 purpose=ad_banner：放行并回写 purpose。
	w = httptest.NewRecorder()
	eng.ServeHTTP(w, uploadRequestTo(t, "/api/admin/icons?purpose=ad_banner", big, "banner.png"))
	if w.Code != http.StatusOK {
		t.Fatalf("广告图 600KB 应 200，实际 %d: %s", w.Code, w.Body.String())
	}
	env := decodeEnvelope(t, w.Body.Bytes())
	if env.Code != 0 {
		t.Fatalf("code = %d，期望 0", env.Code)
	}
	var up struct {
		ID      string `json:"id"`
		Purpose string `json:"purpose"`
	}
	if err := json.Unmarshal(env.Data, &up); err != nil {
		t.Fatalf("解析上传返回失败: %v", err)
	}
	if up.Purpose != "ad_banner" || up.ID == "" {
		t.Fatalf("上传返回 purpose/id 不符: %+v", up)
	}

	// 广告图不应出现在图库选择器（ListAdminIcons 只列 purpose=icon）。
	w2 := httptest.NewRecorder()
	eng.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/api/admin/icons", nil))
	if strings.Contains(w2.Body.String(), up.ID) {
		t.Fatal("ad_banner 图片不得出现在普通图标列表")
	}

	// 超 5MB：按广告口径提示。
	huge := paddedPNG(1920, 300, iconsvc.AdBannerMaxBytes+1024)
	w = httptest.NewRecorder()
	eng.ServeHTTP(w, uploadRequestTo(t, "/api/admin/icons?purpose=ad_banner", huge, "huge.png"))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("广告图超 5MB 应 413，实际 %d: %s", w.Code, w.Body.String())
	}
	if env := decodeEnvelope(t, w.Body.Bytes()); !strings.Contains(env.Message, "5MB") {
		t.Fatalf("广告图超限文案应提 5MB，实际 %q", env.Message)
	}

	// 边长 2048 对图标超限、对广告允许。
	square := pngHeader(2048, 2048)
	w = httptest.NewRecorder()
	eng.ServeHTTP(w, uploadRequest(t, square, "square.png"))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("普通图标 2048px 应 413，实际 %d: %s", w.Code, w.Body.String())
	}
	if env := decodeEnvelope(t, w.Body.Bytes()); !strings.Contains(env.Message, "1024px") {
		t.Fatalf("图标边长文案应提 1024px，实际 %q", env.Message)
	}
	w = httptest.NewRecorder()
	eng.ServeHTTP(w, uploadRequestTo(t, "/api/admin/icons?purpose=ad_banner", square, "square.png"))
	if w.Code != http.StatusOK {
		t.Fatalf("广告图 2048px 应 200，实际 %d: %s", w.Code, w.Body.String())
	}

	// 非法用途参数必须 400。
	w = httptest.NewRecorder()
	eng.ServeHTTP(w, uploadRequestTo(t, "/api/admin/icons?purpose=whatever", pngHeader(64, 64), "x.png"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 purpose 应 400，实际 %d: %s", w.Code, w.Body.String())
	}
}
