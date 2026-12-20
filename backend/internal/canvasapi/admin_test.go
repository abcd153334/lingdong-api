package canvasapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

const adminCanvasTestSchema = "ld_test_canvas_admin"

func adminCanvasTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("LD_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + adminCanvasTestSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if containsQuery(dsn) {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+adminCanvasTestSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.App{}, &model.CanvasProject{}, &model.CanvasLocalModel{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + adminCanvasTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func callAdminCanvas(t *testing.T, handler gin.HandlerFunc, method, path string, params gin.Params, body any) *httptest.ResponseRecorder {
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
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	c.Params = params
	c.Set("user_id", uint64(1))
	handler(c)
	return rec
}

// 应用作用域的云项目/本地模型管理端点必须校验应用存在；不存在统一 app_not_found，
// 非法筛选参数回 invalid_param（不再静默忽略）。
func TestAdminCanvasAppScopeValidation(t *testing.T) {
	gdb := adminCanvasTestDB(t)
	now := time.Now()
	app := model.App{Slug: "admin-scope", Name: "作用域应用", Status: model.AppStatusEnabled, AllowSelfIssue: true, CreatedAt: now, UpdatedAt: now}
	if err := gdb.Create(&app).Error; err != nil {
		t.Fatalf("建应用失败: %v", err)
	}
	goodID := gin.Params{{Key: "id", Value: strconv.FormatUint(app.ID, 10)}}
	missingID := gin.Params{{Key: "id", Value: "99999999"}}

	if rec := callAdminCanvas(t, adminListProjects, http.MethodGet, "/api/admin/apps/1/projects", goodID, nil); rec.Code != http.StatusOK {
		t.Fatalf("存在应用应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	for name, handler := range map[string]gin.HandlerFunc{
		"projects":     adminListProjects,
		"projectsStat": adminProjectStats,
		"localModels":  adminLocalModels,
	} {
		rec := callAdminCanvas(t, handler, http.MethodGet, "/api/admin/apps/99999999/x", missingID, nil)
		if rec.Code != http.StatusNotFound || !bytes.Contains(rec.Body.Bytes(), []byte("app_not_found")) {
			t.Fatalf("%s 未知应用应 404 app_not_found，实际 %d: %s", name, rec.Code, rec.Body.String())
		}
	}
	badFilter := gin.Params{{Key: "id", Value: strconv.FormatUint(app.ID, 10)}}
	rec := callAdminCanvas(t, adminListProjects, http.MethodGet, "/api/admin/apps/1/projects?status=bad", badFilter, nil)
	if rec.Code != http.StatusBadRequest || !bytes.Contains(rec.Body.Bytes(), []byte("invalid_param")) {
		t.Fatalf("非法 status 筛选应 400 invalid_param，实际 %d: %s", rec.Code, rec.Body.String())
	}
}
