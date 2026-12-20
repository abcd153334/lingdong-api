package realtime

import (
	"lingdong-api/internal/collab/chatview"
	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
)

// chatReplayLimit 是重连时单次按游标重放聊天消息的窗口上限；超过则要求客户端全量重拉历史。
const chatReplayLimit = 500

// replayChat 按 seq 重放项目聊天窗口内消息（seq > lastSeq，按时间正序）。
// 返回 false 表示超出窗口或存储不可用，调用方应发送 resync_required。
func (h *Hub) replayChat(c *Client, projectID, channel string, lastSeq int64) bool {
	if db.DB == nil {
		return false
	}
	var rows []model.ProjectChatMessage
	if err := db.DB.Where("project_id = ? AND seq > ?", projectID, lastSeq).
		Order("seq ASC").Limit(chatReplayLimit + 1).Find(&rows).Error; err != nil {
		return false
	}
	if len(rows) > chatReplayLimit {
		return false
	}
	for i := range rows {
		view := h.chatView(&rows[i])
		seq := view.Seq
		h.sendJSON(c, protocol.RealtimeFrame{
			Type:      protocol.FrameChat,
			Channel:   channel,
			ProjectID: projectID,
			Seq:       &seq,
			Payload:   mustRaw(map[string]any{"event": "message", "message": view}),
		})
	}
	return true
}

func (h *Hub) chatView(m *model.ProjectChatMessage) protocol.ChatMessageView {
	var username, avatar string
	if m.SenderID != 0 {
		username, avatar = h.cardFor(m.SenderID)
	}
	return chatview.Build(m, username, avatar)
}
