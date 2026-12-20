// Package chatview 统一构建团队聊天消息的对外视图。
//
// HTTP 历史/命令响应与 WS 重放共用同一实现，避免两处字段/墓碑隐藏规则漂移。
package chatview

import (
	"encoding/json"
	"time"

	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/model"
)

// Build 构建聊天消息视图。已删除或已撤回消息不返回正文/附件/提及/回复引用，
// 只保留墓碑时间与时间线位置；发送者信息仍保留用于展示「对方撤回了一条消息」等提示。
func Build(m *model.ProjectChatMessage, username, avatar string) protocol.ChatMessageView {
	v := protocol.ChatMessageView{
		ID:              m.ID,
		ProjectID:       m.ProjectID,
		Seq:             m.Seq,
		ClientMessageID: m.ClientMessageID,
		SenderID:        m.SenderID,
		SenderName:      username,
		SenderAvatar:    avatar,
		Kind:            m.Kind,
		CreatedAt:       m.CreatedAt.UTC().Format(time.RFC3339),
		RecalledAt:      TimePtrString(m.RecalledAt),
		DeletedAt:       TimePtrString(m.DeletedAt),
	}
	if m.DeletedAt == nil && m.RecalledAt == nil {
		if m.ReplyTo != nil {
			v.ReplyTo = *m.ReplyTo
		}
		var body protocol.ChatMessageBody
		if len(m.Body) > 0 {
			_ = json.Unmarshal(m.Body, &body)
		}
		v.Body = body
		if len(m.Mentions) > 0 {
			_ = json.Unmarshal(m.Mentions, &v.Mentions)
		}
		if len(m.Attachments) > 0 {
			_ = json.Unmarshal(m.Attachments, &v.Attachments)
		}
	}
	return v
}

// TimePtrString 把可选时间转成 RFC3339 UTC 字符串指针。
func TimePtrString(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}
