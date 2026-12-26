package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/model"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/audit"
)

const (
	adTestIconID     = "01j9z3k4m5n6p7q8r9s0t1v2w3"
	otherAdTestIcon  = "01j9z3k4m5n6p7q8r9s0t1v2w4"
	adTestIconToken  = "upload:" + adTestIconID
	otherIconToken   = "upload:" + otherAdTestIcon
	adminAdTestAlias = "ad-test"
)

func adAdminEngine() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", uint64(1))
		c.Next()
	})
	r.GET("/api/admin/apps/:id/ads", AdminAppAdList)
	r.GET("/api/admin/apps/:id/ads/trash", AdminAppAdTrashList)
	r.POST("/api/admin/apps/:id/ads", AdminAppAdCreate)
	r.POST("/api/admin/apps/:id/ads/:aid/restore", AdminAppAdRestore)
	r.PUT("/api/admin/apps/:id/ads/:aid", AdminAppAdUpdate)
	r.PATCH("/api/admin/apps/:id/ads/:aid/status", AdminAppAdStatus)
	r.DELETE("/api/admin/apps/:id/ads/:aid", AdminAppAdDelete)
	return r
}

func adReq(t *testing.T, r *gin.Engine, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("序列化请求失败: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func seedAdApp(t *testing.T, gdb *gorm.DB, slug string) model.App {
	t.Helper()
	now := time.Now()
	app := model.App{Slug: slug, Name: slug, Status: model.AppStatusEnabled, AllowSelfIssue: true, CreatedAt: now, UpdatedAt: now}
	if err := gdb.Create(&app).Error; err != nil {
		t.Fatalf("建应用失败: %v", err)
	}
	return app
}

func seedAdIcon(t *testing.T, gdb *gorm.DB, id, purpose string) {
	t.Helper()
	now := time.Now()
	row := model.Icon{
		ID: id, Ext: "png", MIME: "image/png", Size: 32, SHA256: id,
		Purpose: purpose, CreatedAt: now,
	}
	if err := gdb.Create(&row).Error; err != nil {
		t.Fatalf("建图标失败: %v", err)
	}
}

func adPayload(over map[string]any) map[string]any {
	p := map[string]any{
		"slot": "home_top_banner", "title": "顶部活动", "image_icon": adTestIconToken,
		"image_width": 1920, "image_height": 300,
		"link_type": "external", "link_url": "https://example.com/campaign",
		"open_mode": "new", "platforms": "all", "sort_order": 5, "enabled": true,
	}
	for k, v := range over {
		p[k] = v
	}
	return p
}

func adURL(appID uint64, tail string) string {
	base := "/api/admin/apps/" + itoa64(appID) + "/ads"
	if tail != "" {
		base += "/" + tail
	}
	return base
}

func itoa64(n uint64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func seedRealAdIcon(t *testing.T, gdb *gorm.DB, appID uint64, iconToken, title string, slot, platforms string, enabled bool, sort int) model.AppAd {
	t.Helper()
	row, err := appsvc.CreateAd(context.Background(), gdb, appID, appsvc.AdInput{
		Slot: slot, Title: title, ImageIcon: iconToken, ImageWidth: 1920, ImageHeight: 300,
		LinkType: "external", LinkURL: "https://example.com/" + title, OpenMode: "new",
		Platforms: platforms, SortOrder: sort,
	}, enabled)
	if err != nil {
		t.Fatalf("建广告失败: %v", err)
	}
	return *row
}

func TestAdminAppAdCRUDAndAudit(t *testing.T) {
	gdb := withAppDB(t)
	app := seedAdApp(t, gdb, adminAdTestAlias)
	seedAdIcon(t, gdb, adTestIconID, "ad_banner")
	seedAdIcon(t, gdb, otherAdTestIcon, "icon")
	eng := adAdminEngine()

	rec := adReq(t, eng, http.MethodPost, adURL(app.ID, ""), adPayload(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("新建应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	env := decodeEnvelope(t, rec.Body.Bytes())
	var item adminAppAdItem
	if err := json.Unmarshal(env.Data, &item); err != nil {
		t.Fatalf("解析新建返回失败: %v", err)
	}
	if item.ID == 0 || item.Title != "顶部活动" || !item.Enabled || item.ImageURL != "/api/icons/u/"+adTestIconID {
		t.Fatalf("新建返回字段不符: %+v", item)
	}

	// PUT 传 enabled=false 不得改写上下架（上下架只走 PATCH）。
	rec = adReq(t, eng, http.MethodPut, adURL(app.ID, itoa64(item.ID)),
		adPayload(map[string]any{"title": "改后标题", "link_type": "internal", "link_url": "/home", "open_mode": "same", "enabled": false}))
	if rec.Code != http.StatusOK {
		t.Fatalf("更新应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var got model.AppAd
	if err := gdb.Where("id = ?", item.ID).First(&got).Error; err != nil {
		t.Fatalf("读回广告失败: %v", err)
	}
	if got.Title != "改后标题" || got.LinkURL != "/home" || got.OpenMode != "same" {
		t.Fatalf("更新字段未落库: %+v", got)
	}
	if !got.Enabled {
		t.Fatal("PUT 不得改写 enabled")
	}

	// PATCH 停用后再启用。
	rec = adReq(t, eng, http.MethodPatch, adURL(app.ID, itoa64(item.ID)+"/status"), map[string]any{"enabled": false})
	if rec.Code != http.StatusOK {
		t.Fatalf("停用应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if err := gdb.Where("id = ?", item.ID).First(&got).Error; err != nil || got.Enabled {
		t.Fatalf("停用未生效: enabled=%v err=%v", got.Enabled, err)
	}
	// 缺 enabled 字段必须 400。
	if rec := adReq(t, eng, http.MethodPatch, adURL(app.ID, itoa64(item.ID)+"/status"), map[string]any{}); rec.Code != http.StatusBadRequest {
		t.Fatalf("缺 enabled 应 400，实际 %d", rec.Code)
	}
	rec = adReq(t, eng, http.MethodPatch, adURL(app.ID, itoa64(item.ID)+"/status"), map[string]any{"enabled": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("启用应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}

	// 删除：软删除（移入回收站）且审计记录完整行。
	rec = adReq(t, eng, http.MethodDelete, adURL(app.ID, itoa64(item.ID)), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("删除应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var cnt int64
	if err := gdb.Model(&model.AppAd{}).Where("id = ?", item.ID).Count(&cnt).Error; err != nil || cnt != 0 {
		t.Fatalf("正常查询应过滤软删行，剩余 %d (%v)", cnt, err)
	}
	var deleted model.AppAd
	if err := gdb.Unscoped().Where("id = ?", item.ID).First(&deleted).Error; err != nil || !deleted.DeletedAt.Valid {
		t.Fatalf("软删行应保留且 deleted_at 非空: err=%v row=%+v", err, deleted)
	}
	var audits []model.AdminAudit
	if err := gdb.Where("action = ?", audit.ActionAppAdDelete).Find(&audits).Error; err != nil || len(audits) != 1 {
		t.Fatalf("删除应写 1 条审计，实际 %d (%v)", len(audits), err)
	}
	if !bytes.Contains([]byte(audits[0].Detail), []byte("改后标题")) {
		t.Fatalf("删除审计未记录完整行: %s", audits[0].Detail)
	}

	// 回收站列表能看到软删行，恢复后回到正常列表并写审计。
	rec = adReq(t, eng, http.MethodGet, adURL(app.ID, "trash"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("回收站列表应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var trash struct {
		Items []adminAppAdItem `json:"items"`
		Total int64            `json:"total"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, rec.Body.Bytes()).Data, &trash); err != nil {
		t.Fatalf("解析回收站失败: %v", err)
	}
	if trash.Total != 1 || len(trash.Items) != 1 || trash.Items[0].ID != item.ID || trash.Items[0].DeletedAt == "" {
		t.Fatalf("回收站应包含已删广告: %+v", trash)
	}
	rec = adReq(t, eng, http.MethodPost, adURL(app.ID, itoa64(item.ID)+"/restore"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("恢复应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if err := gdb.Model(&model.AppAd{}).Where("id = ?", item.ID).Count(&cnt).Error; err != nil || cnt != 1 {
		t.Fatalf("恢复后应重新出现在正常列表，剩余 %d (%v)", cnt, err)
	}
	if err := gdb.Model(&model.AdminAudit{}).Where("action = ?", audit.ActionAppAdRestore).Count(&cnt).Error; err != nil || cnt != 1 {
		t.Fatalf("恢复应写 1 条审计，实际 %d (%v)", cnt, err)
	}

	// 再次删除后重复删除返回 app_ad_not_found。
	rec = adReq(t, eng, http.MethodDelete, adURL(app.ID, itoa64(item.ID)), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("再次删除应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	rec = adReq(t, eng, http.MethodDelete, adURL(app.ID, itoa64(item.ID)), nil)
	if rec.Code != http.StatusNotFound || decodeEnvelope(t, rec.Body.Bytes()).ErrorCode != "app_ad_not_found" {
		t.Fatalf("重复删除应 404 app_ad_not_found，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAdminAppAdRestoreConflictAndCrossApp(t *testing.T) {
	gdb := withAppDB(t)
	appA := seedAdApp(t, gdb, adminAdTestAlias)
	appB := seedAdApp(t, gdb, "ad-test-b")
	seedAdIcon(t, gdb, adTestIconID, "ad_banner")
	eng := adAdminEngine()

	first := seedRealAdIcon(t, gdb, appA.ID, adTestIconToken, "网页通栏", "home_top_banner", "web", true, 1)
	if rec := adReq(t, eng, http.MethodDelete, adURL(appA.ID, itoa64(first.ID)), nil); rec.Code != http.StatusOK {
		t.Fatalf("删除应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 跨应用恢复必须按 app_id 隔离并保持软删。
	rec := adReq(t, eng, http.MethodPost, adURL(appB.ID, itoa64(first.ID)+"/restore"), nil)
	if rec.Code != http.StatusNotFound || decodeEnvelope(t, rec.Body.Bytes()).ErrorCode != "app_ad_not_found" {
		t.Fatalf("跨应用恢复应 404 app_ad_not_found，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var still model.AppAd
	if err := gdb.Unscoped().Where("id = ?", first.ID).First(&still).Error; err != nil || !still.DeletedAt.Valid {
		t.Fatalf("跨应用恢复不得改变原应用软删行: err=%v row=%+v", err, still)
	}
	// 删除后另一条同平台顶部通栏可创建；恢复旧启用通栏时应因冲突拒绝且仍留在回收站。
	seedRealAdIcon(t, gdb, appA.ID, adTestIconToken, "新网页通栏", "home_top_banner", "web", true, 2)
	rec = adReq(t, eng, http.MethodPost, adURL(appA.ID, itoa64(first.ID)+"/restore"), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("冲突时恢复应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if err := gdb.Unscoped().Where("id = ?", first.ID).First(&still).Error; err != nil || !still.DeletedAt.Valid {
		t.Fatalf("冲突拒绝后应仍保持软删: err=%v row=%+v", err, still)
	}
}

func TestAdminAppAdTopBannerPlatformConflict(t *testing.T) {
	gdb := withAppDB(t)
	app := seedAdApp(t, gdb, adminAdTestAlias)
	seedAdIcon(t, gdb, adTestIconID, "ad_banner")
	eng := adAdminEngine()

	web := seedRealAdIcon(t, gdb, app.ID, adTestIconToken, "网页通栏", "home_top_banner", "web", true, 1)
	// desktop 与 web 无交集：允许同时启用。
	desktop := seedRealAdIcon(t, gdb, app.ID, adTestIconToken, "桌面通栏", "home_top_banner", "desktop", true, 2)
	// all 与 web/desktop 重叠：拒绝。
	rec := adReq(t, eng, http.MethodPost, adURL(app.ID, ""), adPayload(map[string]any{"title": "全平台通栏", "platforms": "all"}))
	if rec.Code != http.StatusBadRequest || decodeEnvelope(t, rec.Body.Bytes()).ErrorCode != "invalid_param" {
		t.Fatalf("all 冲突应 400 invalid_param，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// web 冲突（即使停用创建后再启用也一样）：直接创建 web 也拒。
	rec = adReq(t, eng, http.MethodPost, adURL(app.ID, ""), adPayload(map[string]any{"title": "再来网页", "platforms": "web"}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("web 冲突应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 停用态创建的 all 不冲突，但启用时冲突拦截。
	rec = adReq(t, eng, http.MethodPost, adURL(app.ID, ""), adPayload(map[string]any{"title": "停用全平台", "platforms": "all", "enabled": false}))
	if rec.Code != http.StatusOK {
		t.Fatalf("停用态创建应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	allID := struct {
		ID uint64 `json:"id"`
	}{}
	if err := json.Unmarshal(decodeEnvelope(t, rec.Body.Bytes()).Data, &allID); err != nil {
		t.Fatalf("解析新建 id 失败: %v", err)
	}
	rec = adReq(t, eng, http.MethodPatch, adURL(app.ID, itoa64(allID.ID)+"/status"), map[string]any{"enabled": true})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("停用全平台启用应因冲突 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 停用 web 但 desktop 仍启用：all 仍冲突。
	if rec := adReq(t, eng, http.MethodPatch, adURL(app.ID, itoa64(web.ID)+"/status"), map[string]any{"enabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("停用 web 应 200，实际 %d", rec.Code)
	}
	if rec := adReq(t, eng, http.MethodPatch, adURL(app.ID, itoa64(allID.ID)+"/status"), map[string]any{"enabled": true}); rec.Code != http.StatusBadRequest {
		t.Fatalf("desktop 仍启用时 all 应冲突 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// web 与 desktop 都停用后，all 可启用。
	if rec := adReq(t, eng, http.MethodPatch, adURL(app.ID, itoa64(desktop.ID)+"/status"), map[string]any{"enabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("停用 desktop 应 200，实际 %d", rec.Code)
	}
	if rec := adReq(t, eng, http.MethodPatch, adURL(app.ID, itoa64(allID.ID)+"/status"), map[string]any{"enabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("web/desktop 都停用后 all 启用应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 卡片位不受通栏冲突约束。
	rec = adReq(t, eng, http.MethodPost, adURL(app.ID, ""), adPayload(map[string]any{
		"slot": "home_create_cards", "title": "卡片", "platforms": "all", "image_width": 300, "image_height": 600,
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("卡片位不应参与通栏冲突，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAdminAppAdValidationCrossAppAndList(t *testing.T) {
	gdb := withAppDB(t)
	appA := seedAdApp(t, gdb, adminAdTestAlias)
	appB := seedAdApp(t, gdb, "ad-test-b")
	seedAdIcon(t, gdb, adTestIconID, "ad_banner")
	seedAdIcon(t, gdb, otherAdTestIcon, "icon")
	eng := adAdminEngine()

	// 用途不是 ad_banner 的图片必须拒绝。
	rec := adReq(t, eng, http.MethodPost, adURL(appA.ID, ""), adPayload(map[string]any{"image_icon": otherIconToken}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("图标用途不符应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 内置图标令牌不可作为广告图。
	rec = adReq(t, eng, http.MethodPost, adURL(appA.ID, ""), adPayload(map[string]any{"image_icon": "builtin:openai-gpt"}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("内置图标应 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 任意图片比例/尺寸均允许保存（不替管理员做内容判断）；用停用态避免影响后续公开面断言。
	rec = adReq(t, eng, http.MethodPost, adURL(appA.ID, ""), adPayload(map[string]any{
		"title": "任意比例通栏", "enabled": false, "image_width": 100, "image_height": 100,
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("任意比例通栏应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var ratioItem adminAppAdItem
	if err := json.Unmarshal(decodeEnvelope(t, rec.Body.Bytes()).Data, &ratioItem); err != nil {
		t.Fatalf("解析任意比例通栏返回失败: %v", err)
	}
	if ratioItem.ImageWidth != 100 || ratioItem.ImageHeight != 100 {
		t.Fatalf("宽高应原样保留，实际 %dx%d", ratioItem.ImageWidth, ratioItem.ImageHeight)
	}
	// 非法 slot 过滤。
	rec = adReq(t, eng, http.MethodGet, adURL(appA.ID, "")+"?slot=bad", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 slot 过滤应 400，实际 %d", rec.Code)
	}
	// 未知应用 404 app_not_found。
	rec = adReq(t, eng, http.MethodGet, adURL(999999, ""), nil)
	if rec.Code != http.StatusNotFound || decodeEnvelope(t, rec.Body.Bytes()).ErrorCode != "app_not_found" {
		t.Fatalf("未知应用应 404 app_not_found，实际 %d: %s", rec.Code, rec.Body.String())
	}

	// 建 3 条广告（2 通栏停用、1 卡片启用）后测列表过滤与排序、公开面只下发启用项。
	topA := seedRealAdIcon(t, gdb, appA.ID, adTestIconToken, "通栏A", "home_top_banner", "all", false, 9)
	_ = seedRealAdIcon(t, gdb, appA.ID, adTestIconToken, "卡片B", "home_create_cards", "web", true, 2)
	_ = seedRealAdIcon(t, gdb, appA.ID, adTestIconToken, "卡片C", "home_create_cards", "web", true, 1)

	rec = adReq(t, eng, http.MethodGet, adURL(appA.ID, "")+"?slot=home_create_cards&page=1&page_size=1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("列表应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var list struct {
		Items []adminAppAdItem `json:"items"`
		Total int64            `json:"total"`
	}
	if err := json.Unmarshal(decodeEnvelope(t, rec.Body.Bytes()).Data, &list); err != nil {
		t.Fatalf("解析列表失败: %v", err)
	}
	if list.Total != 2 || len(list.Items) != 1 || list.Items[0].Title != "卡片C" {
		t.Fatalf("列表排序/分页不符: total=%d items=%+v", list.Total, list.Items)
	}

	ads, err := appsvc.AdsOf(context.Background(), gdb, appA.ID, func(token string) string { return "/api/icons/u/" + token[len("upload:"):] })
	if err != nil {
		t.Fatalf("公开 ads 组装失败: %v", err)
	}
	if len(ads.Ads) != 2 || ads.Ads[0].Title != "卡片C" || ads.Ads[1].Title != "卡片B" {
		t.Fatalf("公开面应只下发启用项且按排序，实际 %+v", ads.Ads)
	}
	if ads.Ads[0].ImageURL != "/api/icons/u/"+adTestIconID {
		t.Fatalf("公开面 image_url 不符: %q", ads.Ads[0].ImageURL)
	}

	// 跨应用隔离：appB 操作 appA 的广告必须 404 app_ad_not_found。
	rec = adReq(t, eng, http.MethodPut, adURL(appB.ID, itoa64(topA.ID)), adPayload(map[string]any{"title": "越权改"}))
	if rec.Code != http.StatusNotFound || decodeEnvelope(t, rec.Body.Bytes()).ErrorCode != "app_ad_not_found" {
		t.Fatalf("跨应用更新应 404 app_ad_not_found，实际 %d: %s", rec.Code, rec.Body.String())
	}
	rec = adReq(t, eng, http.MethodDelete, adURL(appB.ID, itoa64(topA.ID)), nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("跨应用删除应 404，实际 %d: %s", rec.Code, rec.Body.String())
	}
	var still int64
	if err := gdb.Model(&model.AppAd{}).Where("id = ? AND app_id = ?", topA.ID, appA.ID).Count(&still).Error; err != nil || still != 1 {
		t.Fatalf("跨应用删除不得影响原应用广告，剩余 %d (%v)", still, err)
	}
	// 路径参数非法。
	rec = adReq(t, eng, http.MethodPut, adURL(appA.ID, "not-a-number"), adPayload(nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 aid 应 400，实际 %d", rec.Code)
	}
}
