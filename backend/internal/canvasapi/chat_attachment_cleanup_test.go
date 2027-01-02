package canvasapi

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
)

const chatAttachmentCleanupSchema = "ld_test_canvas_chat_attachment_cleanup"

func chatAttachmentCleanupDB(t *testing.T) *gorm.DB {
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
	if err := admin.Exec("DROP SCHEMA IF EXISTS " + chatAttachmentCleanupSchema + " CASCADE").Error; err != nil {
		t.Fatalf("清理 schema 失败: %v", err)
	}
	if err := admin.Exec("CREATE SCHEMA " + chatAttachmentCleanupSchema).Error; err != nil {
		t.Fatalf("建 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+chatAttachmentCleanupSchema), silent)
	if err != nil {
		t.Fatalf("打开测试 schema 失败: %v", err)
	}
	if err := gdb.AutoMigrate(&model.LongTermFile{}, &model.LlmChatAttachment{},
		&model.CanvasMediaPendingDelete{}, &model.TaskOutbox{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	prev := db.DB
	db.DB = gdb
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + chatAttachmentCleanupSchema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
		db.DB = prev
	})
	return gdb
}

func TestReleaseUserChatAttachments(t *testing.T) {
	gdb := chatAttachmentCleanupDB(t)
	dir := t.TempDir()
	oldDir, had := os.LookupEnv("STORAGE_DIR")
	if err := os.Setenv("STORAGE_DIR", dir); err != nil {
		t.Fatal(err)
	}
	conf.Load()
	t.Cleanup(func() {
		if had {
			_ = os.Setenv("STORAGE_DIR", oldDir)
		} else {
			_ = os.Unsetenv("STORAGE_DIR")
		}
		conf.Load()
	})

	ctx := context.Background()
	now := time.Now().UTC()
	key := "longterm/01TESTUSER/01TESTFILE/a.txt"
	localPath := filepath.Join(dir, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localPath, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	okFile := &model.LongTermFile{
		ID: "lt_chat_ok", UserID: 7, Filename: "a.txt", SafeName: "a.txt", SizeBytes: 5,
		ContentType: "text/plain", StorageBackend: "none", StorageKey: key,
		CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour),
	}
	badFile := &model.LongTermFile{
		ID: "lt_chat_bad", UserID: 7, Filename: "b.txt", SafeName: "b.txt", SizeBytes: 5,
		ContentType: "text/plain", StorageBackend: "", StorageKey: "longterm/bad.txt",
		CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour),
	}
	for _, f := range []*model.LongTermFile{okFile, badFile} {
		if err := gdb.Create(f).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows := []model.LlmChatAttachment{
		{ID: "lca_ok", UserID: 7, Name: "a", Kind: "document", Mime: "text/plain", Size: 5,
			LongtermFileID: okFile.ID, CreatedAt: now},
		{ID: "lca_bad", UserID: 7, Name: "b", Kind: "document", Mime: "text/plain", Size: 5,
			LongtermFileID: badFile.ID, CreatedAt: now},
	}
	for i := range rows {
		if err := gdb.Create(&rows[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	releaseUserChatAttachments(ctx, 7, []string{"lca_ok", "lca_bad", "lca_ok"})

	if _, err := os.Stat(localPath); !os.IsNotExist(err) {
		t.Fatalf("成功释放的附件对象应删除: %v", err)
	}
	var cnt int64
	gdb.Model(&model.LongTermFile{}).Where("id = ?", okFile.ID).Count(&cnt)
	if cnt != 0 {
		t.Fatal("成功释放的长期文件行应删除")
	}
	gdb.Model(&model.LlmChatAttachment{}).Where("id = ?", "lca_ok").Count(&cnt)
	if cnt != 0 {
		t.Fatal("成功释放的附件行应删除")
	}
	// 删除长期对象失败时保留附件行与长期文件行，等待到期清理兜底。
	gdb.Model(&model.LlmChatAttachment{}).Where("id = ?", "lca_bad").Count(&cnt)
	if cnt != 1 {
		t.Fatal("释放失败的附件行应保留")
	}
	gdb.Model(&model.LongTermFile{}).Where("id = ?", badFile.ID).Count(&cnt)
	if cnt != 1 {
		t.Fatal("释放失败的长期文件行应保留")
	}
}

// TestUserChatAttachmentUploadCompensatesOnRowCreateFailure 覆盖附件行落库失败时补偿删除已写入的长期文件与对象。
func TestUserChatAttachmentUploadCompensatesOnRowCreateFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	gdb := chatAttachmentCleanupDB(t)
	dir := t.TempDir()
	oldDir, had := os.LookupEnv("STORAGE_DIR")
	if err := os.Setenv("STORAGE_DIR", dir); err != nil {
		t.Fatal(err)
	}
	conf.Load()
	t.Cleanup(func() {
		if had {
			_ = os.Setenv("STORAGE_DIR", oldDir)
		} else {
			_ = os.Unsetenv("STORAGE_DIR")
		}
		conf.Load()
	})

	// 让附件行落库失败：表名临时改走，长期文件写入仍正常。
	if err := gdb.Exec("ALTER TABLE llm_chat_attachments RENAME TO llm_chat_attachments_off").Error; err != nil {
		t.Fatal(err)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	c.Set("user_id", uint64(7))

	userChatAttachmentUpload(c)

	if w.Code < 400 {
		t.Fatalf("行创建失败应返回错误状态，实际 %d: %s", w.Code, w.Body.String())
	}
	var ltCnt int64
	if err := gdb.Model(&model.LongTermFile{}).Count(&ltCnt).Error; err != nil {
		t.Fatal(err)
	}
	if ltCnt != 0 {
		t.Fatalf("补偿后不应残留长期文件行，实际 %d", ltCnt)
	}
	var files []string
	if err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("补偿后不应残留对象文件: %v", files)
	}
}

func TestUserChatAttachmentIDsDedupe(t *testing.T) {
	msgs := []userChatMessage{
		{Attachments: []userChatAttachmentMeta{{ID: "a"}, {ID: "b"}}},
		{Attachments: []userChatAttachmentMeta{{ID: "b"}, {ID: "c"}}},
	}
	got := userChatAttachmentIDs(msgs)
	if len(got) != 3 || got[0] != "a" || got[1] != "b" || got[2] != "c" {
		t.Fatalf("附件 ID 去重顺序不符: %v", got)
	}
}

// 附件活跃性唯一真相是 longterm_files.expires_at：join 扫描与过期判定都必须读该列。
func TestLoadChatAttachmentsWithExpiryUsesLongtermTruth(t *testing.T) {
	gdb := chatAttachmentCleanupDB(t)
	now := time.Now().UTC()
	files := []model.LongTermFile{
		{ID: "lt_perm", UserID: 7, Filename: "a.txt", SafeName: "a.txt", SizeBytes: 1,
			ContentType: "text/plain", StorageBackend: "none", StorageKey: "k1",
			Origin: model.LongTermOriginChatAttachment, CreatedAt: now, ExpiresAt: model.PermanentExpiresAt()},
		{ID: "lt_exp", UserID: 7, Filename: "b.txt", SafeName: "b.txt", SizeBytes: 1,
			ContentType: "text/plain", StorageBackend: "none", StorageKey: "k2",
			Origin: model.LongTermOriginChatAttachment, CreatedAt: now, ExpiresAt: now.Add(-time.Hour)},
	}
	if err := gdb.Create(&files).Error; err != nil {
		t.Fatal(err)
	}
	atts := []model.LlmChatAttachment{
		{ID: "lca_perm", UserID: 7, Name: "a.txt", Kind: "document", Mime: "text/plain", Size: 1, LongtermFileID: "lt_perm", CreatedAt: now},
		{ID: "lca_exp", UserID: 7, Name: "b.txt", Kind: "document", Mime: "text/plain", Size: 1, LongtermFileID: "lt_exp", CreatedAt: now},
		{ID: "lca_gone", UserID: 7, Name: "c.txt", Kind: "document", Mime: "text/plain", Size: 1, LongtermFileID: "lt_gone", CreatedAt: now},
	}
	if err := gdb.Create(&atts).Error; err != nil {
		t.Fatal(err)
	}
	got, err := loadChatAttachmentsWithExpiry(context.Background(), 7, []string{"lca_perm", "lca_exp", "lca_gone"})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("缺长期文件的附件不应返回，实际 %+v", got)
	}
	if row, ok := got["lca_perm"]; !ok || !model.IsPermanentExpiresAt(row.LongTermExpiresAt) || row.Name != "a.txt" {
		t.Fatalf("永久附件字段不符: %+v", row)
	}
	if row, ok := got["lca_exp"]; !ok || !row.LongTermExpiresAt.Before(time.Now()) {
		t.Fatalf("过期附件应保留过期事实供调用方拒绝: %+v", row)
	}
}
