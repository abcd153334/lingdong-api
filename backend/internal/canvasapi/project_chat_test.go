package canvasapi

import (
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/model"
)

func TestChatMessageViewHidesDeletedFields(t *testing.T) {
	now := time.Now()
	reply := "m0"
	msg := &model.ProjectChatMessage{
		ID: "m1", ProjectID: "p1", Seq: 1, SenderID: 7, Kind: "text",
		Body:        model.JSON([]byte(`{"text":"secret"}`)),
		ReplyTo:     &reply,
		Mentions:    model.JSON([]byte(`[8]`)),
		Attachments: model.JSON([]byte(`[{"blobId":"` + strings.Repeat("a", 64) + `"}]`)),
		CreatedAt:   now,
	}
	alive := chatMessageView(msg, "alice", "")
	if alive.Body.Text != "secret" || alive.ReplyTo != reply || len(alive.Attachments) != 1 {
		t.Fatalf("未删除消息应返回正文/回复/附件：%+v", alive)
	}
	deletedAt := now.Add(time.Minute)
	msg.DeletedAt = &deletedAt
	deleted := chatMessageView(msg, "alice", "")
	if deleted.Body.Text != "" || deleted.ReplyTo != "" || len(deleted.Attachments) != 0 || len(deleted.Mentions) != 0 {
		t.Fatalf("已删除消息不得返回正文/回复/附件/提及：%+v", deleted)
	}
	if deleted.DeletedAt == nil {
		t.Fatal("已删除消息必须保留墓碑时间")
	}
	msg.DeletedAt = nil
	recalledAt := now.Add(2 * time.Minute)
	msg.RecalledAt = &recalledAt
	recalled := chatMessageView(msg, "alice", "")
	if recalled.RecalledAt == nil {
		t.Fatal("已撤回消息必须保留撤回时间")
	}
	if recalled.Body.Text != "" || recalled.ReplyTo != "" || len(recalled.Attachments) != 0 || len(recalled.Mentions) != 0 {
		t.Fatalf("已撤回消息不得返回正文/回复/附件/提及：%+v", recalled)
	}
}

func TestValidateChatAttachmentsRequiresProjectOwnership(t *testing.T) {
	dsn := os.Getenv("LD_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置 LD_TEST_DSN，跳过数据库集成用例")
	}
	silent := &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}
	admin, err := gorm.Open(postgres.Open(dsn), silent)
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	const schema = "ld_test_canvas_project_chat"
	if err := admin.Exec("CREATE SCHEMA IF NOT EXISTS " + schema).Error; err != nil {
		t.Fatalf("创建测试 schema 失败: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	gdb, err := gorm.Open(postgres.Open(dsn+sep+"search_path="+schema), silent)
	if err != nil {
		t.Fatalf("连接测试 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE").Error
		if sqlDB, err := admin.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	if err := gdb.AutoMigrate(&model.CanvasProject{}, &model.Blob{}, &model.ProjectBlob{}, &model.ProjectUploadPending{}, &model.ProjectMember{}); err != nil {
		t.Fatalf("迁移测试表失败: %v", err)
	}
	sha := strings.Repeat("a", 64)
	now := time.Now()
	if err := gdb.Create(&model.CanvasProject{
		ID: "p1", Name: "chat-test", Status: model.CanvasProjectStatusEnabled,
		Revision: 1, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	if err := gdb.Create(&model.Blob{Sha256: sha, Size: 10, Mime: "image/png", CreatedAt: now, LastUsedAt: now}).Error; err != nil {
		t.Fatalf("建 blob 失败: %v", err)
	}
	if err := gdb.Create(&model.ProjectBlob{ProjectID: "p1", BlobID: sha, CreatedAt: now}).Error; err != nil {
		t.Fatalf("建归属失败: %v", err)
	}
	ok := []protocol.ChatAttachment{{BlobID: sha, Mime: "image/png", Size: 10, Name: "a.png"}}
	if err := validateChatAttachments(gdb, "p1", ok); err != nil {
		t.Fatalf("归属当前项目且大小匹配的附件应通过: %v", err)
	}
	if err := validateChatAttachments(gdb, "p2", ok); err == nil {
		t.Fatal("未归属当前项目的 blob 必须拒绝")
	}
	badSize := []protocol.ChatAttachment{{BlobID: sha, Mime: "image/png", Size: 11, Name: "a.png"}}
	if err := validateChatAttachments(gdb, "p1", badSize); err == nil {
		t.Fatal("声明大小与 blob 不一致必须拒绝")
	}
	tooLarge := []protocol.ChatAttachment{{BlobID: sha, Mime: "image/png", Size: projectChatMaxAttachmentBytes + 1}}
	if err := validateChatAttachments(gdb, "p1", tooLarge); err == nil {
		t.Fatal("超过聊天附件上限必须拒绝")
	}
}
