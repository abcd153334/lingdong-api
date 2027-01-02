package canvasapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/storage"
)

// ---------- 纯函数用例（无 DB） ----------

// 注册期：静态段（remove / batch / groups）与通配段（:id）同层共存不得 panic，且路由齐全。
func TestMediaLibraryRoutesRegister(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	registerMediaLibrary(r.Group("/api/canvas"))
	got := map[string]bool{}
	for _, route := range r.Routes() {
		got[route.Method+" "+route.Path] = true
	}
	for _, want := range []string{
		"GET /api/canvas/media-library",
		"POST /api/canvas/media-library",
		"POST /api/canvas/media-library/remove",
		"POST /api/canvas/media-library/batch",
		"GET /api/canvas/media-library/archive",
		"GET /api/canvas/media-library/groups",
		"POST /api/canvas/media-library/groups",
		"POST /api/canvas/media-library/groups/reorder",
		"PATCH /api/canvas/media-library/groups/:id",
		"DELETE /api/canvas/media-library/groups/:id",
		"GET /api/canvas/media-library/:id",
		"PATCH /api/canvas/media-library/:id",
		"GET /api/canvas/media-library/:id/content",
		"HEAD /api/canvas/media-library/:id/content",
	} {
		if !got[want] {
			t.Fatalf("缺少路由 %s：%v", want, got)
		}
	}
}

// P2 的 groups / batch（含 groups/reorder 与 groups/:id 子层）：
// 两种注册顺序都必须能注册，且静态段优先于通配段（否则 `GET /media-library/groups` 会落进 `:id`）。
func TestMediaLibraryStaticAndWildcardCoexist(t *testing.T) {
	gin.SetMode(gin.TestMode)
	noop := func(*gin.Context) {}

	staticFirst := gin.New()
	g1 := staticFirst.Group("/media-library")
	g1.GET("/groups", noop)
	g1.POST("/groups", noop)
	g1.POST("/groups/reorder", noop)
	g1.PATCH("/groups/:id", noop)
	g1.DELETE("/groups/:id", noop)
	g1.POST("/batch", noop)
	g1.POST("/remove", noop)
	g1.GET("/:id", noop)
	g1.PATCH("/:id", noop)
	g1.GET("/:id/content", noop)

	wildcardFirst := gin.New()
	g2 := wildcardFirst.Group("/media-library")
	g2.GET("/:id", noop)
	g2.PATCH("/:id", noop)
	g2.GET("/:id/content", noop)
	g2.GET("/groups", noop)
	g2.POST("/groups", noop)
	g2.POST("/groups/reorder", noop)
	g2.PATCH("/groups/:id", noop)
	g2.DELETE("/groups/:id", noop)
	g2.POST("/batch", noop)
	g2.POST("/remove", noop)

	for name, r := range map[string]*gin.Engine{"静态先注册": staticFirst, "通配先注册": wildcardFirst} {
		hit := ""
		r.GET("/probe/groups", func(c *gin.Context) { hit = "groups" })
		r.GET("/probe/:id", func(c *gin.Context) { hit = "id:" + c.Param("id") })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/probe/groups", nil))
		if hit != "groups" {
			t.Fatalf("%s：静态段必须优先于通配段，实际命中 %q", name, hit)
		}
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/probe/01ABC", nil))
		if hit != "id:01ABC" {
			t.Fatalf("%s：非静态段必须落进通配段，实际命中 %q", name, hit)
		}
	}
}

func mediaQueryContext(raw string) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/media-library?"+raw, nil)
	return c
}

func TestParseMediaListQuery(t *testing.T) {
	if _, ok := parseMediaListQuery(mediaQueryContext("group_id=g1&ungrouped=1")); ok {
		t.Fatal("group_id 与 ungrouped 互斥，必须拒绝")
	}
	f, ok := parseMediaListQuery(mediaQueryContext(
		"page=0&page_size=500&search=%20%20&sort=name&type=image"))
	if !ok {
		t.Fatal("合法查询不应被拒")
	}
	if f.Page != 1 || f.PageSize != mediaMaxPageSize {
		t.Fatalf("分页归一错误：page=%d page_size=%d", f.Page, f.PageSize)
	}
	if f.Search != "" {
		t.Fatalf("纯空白 search 必须忽略：%q", f.Search)
	}
	if f.Sort != "name" || f.Type != "image" {
		t.Fatalf("sort/type 透传错误：%+v", f)
	}

	f, ok = parseMediaListQuery(mediaQueryContext("ungrouped=1"))
	if !ok || !f.Ungrouped || f.PageSize != mediaDefaultPageSize {
		t.Fatalf("ungrouped 与默认分页错误：%+v ok=%v", f, ok)
	}
	if _, ok := parseMediaListQuery(mediaQueryContext("page=abc&page_size=-3")); !ok {
		t.Fatal("非法数字必须回落默认值而不是拒绝")
	}
	f, _ = parseMediaListQuery(mediaQueryContext("page=abc&page_size=-3"))
	if f.Page != 1 || f.PageSize != mediaDefaultPageSize {
		t.Fatalf("非法数字回落错误：page=%d page_size=%d", f.Page, f.PageSize)
	}
}

func TestMediaOrderByStable(t *testing.T) {
	cases := map[string]string{
		"":          "i.created_at DESC, i.id DESC",
		"createdAt": "i.created_at DESC, i.id DESC",
		"name":      "i.name ASC, i.id ASC",
		"size":      "f.size_bytes DESC, i.id DESC",
		"未知":        "i.created_at DESC, i.id DESC",
	}
	for sort, want := range cases {
		if got := mediaOrderBy(sort); got != want {
			t.Fatalf("mediaOrderBy(%q)=%q want %q", sort, got, want)
		}
	}
}

func TestMediaTypeOf(t *testing.T) {
	mediaSnapshotSystem(t)
	raw, err := json.Marshal(uploadcfg.Defaults())
	if err != nil {
		t.Fatalf("序列化 uploads 配置失败: %v", err)
	}
	conf.System().Set("uploads", raw)
	cases := map[string]string{
		"a.png":  mediaTypeImage,
		"b.mp3":  mediaTypeAudio,
		"c.mp4":  mediaTypeVideo,
		"d.pdf":  mediaTypeDocument,
		"e.txt":  mediaTypeDocument,
		"f.csv":  mediaTypeDocument,
		"h.json": mediaTypeDocument,
		"i.md":   mediaTypeDocument,
		"j.doc":  mediaTypeDocument,
		"k.docx": mediaTypeDocument,
		"l.xls":  mediaTypeDocument,
		"m.xlsx": mediaTypeDocument,
		"n.ppt":  mediaTypeDocument,
		"o.pptx": mediaTypeDocument,
		"p.odt":  mediaTypeDocument,
		"q.rtf":  mediaTypeDocument,
		"g.exe":  mediaTypeOther,
		"noext":  mediaTypeOther,
		"A.PNG":  mediaTypeImage,
		"x.jpeg": mediaTypeImage,
	}
	for filename, want := range cases {
		if got := mediaTypeOf(filename); got != want {
			t.Fatalf("mediaTypeOf(%q)=%q want %q", filename, got, want)
		}
	}
}

func TestMediaNameAndOriginValidation(t *testing.T) {
	if name, ok := normalizeMediaName("  片头  "); !ok || name != "片头" {
		t.Fatalf("合法显示名应 trim 后通过：%q ok=%v", name, ok)
	}
	if _, ok := normalizeMediaName(strings.Repeat("字", mediaNameMaxRunes)); !ok {
		t.Fatal("恰好 255 个字符不应被拒")
	}
	for _, bad := range []string{"", "  ", strings.Repeat("字", mediaNameMaxRunes+1)} {
		if _, ok := normalizeMediaName(bad); ok {
			t.Fatalf("%q（空名/超长名）必须被拒", bad)
		}
	}
	for _, origin := range []string{mediaOriginUpload, mediaOriginCanvas, mediaOriginGlobalAsset} {
		if !mediaOriginValid(origin) {
			t.Fatalf("origin %q 应合法", origin)
		}
	}
	for _, origin := range []string{"", "local", "UPLOAD"} {
		if mediaOriginValid(origin) {
			t.Fatalf("origin %q 应被拒", origin)
		}
	}
}

// ---------- 数据库集成用例（需 LD_TEST_DSN；未设置则跳过） ----------

const mediaTestSchema = "ld_test_media_library"

// mediaTestDB 建独立 schema 并迁移素材库相关表。
func mediaTestDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + mediaTestSchema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+mediaTestSchema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.User{}, &model.LongTermFile{},
		&model.CanvasMediaGroup{}, &model.CanvasMediaItem{},
		&model.CanvasMediaPendingDelete{},
		&model.CanvasProject{}, &model.ProjectMember{}, &model.Blob{}, &model.ProjectUploadPending{}, &model.WorkspacePath{},
		&model.ProjectOutput{}, &model.ProjectChatMessage{}, &model.DocSnapshot{}, &model.DocUpdate{},
		&model.TaskOutbox{}, &model.Upload{}, &model.File{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + mediaTestSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

// mediaLocalStorageCfg 是「显式写本地磁盘」的最小 storage 配置（缺 active 时写路径会拒绝）。
const mediaLocalStorageCfg = `{"active":"none","channels":{"none":{}}}`

func mediaSnapshotSystem(t *testing.T) {
	t.Helper()
	prev := conf.System().All()
	t.Cleanup(func() { conf.System().Reload(prev) })
}

// mediaTestSetup 准备 DB、本地存储与配置（默认分组分配 10MB / 30 天长期存储）。
func mediaTestSetup(t *testing.T) *gorm.DB {
	t.Helper()
	gdb := mediaTestDB(t)
	t.Setenv("STORAGE_DIR", t.TempDir())
	conf.Load()
	mediaSnapshotSystem(t)
	conf.System().Set("storage", json.RawMessage(mediaLocalStorageCfg))
	raw, err := json.Marshal(uploadcfg.Defaults())
	if err != nil {
		t.Fatalf("序列化 uploads 配置失败: %v", err)
	}
	conf.System().Set("uploads", raw)
	conf.System().Set("group_discount", json.RawMessage(
		`{"default":{"discount":1000000,"storage_mb":10,"retention_days":30}}`))
	return gdb
}

func mediaSeedUser(t *testing.T, gdb *gorm.DB) uint64 {
	t.Helper()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	u := &model.User{Username: "ml" + suffix, PasswordHash: "x", Group: "default", AffCode: "aff" + suffix}
	if err := gdb.Create(u).Error; err != nil {
		t.Fatalf("造测试用户失败: %v", err)
	}
	return u.ID
}

func mediaSeedGroup(t *testing.T, gdb *gorm.DB, uid uint64, name string) string {
	t.Helper()
	g := &model.CanvasMediaGroup{ID: ulid.New(), UserID: uid, Name: name}
	if err := gdb.Create(g).Error; err != nil {
		t.Fatalf("造分组失败: %v", err)
	}
	return g.ID
}

func mediaTestEngine(uid uint64) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/api/canvas", func(c *gin.Context) {
		c.Set("user_id", uid)
		c.Next()
	})
	registerMediaLibrary(g)
	return r
}

func mediaDo(r *gin.Engine, method, path, contentType string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func mediaDecode(t *testing.T, w *httptest.ResponseRecorder, out any) {
	t.Helper()
	var env struct {
		Code      int             `json:"code"`
		Message   string          `json:"message"`
		ErrorCode string          `json:"error_code"`
		Data      json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是 JSON：%s（%v）", w.Body.String(), err)
	}
	if env.Code != 0 {
		t.Fatalf("期望成功，得到 code=%d error_code=%s message=%s", env.Code, env.ErrorCode, env.Message)
	}
	if out != nil {
		if err := json.Unmarshal(env.Data, out); err != nil {
			t.Fatalf("解析 data 失败：%v（%s）", err, env.Data)
		}
	}
}

func mediaFail(t *testing.T, w *httptest.ResponseRecorder, status int, errorCode string) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("状态码=%d 期望 %d：%s", w.Code, status, w.Body.String())
	}
	var env struct {
		ErrorCode string `json:"error_code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	if errorCode != "" && env.ErrorCode != errorCode {
		t.Fatalf("error_code=%q 期望 %q：%s", env.ErrorCode, errorCode, w.Body.String())
	}
}

func mediaMultipart(t *testing.T, fields map[string]string, filename string, content []byte) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			t.Fatalf("写表单字段失败: %v", err)
		}
	}
	fw, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("建文件段失败: %v", err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatalf("写文件内容失败: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("关闭表单失败: %v", err)
	}
	return &buf, w.FormDataContentType()
}

func mediaUploadRaw(t *testing.T, r *gin.Engine, fields map[string]string, filename string, content []byte) *httptest.ResponseRecorder {
	t.Helper()
	body, ct := mediaMultipart(t, fields, filename, content)
	return mediaDo(r, http.MethodPost, "/api/canvas/media-library", ct, body)
}

func mediaUpload(t *testing.T, r *gin.Engine, fields map[string]string, filename string, content []byte) mediaItemWire {
	t.Helper()
	w := mediaUploadRaw(t, r, fields, filename, content)
	if w.Code != http.StatusOK {
		t.Fatalf("上传失败：%d %s", w.Code, w.Body.String())
	}
	var item mediaItemWire
	mediaDecode(t, w, &item)
	return item
}

func mediaPatch(t *testing.T, r *gin.Engine, id string, body map[string]any) mediaItemWire {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("序列化 patch 失败: %v", err)
	}
	w := mediaDo(r, http.MethodPatch, "/api/canvas/media-library/"+id, "application/json", bytes.NewReader(raw))
	if w.Code != http.StatusOK {
		t.Fatalf("更新失败：%d %s", w.Code, w.Body.String())
	}
	var item mediaItemWire
	mediaDecode(t, w, &item)
	return item
}

func mediaList(t *testing.T, r *gin.Engine, query string) mediaListWire {
	t.Helper()
	w := mediaDo(r, http.MethodGet, "/api/canvas/media-library?"+query, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("列表失败：%d %s", w.Code, w.Body.String())
	}
	var page mediaListWire
	mediaDecode(t, w, &page)
	return page
}

func mediaNames(page mediaListWire) []string {
	out := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		out = append(out, item.Name)
	}
	return out
}

func mediaPNG(n int) []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0x33}, n)...)
}

func mediaMP4() []byte {
	return append([]byte{0, 0, 0, 0x20}, []byte("ftypisom")...)
}

// 上传 → 详情 → 更新 → 硬删：删除后对象、长期文件行、素材行都必须不存在。
func TestMediaLibraryUploadPatchRemove(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)
	ctx := context.Background()
	groupID := mediaSeedGroup(t, gdb, uid, "分组")

	item := mediaUpload(t, r, map[string]string{"name": "  图一  "}, "one.png", mediaPNG(64))
	if item.Type != mediaTypeImage || item.Mime != "image/png" || item.Name != "图一" {
		t.Fatalf("上传线形状不符：%+v", item)
	}
	if item.SizeBytes != int64(len(mediaPNG(64))) || item.GroupID != nil {
		t.Fatalf("上传线形状不符：%+v", item)
	}
	if item.ExpiresAt != nil || item.CreatedAt.IsZero() {
		t.Fatalf("永久素材不得下发 expires_at，且 created_at 必须下发：%+v", item)
	}

	var row model.CanvasMediaItem
	if err := gdb.Where("id = ? AND user_id = ?", item.ID, uid).Take(&row).Error; err != nil {
		t.Fatalf("素材行未落库: %v", err)
	}
	if row.LongTermFileID == "" || row.Origin != mediaOriginUpload || row.Type != mediaTypeImage {
		t.Fatalf("素材行字段不符：%+v", row)
	}
	var file model.LongTermFile
	if err := gdb.Where("id = ?", row.LongTermFileID).Take(&file).Error; err != nil {
		t.Fatalf("长期文件行未落库: %v", err)
	}
	if !model.IsPermanentExpiresAt(file.ExpiresAt) {
		t.Fatalf("素材库长期文件应永久保存，实际 expires_at=%v", file.ExpiresAt)
	}
	ref := storage.Ref{Backend: file.StorageBackend, Bucket: file.StorageBucket, Key: file.StorageKey}
	body, _, err := storage.OpenRef(ctx, ref)
	if err != nil {
		t.Fatalf("对象未落存储: %v", err)
	}
	_ = body.Close()

	// 详情
	w := mediaDo(r, http.MethodGet, "/api/canvas/media-library/"+item.ID, "", nil)
	var got mediaItemWire
	mediaDecode(t, w, &got)
	if got.ID != item.ID || got.Mime != item.Mime {
		t.Fatalf("详情与上传不一致：%+v", got)
	}

	// 更新：改名 + 入组
	updated := mediaPatch(t, r, item.ID, map[string]any{
		"name": "改名后", "group_id": groupID,
	})
	if updated.Name != "改名后" || updated.GroupID == nil || *updated.GroupID != groupID {
		t.Fatalf("更新未生效：%+v", updated)
	}

	// 显式 null = 移出分组
	updated = mediaPatch(t, r, item.ID, map[string]any{"group_id": nil})
	if updated.GroupID != nil {
		t.Fatalf("移出分组未生效：%+v", updated)
	}

	// 硬删
	w = mediaDo(r, http.MethodPost, "/api/canvas/media-library/remove", "application/json",
		strings.NewReader(`{"ids":["`+item.ID+`"]}`))
	var removed mediaOpResultsWire
	mediaDecode(t, w, &removed)
	if len(removed.Results) != 1 || !removed.Results[0].OK || removed.Results[0].ID != item.ID {
		t.Fatalf("删除结果不符：%+v", removed.Results)
	}

	var n int64
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", item.ID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("素材行应被删除：n=%d err=%v", n, err)
	}
	if err := gdb.Model(&model.LongTermFile{}).Where("id = ?", row.LongTermFileID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("长期文件行应被删除：n=%d err=%v", n, err)
	}
	if _, _, err := storage.OpenRef(ctx, ref); !errors.Is(err, storage.ErrObjectNotFound) {
		t.Fatalf("对象应已删除，实际 err=%v", err)
	}

	// 幂等：再删一次仍是 ok
	w = mediaDo(r, http.MethodPost, "/api/canvas/media-library/remove", "application/json",
		strings.NewReader(`{"ids":["`+item.ID+`"]}`))
	mediaDecode(t, w, &removed)
	if len(removed.Results) != 1 || !removed.Results[0].OK {
		t.Fatalf("重复删除必须幂等成功：%+v", removed.Results)
	}
}

// 列表：类型/分组/未分组/搜索/稳定排序/分页 + 到期过滤 + 越权。
func TestMediaLibraryListFilters(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	other := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)
	groupID := mediaSeedGroup(t, gdb, uid, "分组A")

	img := mediaUpload(t, r, map[string]string{"name": "B图"}, "b.png", mediaPNG(200))
	txt := mediaUpload(t, r, map[string]string{"name": "A文本"}, "a.txt", []byte("hello media library"))
	vid := mediaUpload(t, r, map[string]string{"name": "C视频", "group_id": groupID}, "c.mp4", mediaMP4())

	// 他人的素材不得出现在列表里。
	otherEngine := mediaTestEngine(other)
	mediaUpload(t, otherEngine, map[string]string{"name": "他人"}, "x.png", mediaPNG(32))

	// 稳定排序：把两条素材的 created_at 拉成同一个时刻，第二键必须是 id。
	same := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id IN ?", []string{img.ID, txt.ID}).
		Update("created_at", same).Error; err != nil {
		t.Fatalf("改 created_at 失败: %v", err)
	}
	wantFirst, wantSecond := img.ID, txt.ID
	if img.ID < txt.ID {
		wantFirst, wantSecond = txt.ID, img.ID
	}

	page := mediaList(t, r, "")
	if page.Total != 3 || len(page.Items) != 3 {
		t.Fatalf("全量列表不符：total=%d items=%d", page.Total, len(page.Items))
	}
	if page.Page != 1 || page.PageSize != mediaDefaultPageSize {
		t.Fatalf("分页默认值不符：%+v", page)
	}
	// created_at DESC, id DESC：vid 最新在前；img/txt 同刻，按 id 倒序。
	if page.Items[0].ID != vid.ID || page.Items[1].ID != wantFirst || page.Items[2].ID != wantSecond {
		t.Fatalf("稳定排序不符：%v", []string{page.Items[0].ID, page.Items[1].ID, page.Items[2].ID})
	}
	if got := mediaList(t, r, "type=image"); got.Total != 1 || got.Items[0].ID != img.ID {
		t.Fatalf("type 精确匹配不符：%+v", got.Items)
	}
	// 契约（packages/shared/src/media-library/kinds.ts）：txt/json/md 等文本类归 document，不归 other。
	if got := mediaList(t, r, "type=document"); got.Total != 1 || got.Items[0].ID != txt.ID {
		t.Fatalf("text 必须归 document：%+v", got.Items)
	}
	if got := mediaList(t, r, "type=other"); got.Total != 0 {
		t.Fatalf("本用例没有 other 类素材：%+v", got.Items)
	}
	if got := mediaList(t, r, "group_id="+groupID); got.Total != 1 || got.Items[0].ID != vid.ID {
		t.Fatalf("分组筛选不符：%+v", got.Items)
	}
	if got := mediaList(t, r, "ungrouped=1"); got.Total != 2 {
		t.Fatalf("未分组筛选不符：total=%d", got.Total)
	}
	if got := mediaList(t, r, "search="+"A文"); got.Total != 1 || got.Items[0].ID != txt.ID {
		t.Fatalf("search 模糊匹配不符：%+v", got.Items)
	}
	if got := mediaList(t, r, "search=%20%20"); got.Total != 3 {
		t.Fatalf("空白 search 必须忽略：total=%d", got.Total)
	}
	if got := mediaList(t, r, "sort=name"); len(got.Items) != 3 ||
		got.Items[0].Name != "A文本" || got.Items[1].Name != "B图" || got.Items[2].Name != "C视频" {
		t.Fatalf("name 排序不符：%v", mediaNames(got))
	}
	if got := mediaList(t, r, "sort=size"); len(got.Items) != 3 ||
		got.Items[0].SizeBytes < got.Items[1].SizeBytes || got.Items[1].SizeBytes < got.Items[2].SizeBytes {
		t.Fatalf("size 排序不符：%+v", got.Items)
	}
	first := mediaList(t, r, "page=1&page_size=2")
	second := mediaList(t, r, "page=2&page_size=2")
	if len(first.Items) != 2 || first.Total != 3 || len(second.Items) != 1 {
		t.Fatalf("分页不符：first=%d second=%d total=%d", len(first.Items), len(second.Items), first.Total)
	}
	if first.Items[0].ID == second.Items[0].ID {
		t.Fatal("分页不得重复")
	}

	// 到期：列表过滤、详情 404。
	if err := gdb.Model(&model.LongTermFile{}).Where("id = (SELECT longterm_file_id FROM canvas_media_items WHERE id = ?)", vid.ID).
		Update("expires_at", time.Now().Add(-time.Hour)).Error; err != nil {
		t.Fatalf("改过期时间失败: %v", err)
	}
	if got := mediaList(t, r, ""); got.Total != 2 {
		t.Fatalf("已到期素材必须从列表消失：total=%d", got.Total)
	}
	w := mediaDo(r, http.MethodGet, "/api/canvas/media-library/"+vid.ID, "", nil)
	mediaFail(t, w, http.StatusNotFound, "not_found")
}

// 越权：他人素材 404，他人分组 400。
func TestMediaLibraryOwnership(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	other := mediaSeedUser(t, gdb)
	mine := mediaTestEngine(uid)
	theirs := mediaTestEngine(other)
	otherGroup := mediaSeedGroup(t, gdb, other, "他人分组")

	item := mediaUpload(t, mine, map[string]string{"name": "我的"}, "mine.png", mediaPNG(32))

	mediaFail(t, mediaDo(theirs, http.MethodGet, "/api/canvas/media-library/"+item.ID, "", nil),
		http.StatusNotFound, "not_found")
	mediaFail(t, mediaDo(theirs, http.MethodGet, "/api/canvas/media-library/"+item.ID+"/content", "", nil),
		http.StatusNotFound, "not_found")
	mediaFail(t, mediaUploadRaw(t, mine, map[string]string{"name": "x", "group_id": otherGroup}, "x.png", mediaPNG(32)),
		http.StatusBadRequest, "invalid_param")
	mediaFail(t, mediaDo(mine, http.MethodPatch, "/api/canvas/media-library/"+item.ID, "application/json",
		strings.NewReader(`{"group_id":"`+otherGroup+`"}`)), http.StatusBadRequest, "invalid_param")
	// 他人删除我的素材：按 (id, user_id) 取不到行 → 幂等成功，素材必须还在。
	w := mediaDo(theirs, http.MethodPost, "/api/canvas/media-library/remove", "application/json",
		strings.NewReader(`{"ids":["`+item.ID+`"]}`))
	var removed mediaOpResultsWire
	mediaDecode(t, w, &removed)
	if len(removed.Results) != 1 || !removed.Results[0].OK {
		t.Fatalf("他人删除按幂等处理：%+v", removed.Results)
	}
	var n int64
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", item.ID).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("他人删除不得动我的素材：n=%d err=%v", n, err)
	}
}

// 参数校验：非法 origin、超长 name、互斥筛选、批量上限。
func TestMediaLibraryParamValidation(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)
	groupID := mediaSeedGroup(t, gdb, uid, "分组")
	item := mediaUpload(t, r, map[string]string{"name": "图"}, "a.png", mediaPNG(32))

	mediaFail(t, mediaUploadRaw(t, r, map[string]string{"origin": "local"}, "a.png", mediaPNG(32)),
		http.StatusBadRequest, "invalid_param")
	mediaFail(t, mediaUploadRaw(t, r, map[string]string{"name": strings.Repeat("字", mediaNameMaxRunes+1)}, "a.png", mediaPNG(32)),
		http.StatusBadRequest, "invalid_param")
	mediaFail(t, mediaDo(r, http.MethodGet, "/api/canvas/media-library?group_id="+groupID+"&ungrouped=1", "", nil),
		http.StatusBadRequest, "invalid_param")
	mediaFail(t, mediaDo(r, http.MethodPatch, "/api/canvas/media-library/"+item.ID, "application/json",
		strings.NewReader(`{"name":"`+strings.Repeat("字", mediaNameMaxRunes+1)+`"}`)),
		http.StatusBadRequest, "invalid_param")
	mediaFail(t, mediaDo(r, http.MethodGet, "/api/canvas/media-library/01J0000000000000000000000", "", nil),
		http.StatusNotFound, "not_found")

	ids := make([]string, 0, mediaMaxBatchIDs+1)
	for i := 0; i <= mediaMaxBatchIDs; i++ {
		ids = append(ids, "01J00000000000000000000"+strconv.Itoa(i%100))
	}
	raw, err := json.Marshal(map[string]any{"ids": ids})
	if err != nil {
		t.Fatal(err)
	}
	mediaFail(t, mediaDo(r, http.MethodPost, "/api/canvas/media-library/remove", "application/json", bytes.NewReader(raw)),
		http.StatusBadRequest, "invalid_param")
}

// 内容端点：整文件、Range 206、HEAD、到期 410，且不下发直链。
func TestMediaLibraryContent(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)
	content := []byte("0123456789")
	item := mediaUpload(t, r, map[string]string{"name": "文本"}, "note.txt", content)
	path := "/api/canvas/media-library/" + item.ID + "/content"

	w := mediaDo(r, http.MethodGet, path, "", nil)
	if w.Code != http.StatusOK || w.Body.String() != string(content) {
		t.Fatalf("整文件读取不符：%d %q", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "text/plain" {
		t.Fatalf("Content-Type=%q", got)
	}
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"Cache-Control":          "private, max-age=0, must-revalidate",
		"Accept-Ranges":          "bytes",
	} {
		if got := w.Header().Get(header); got != want {
			t.Fatalf("%s=%q 期望 %q", header, got, want)
		}
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Fatalf("Content-Disposition=%q，期望 attachment（跨域下载依赖它）", cd)
	}
	if strings.Contains(w.Body.String(), "/sf/") {
		t.Fatal("内容端点不得下发直链")
	}

	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Range", "bytes=2-5")
	rw := httptest.NewRecorder()
	r.ServeHTTP(rw, req)
	if rw.Code != http.StatusPartialContent || rw.Body.String() != "2345" {
		t.Fatalf("Range 206 不符：%d %q", rw.Code, rw.Body.String())
	}
	if got := rw.Header().Get("Content-Range"); got != "bytes 2-5/10" {
		t.Fatalf("Content-Range=%q", got)
	}

	hw := mediaDo(r, http.MethodHead, path, "", nil)
	if hw.Code != http.StatusOK || hw.Body.Len() != 0 {
		t.Fatalf("HEAD 不符：%d body=%d", hw.Code, hw.Body.Len())
	}
	if got := hw.Header().Get("Content-Length"); got != "10" {
		t.Fatalf("HEAD Content-Length=%q", got)
	}

	// 到期 → 410（不是 404）
	if err := gdb.Model(&model.LongTermFile{}).Where("id = (SELECT longterm_file_id FROM canvas_media_items WHERE id = ?)", item.ID).
		Update("expires_at", time.Now().Add(-time.Hour)).Error; err != nil {
		t.Fatalf("改过期时间失败: %v", err)
	}
	mediaFail(t, mediaDo(r, http.MethodGet, path, "", nil), http.StatusGone, "canvas_asset_expired")
}

// 批量硬删：部分成功（一条删对象失败保留记录）、顺序与入参一致、不存在按幂等。
func TestMediaLibraryRemovePartial(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)

	good := mediaUpload(t, r, map[string]string{"name": "好"}, "good.png", mediaPNG(32))
	bad := mediaUpload(t, r, map[string]string{"name": "坏"}, "bad.png", mediaPNG(32))

	// 让 bad 的对象删不掉：把长期文件的后端置空 → ForRef 失败 → 保留记录可重试。
	if err := gdb.Model(&model.LongTermFile{}).Where("id = (SELECT longterm_file_id FROM canvas_media_items WHERE id = ?)", bad.ID).
		Update("storage_backend", "").Error; err != nil {
		t.Fatalf("改存储后端失败: %v", err)
	}

	unknown := "01J0000000000000000000000"
	w := mediaDo(r, http.MethodPost, "/api/canvas/media-library/remove", "application/json",
		strings.NewReader(`{"ids":["`+good.ID+`","`+bad.ID+`","`+unknown+`"]}`))
	var out mediaOpResultsWire
	mediaDecode(t, w, &out)
	if len(out.Results) != 3 {
		t.Fatalf("逐条结果数量不符：%+v", out.Results)
	}
	if out.Results[0].ID != good.ID || !out.Results[0].OK {
		t.Fatalf("第 1 条应成功：%+v", out.Results[0])
	}
	if out.Results[1].ID != bad.ID || out.Results[1].OK || out.Results[1].Error == "" {
		t.Fatalf("第 2 条应失败并带 error：%+v", out.Results[1])
	}
	if out.Results[2].ID != unknown || !out.Results[2].OK {
		t.Fatalf("第 3 条（不存在）应幂等成功：%+v", out.Results[2])
	}

	var n int64
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", good.ID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("成功的那条必须删掉：n=%d err=%v", n, err)
	}
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", bad.ID).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("失败的那条必须保留记录：n=%d err=%v", n, err)
	}
}

// 已到期但对象与行都还在的素材：删除必须真删（对象 + 长期文件行 + 素材行 + 待清理登记全部消失）。
func TestMediaLibraryRemoveExpired(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)

	item := mediaUpload(t, r, map[string]string{"name": "到期件"}, "expired.png", mediaPNG(32))
	var longTermID string
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", item.ID).
		Pluck("longterm_file_id", &longTermID).Error; err != nil || longTermID == "" {
		t.Fatalf("取长期文件 id 失败：%q err=%v", longTermID, err)
	}
	if err := gdb.Model(&model.LongTermFile{}).Where("id = ?", longTermID).
		Update("expires_at", time.Now().UTC().Add(-time.Hour)).Error; err != nil {
		t.Fatalf("改到期时间失败: %v", err)
	}

	w := mediaDo(r, http.MethodPost, "/api/canvas/media-library/remove", "application/json",
		strings.NewReader(`{"ids":["`+item.ID+`"]}`))
	var out mediaOpResultsWire
	mediaDecode(t, w, &out)
	if len(out.Results) != 1 || !out.Results[0].OK {
		t.Fatalf("已到期素材删除应成功：%+v", out.Results)
	}

	var n int64
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", item.ID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("素材行应被删除：n=%d err=%v", n, err)
	}
	if err := gdb.Model(&model.LongTermFile{}).Where("id = ?", longTermID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("长期文件行应被删除（到期也必须真删）：n=%d err=%v", n, err)
	}
	if err := gdb.Model(&model.CanvasMediaPendingDelete{}).Where("longterm_file_id = ?", longTermID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("待清理登记应被清空：n=%d err=%v", n, err)
	}
}

// 存储删除失败：记录保留 + 登记待清理；恢复后重试成功，登记随之清空。
func TestMediaLibraryRemovePendingRetry(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)

	item := mediaUpload(t, r, map[string]string{"name": "待清理"}, "pending.png", mediaPNG(32))
	var longTermID string
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", item.ID).
		Pluck("longterm_file_id", &longTermID).Error; err != nil || longTermID == "" {
		t.Fatalf("取长期文件 id 失败：%q err=%v", longTermID, err)
	}
	var backend string
	if err := gdb.Model(&model.LongTermFile{}).Where("id = ?", longTermID).
		Pluck("storage_backend", &backend).Error; err != nil {
		t.Fatalf("取存储后端失败: %v", err)
	}
	if err := gdb.Model(&model.LongTermFile{}).Where("id = ?", longTermID).
		Update("storage_backend", "").Error; err != nil {
		t.Fatalf("破坏存储后端失败: %v", err)
	}

	w := mediaDo(r, http.MethodPost, "/api/canvas/media-library/remove", "application/json",
		strings.NewReader(`{"ids":["`+item.ID+`"]}`))
	var out mediaOpResultsWire
	mediaDecode(t, w, &out)
	if len(out.Results) != 1 || out.Results[0].OK || out.Results[0].Error == "" {
		t.Fatalf("存储删除失败时必须回报失败：%+v", out.Results)
	}

	var n int64
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", item.ID).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("失败时素材行必须保留：n=%d err=%v", n, err)
	}
	if err := gdb.Model(&model.CanvasMediaPendingDelete{}).Where("longterm_file_id = ?", longTermID).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("失败必须登记待清理：n=%d err=%v", n, err)
	}

	if err := gdb.Model(&model.LongTermFile{}).Where("id = ?", longTermID).
		Update("storage_backend", backend).Error; err != nil {
		t.Fatalf("恢复存储后端失败: %v", err)
	}
	w = mediaDo(r, http.MethodPost, "/api/canvas/media-library/remove", "application/json",
		strings.NewReader(`{"ids":["`+item.ID+`"]}`))
	mediaDecode(t, w, &out)
	if len(out.Results) != 1 || !out.Results[0].OK {
		t.Fatalf("恢复后重试应成功：%+v", out.Results)
	}
	if err := gdb.Model(&model.CanvasMediaItem{}).Where("id = ?", item.ID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("重试成功后素材行应被删除：n=%d err=%v", n, err)
	}
	if err := gdb.Model(&model.CanvasMediaPendingDelete{}).Where("longterm_file_id = ?", longTermID).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("重试成功后登记应清空：n=%d err=%v", n, err)
	}
}

// 分组列表一次带回各组未到期素材数（渲染层不再逐组发列表请求）。
func TestMediaLibraryGroupsCount(t *testing.T) {
	gdb := mediaTestSetup(t)
	uid := mediaSeedUser(t, gdb)
	r := mediaTestEngine(uid)
	groupID := mediaSeedGroup(t, gdb, uid, "分组A")

	mediaUpload(t, r, map[string]string{"name": "a", "group_id": groupID}, "a.png", mediaPNG(16))
	mediaUpload(t, r, map[string]string{"name": "b", "group_id": groupID}, "b.png", mediaPNG(16))
	mediaUpload(t, r, map[string]string{"name": "c"}, "c.png", mediaPNG(16))

	w := mediaDo(r, http.MethodGet, "/api/canvas/media-library/groups", "", nil)
	var groups []mediaGroupWire
	mediaDecode(t, w, &groups)
	if len(groups) != 1 {
		t.Fatalf("分组数量不符：%+v", groups)
	}
	if groups[0].ID != groupID || groups[0].Count != 2 {
		t.Fatalf("分组计数应为 2（未分组不计入）：%+v", groups[0])
	}
}
