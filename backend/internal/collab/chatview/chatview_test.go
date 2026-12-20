package chatview

import (
	"strings"
	"testing"
	"time"

	"lingdong-api/internal/model"
)

func TestBuildHidesTombstoneContent(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	reply := "m0"
	msg := &model.ProjectChatMessage{
		ID: "m1", ProjectID: "p1", Seq: 1, SenderID: 7, Kind: "text",
		Body:        model.JSON([]byte(`{"text":"secret"}`)),
		ReplyTo:     &reply,
		Mentions:    model.JSON([]byte(`[8]`)),
		Attachments: model.JSON([]byte(`[{"blobId":"` + strings.Repeat("a", 64) + `"}]`)),
		CreatedAt:   now,
	}
	alive := Build(msg, "alice", "avatar")
	if alive.Body.Text != "secret" || alive.ReplyTo != reply || len(alive.Attachments) != 1 || len(alive.Mentions) != 1 {
		t.Fatalf("正常消息应返回正文/回复/附件/提及：%+v", alive)
	}
	if alive.RecalledAt != nil || alive.DeletedAt != nil {
		t.Fatalf("正常消息不应有墓碑时间：%+v", alive)
	}

	recalledAt := now.Add(time.Minute)
	msg.RecalledAt = &recalledAt
	recalled := Build(msg, "alice", "avatar")
	if recalled.RecalledAt == nil || *recalled.RecalledAt != recalledAt.Format(time.RFC3339) {
		t.Fatalf("撤回时间映射错误：%+v", recalled.RecalledAt)
	}
	if recalled.Body.Text != "" || recalled.ReplyTo != "" || len(recalled.Attachments) != 0 || len(recalled.Mentions) != 0 {
		t.Fatalf("已撤回消息不得返回正文/回复/附件/提及：%+v", recalled)
	}
	if recalled.SenderName != "alice" || recalled.Seq != 1 {
		t.Fatalf("墓碑仍应保留发送者与 seq：%+v", recalled)
	}

	deletedAt := now.Add(2 * time.Minute)
	msg.DeletedAt = &deletedAt
	deleted := Build(msg, "alice", "avatar")
	if deleted.DeletedAt == nil || deleted.Body.Text != "" || deleted.ReplyTo != "" || len(deleted.Attachments) != 0 {
		t.Fatalf("已删除消息不得返回正文/回复/附件：%+v", deleted)
	}
}
