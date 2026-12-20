package canvasapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/collab/realtime"
	"lingdong-api/internal/model"
)

// TestHubDocSubscribeRoomBusyReturnsResync 守「文档订阅命中房间忙时必须返回带请求 id 与通道的 resync_required」：
// 客户端据此结算 pending 并按通道退避重订阅（发 error 帧或丢 channel 会让文档通道永久绑不上）。
func TestHubDocSubscribeRoomBusyReturnsResync(t *testing.T) {
	gdb := projectAccessDB(t)
	now := time.Now()
	const pid = "PWSBUSY"
	if err := gdb.Create(&model.CanvasProject{
		ID: pid, Name: "房间忙项目", Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	if err := gdb.Create(&model.ProjectMember{
		ProjectID: pid, UserID: 1, Role: model.ProjectRoleOwner, JoinedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("建成员失败: %v", err)
	}

	store := realtime.NewMemoryRoomStore()
	// 另一个实例持有未过期租约：当前实例 Claim 必得 ErrRoomBusy。
	if _, err := store.Claim(pid, "other-node", time.Minute); err != nil {
		t.Fatalf("预置租约失败: %v", err)
	}
	hub := realtime.NewHub(realtime.HubOptions{
		DisableOutbox: true,
		RoomManager:   realtime.NewRoomManager(store, realtime.RoomManagerOptions{InstanceID: "node-a"}),
	})
	ticket, err := hub.IssueTicket(1, "", "web")
	if err != nil {
		t.Fatalf("签发票据失败: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	dialer := websocket.Dialer{
		Subprotocols: []string{protocol.WSSubprotocol, protocol.TicketSubprotocolPrefix + ticket.Ticket},
	}
	conn, resp, err := dialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("连接失败: %v (resp=%v)", err, resp)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))

	var hello protocol.RealtimeFrame
	if err := conn.ReadJSON(&hello); err != nil || hello.Type != protocol.FrameHello {
		t.Fatalf("首帧应为 hello: err=%v type=%q", err, hello.Type)
	}
	channel := protocol.ProjectChannel(pid, protocol.ChannelDoc)
	if err := conn.WriteJSON(protocol.RealtimeFrame{
		Type:    protocol.FrameSubscribe,
		ID:      "req-room-busy",
		Channel: channel,
		Payload: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("发送订阅失败: %v", err)
	}
	var got protocol.RealtimeFrame
	if err := conn.ReadJSON(&got); err != nil {
		t.Fatalf("读取应答失败: %v", err)
	}
	if got.Type != protocol.FrameResyncRequired {
		t.Fatalf("房间忙应返回 resync_required 帧，实际 %q (error=%+v)", got.Type, got.Error)
	}
	if got.ID != "req-room-busy" {
		t.Fatalf("resync_required 必须携带请求 id，实际 %q", got.ID)
	}
	if got.Channel != channel {
		t.Fatalf("resync_required 必须携带订阅通道，实际 %q", got.Channel)
	}
}
