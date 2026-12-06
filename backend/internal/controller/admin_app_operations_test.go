package controller

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
	"lingdong-api/internal/service/audit"
)

func setOpsCfg(t *testing.T, discount map[string]int64, tiers map[string]any) {
	t.Helper()
	set := func(key string, v any) {
		raw, _ := json.Marshal(v)
		conf.System().Set(key, raw)
	}
	set("group_discount", discount)
	set("group_tiers", tiers)
	t.Cleanup(func() {
		set("group_tiers", map[string]any{"groups": map[string]any{
			"default": map[string]any{"threshold": 0, "auto": true},
		}})
	})
}

func activeOpsTiers() map[string]any {
	return map[string]any{"groups": map[string]any{
		"default": map[string]any{"threshold": 0, "auto": true},
		"vip":     map[string]any{"threshold": 100_000_000, "auto": true},
	}}
}

func callAdminApp(t *testing.T, handler gin.HandlerFunc, method string, appID uint64, body any) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var buf bytes.Buffer
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求体失败: %v", err)
		}
		buf.Write(b)
	}
	req := httptest.NewRequest(method, "/api/admin/apps/1/operations", &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	c.Set("user_id", uint64(1))
	c.Params = gin.Params{{Key: "id", Value: strconv.FormatUint(appID, 10)}}
	handler(c)
	return rec
}

func TestAdminAppOperationsSaveGroup(t *testing.T) {
	gdb := withAppDB(t)
	setOpsCfg(t,
		map[string]int64{"default": 1_000_000, "vip": 900_000},
		activeOpsTiers(),
	)
	a := &model.App{Slug: "default", Name: "默认应用", Status: model.AppStatusEnabled, AllowSelfIssue: true}
	if err := gdb.Create(a).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}

	rec := callAdminApp(t, AdminAppOperationsUpdate, http.MethodPut, a.ID, map[string]any{
		"mode": "group", "min_group": "vip",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("保存应成功，实际 %d: %s", rec.Code, rec.Body.String())
	}

	var row model.App
	if err := gdb.First(&row, a.ID).Error; err != nil {
		t.Fatalf("读回应用失败: %v", err)
	}
	if row.LocalModelsMode != "group" || row.LocalModelsMinGroup != "vip" {
		t.Fatalf("落库值不符: %q/%q", row.LocalModelsMode, row.LocalModelsMinGroup)
	}
	var n int64
	if err := gdb.Model(&model.AdminAudit{}).
		Where("action = ? AND target_id = ?", audit.ActionAppOperationsUpdate, strconv.FormatUint(a.ID, 10)).
		Count(&n).Error; err != nil {
		t.Fatalf("查询审计失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("应写 1 条运营配置审计，实际 %d", n)
	}
}

func TestAdminAppOperationsRejectsInvalid(t *testing.T) {
	gdb := withAppDB(t)
	setOpsCfg(t,
		map[string]int64{"default": 1_000_000, "vip": 900_000},
		activeOpsTiers(),
	)
	a := &model.App{Slug: "default", Name: "默认应用", Status: model.AppStatusEnabled, AllowSelfIssue: true}
	if err := gdb.Create(a).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}

	cases := []map[string]any{
		{"mode": "oops"},
		{"mode": "group", "min_group": ""},
		{"mode": "group", "min_group": "default"},
		{"mode": "group", "min_group": "nope"},
	}
	for _, body := range cases {
		rec := callAdminApp(t, AdminAppOperationsUpdate, http.MethodPut, a.ID, body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%v 应回 400，实际 %d: %s", body, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminAppOperationsGroupRequiresUpgradeEnabled(t *testing.T) {
	gdb := withAppDB(t)
	setOpsCfg(t,
		map[string]int64{"default": 1_000_000},
		map[string]any{"groups": map[string]any{
			"default": map[string]any{"threshold": 0, "auto": true},
		}},
	)
	a := &model.App{Slug: "default", Name: "默认应用", Status: model.AppStatusEnabled, AllowSelfIssue: true}
	if err := gdb.Create(a).Error; err != nil {
		t.Fatalf("创建应用失败: %v", err)
	}

	rec := callAdminApp(t, AdminAppOperationsUpdate, http.MethodPut, a.ID, map[string]any{
		"mode": "group", "min_group": "vip",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("分组升级未启用时应回 400，实际 %d: %s", rec.Code, rec.Body.String())
	}
}
