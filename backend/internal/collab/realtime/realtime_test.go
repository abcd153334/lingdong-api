package realtime

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"lingdong-api/internal/collab/docengine"
	"lingdong-api/internal/collab/events"
	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
)

func TestTicketStoreOneTimeAndExpiry(t *testing.T) {
	store := NewMemoryTicketStore()
	if err := store.Save("tok-1", TicketPayload{UserID: 5, ExpiresAt: time.Now().Add(time.Minute).Unix()}, time.Minute); err != nil {
		t.Fatal(err)
	}
	p, err := store.Consume("tok-1")
	if err != nil || p == nil || p.UserID != 5 {
		t.Fatalf("首次消费失败: %+v %v", p, err)
	}
	if p2, _ := store.Consume("tok-1"); p2 != nil {
		t.Fatal("票据必须一次性消费")
	}
	_ = store.Save("tok-exp", TicketPayload{UserID: 5, ExpiresAt: time.Now().Add(-time.Second).Unix()}, time.Second)
	if p3, _ := store.Consume("tok-exp"); p3 != nil {
		t.Fatal("过期票据必须拒绝")
	}
}

func loadGoldenCase(name string, t *testing.T) ([][]byte, map[string]json.RawMessage) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "docengine", "testdata", "yjs_golden.json"))
	if err != nil {
		t.Fatalf("读取夹具失败: %v", err)
	}
	var fx struct {
		Cases []struct {
			Name     string   `json:"name"`
			Updates  []string `json:"updates"`
			Expected struct {
				Maps map[string]json.RawMessage `json:"maps"`
			} `json:"expected"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	for _, c := range fx.Cases {
		if c.Name != name {
			continue
		}
		updates := make([][]byte, 0, len(c.Updates))
		for _, h := range c.Updates {
			b, err := hex.DecodeString(h)
			if err != nil {
				t.Fatal(err)
			}
			updates = append(updates, b)
		}
		return updates, c.Expected.Maps
	}
	t.Fatalf("未找到 %s 夹具", name)
	return nil, nil
}

func loadGoldenUpdates(t *testing.T) ([][]byte, map[string]json.RawMessage) {
	t.Helper()
	return loadGoldenCase("userdoc_nested", t)
}

func TestRoomApplyPersistSnapshotAndConverge(t *testing.T) {
	updates, wantMaps := loadGoldenUpdates(t)
	store := NewMemoryRoomStore()
	mgr := NewRoomManager(store, RoomManagerOptions{InstanceID: "node-a", SnapshotEvery: 2, SnapshotKeep: 1})
	room, err := mgr.Get("proj-room")
	if err != nil {
		t.Fatalf("加载 Room 失败: %v", err)
	}
	var lastSeq int64
	for i, u := range updates {
		seq, delta, err := room.ApplyUpdate(1, u)
		if err != nil {
			t.Fatalf("应用第 %d 条失败: %v", i, err)
		}
		if len(delta) == 0 {
			t.Fatalf("第 %d 条应产生非空增量", i)
		}
		if seq <= lastSeq {
			t.Fatalf("seq 必须单调递增: %d <= %d", seq, lastSeq)
		}
		lastSeq = seq
	}
	// 重复更新应返回 nil delta 且 seq 不变。
	seq, delta, err := room.ApplyUpdate(1, updates[len(updates)-1])
	if err != nil || len(delta) != 0 || seq != lastSeq {
		t.Fatalf("重复更新应为 noop: seq=%d delta=%d err=%v", seq, len(delta), err)
	}
	// 完整状态应包含夹具期望内容。
	full, _, _, err := room.Sync(nil)
	if err != nil {
		t.Fatal(err)
	}
	verify := docengine.NewYgoEngine(0)
	defer verify.Destroy()
	if _, err := verify.ApplyUpdate(full); err != nil {
		t.Fatal(err)
	}
	for name, wantRaw := range wantMaps {
		gotRaw, err := verify.MapJSON(name)
		if err != nil {
			t.Fatal(err)
		}
		var gotV, wantV any
		_ = json.Unmarshal(gotRaw, &gotV)
		_ = json.Unmarshal(wantRaw, &wantV)
		if !reflect.DeepEqual(gotV, wantV) {
			t.Fatalf("map %s 不一致\n got=%s\nwant=%s", name, gotRaw, wantRaw)
		}
	}
	// 新管理器从快照+增量恢复后必须一致（模拟原实例租约过期后由新实例接管）。
	store.ExpireLease("proj-room")
	mgr2 := NewRoomManager(store, RoomManagerOptions{InstanceID: "node-b", SnapshotEvery: 10})
	room2, err := mgr2.Get("proj-room")
	if err != nil {
		t.Fatalf("恢复 Room 失败: %v", err)
	}
	full2, _, _, err := room2.Sync(nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(full2) == "" {
		t.Fatal("恢复后的完整状态为空")
	}
	// 旧 owner 写入新变更必须被 fencing 拒绝（重复更新不落库，不会触发 fencing）。
	freshUpdates, _ := loadGoldenCase("text_edits", t)
	if _, _, err := room.ApplyUpdate(1, freshUpdates[0]); !errors.Is(err, ErrFenced) {
		t.Fatalf("旧 room owner 应被 fencing 拒绝，实际 %v", err)
	}
}

// 默认快照策略：累计 100 条增量生成快照，卸载前补快照，旧增量按窗口裁剪且重放结果一致。
func TestRoomDefaultSnapshotPolicyAndTrim(t *testing.T) {
	updates, wantMaps := loadGoldenCase("large_text", t)
	store := NewMemoryRoomStore()
	mgr := NewRoomManager(store, RoomManagerOptions{InstanceID: "node-a"})
	room, err := mgr.Get("p-large")
	if err != nil {
		t.Fatalf("加载 Room 失败: %v", err)
	}
	for i, u := range updates {
		if _, _, err := room.ApplyUpdate(1, u); err != nil {
			t.Fatalf("应用第 %d 条失败: %v", i, err)
		}
	}
	snap, snapSeq, rest, err := store.Load("p-large")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap) == 0 || snapSeq < 200 {
		t.Fatalf("默认阈值下应生成快照: snapLen=%d snapSeq=%d", len(snap), snapSeq)
	}
	if len(rest) > 200 {
		t.Fatalf("快照后增量应裁剪到窗口内: rest=%d", len(rest))
	}
	// 用快照+剩余增量重建，内容必须与完整应用一致。
	verify := docengine.NewYgoEngine(0)
	defer verify.Destroy()
	raw := make([][]byte, 0, len(rest))
	for _, u := range rest {
		raw = append(raw, u.Update)
	}
	if err := verify.Load(snap, raw); err != nil {
		t.Fatalf("快照+增量重建失败: %v", err)
	}
	for name, wantRaw := range wantMaps {
		gotRaw, err := verify.MapJSON(name)
		if err != nil {
			t.Fatal(err)
		}
		var gotV, wantV any
		_ = json.Unmarshal(gotRaw, &gotV)
		_ = json.Unmarshal(wantRaw, &wantV)
		if !reflect.DeepEqual(gotV, wantV) {
			t.Fatalf("map %s 不一致\n got=%s\nwant=%s", name, gotRaw, wantRaw)
		}
	}

	// 卸载前补快照：低于阈值的增量也必须折叠进快照。
	small, _ := loadGoldenCase("text_edits", t)
	store2 := NewMemoryRoomStore()
	mgr2 := NewRoomManager(store2, RoomManagerOptions{InstanceID: "node-a"})
	room2, err := mgr2.Get("p-unload")
	if err != nil {
		t.Fatalf("加载 Room 失败: %v", err)
	}
	for i, u := range small {
		if _, _, err := room2.ApplyUpdate(1, u); err != nil {
			t.Fatalf("应用第 %d 条失败: %v", i, err)
		}
	}
	mgr2.Unload("p-unload")
	_, snapSeq2, rest2, err := store2.Load("p-unload")
	if err != nil {
		t.Fatal(err)
	}
	if snapSeq2 != int64(len(small)) || len(rest2) != 0 {
		t.Fatalf("卸载应补快照并折叠增量: snapSeq=%d rest=%d", snapSeq2, len(rest2))
	}
}

func TestHubWSHandshakeNotifyAndTicketReuse(t *testing.T) {
	hub := NewHub(HubOptions{DisableOutbox: true})
	ticket, err := hub.IssueTicket(7, "", "web")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	dialer := websocket.Dialer{Subprotocols: []string{protocol.WSSubprotocol, protocol.TicketSubprotocolPrefix + ticket.Ticket}}
	conn, resp, err := dialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("连接失败: %v (resp=%v)", err, resp)
	}
	defer conn.Close()
	if conn.Subprotocol() != protocol.WSSubprotocol {
		t.Fatalf("子协议协商失败: %q", conn.Subprotocol())
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var hello protocol.RealtimeFrame
	if err := conn.ReadJSON(&hello); err != nil {
		t.Fatalf("读取 hello 失败: %v", err)
	}
	if hello.Type != protocol.FrameHello {
		t.Fatalf("首帧应为 hello，实际 %q", hello.Type)
	}
	// 推送一条通知到本人通道。
	hub.publishJSON(protocol.UserNotifyChannel(7), protocol.RealtimeFrame{
		Type:    protocol.FrameNotify,
		Payload: json.RawMessage(`{"id":"n1","type":"project_invited"}`),
	})
	var notify protocol.RealtimeFrame
	if err := conn.ReadJSON(&notify); err != nil {
		t.Fatalf("读取通知失败: %v", err)
	}
	if notify.Type != protocol.FrameNotify {
		t.Fatalf("应收到 notify，实际 %q", notify.Type)
	}
	// 票据一次性：重复使用应 401。
	reuse := websocket.Dialer{Subprotocols: []string{protocol.WSSubprotocol, protocol.TicketSubprotocolPrefix + ticket.Ticket}}
	if _, r, err := reuse.Dial(wsURL, nil); err == nil || r == nil || r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("重复票据应 401，实际 err=%v resp=%v", err, r)
	}
}

func TestDefaultOriginAllowed(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://example.test/ws", nil)
	r.Host = "example.test"
	if !defaultOriginAllowed(r, "http://example.test") {
		t.Fatal("同源应允许")
	}
	if defaultOriginAllowed(r, "http://evil.test") {
		t.Fatal("跨站 Origin 必须拒绝")
	}
	// 独立部署：LD_ALLOWED_ORIGINS 登记的 Web Origin 也必须允许。
	oldOrigins, had := os.LookupEnv("LD_ALLOWED_ORIGINS")
	_ = os.Setenv("LD_ALLOWED_ORIGINS", "https://app.example.com")
	conf.Load()
	t.Cleanup(func() {
		if had {
			_ = os.Setenv("LD_ALLOWED_ORIGINS", oldOrigins)
		} else {
			_ = os.Unsetenv("LD_ALLOWED_ORIGINS")
		}
		conf.Load()
	})
	if !defaultOriginAllowed(r, "https://app.example.com") {
		t.Fatal("LD_ALLOWED_ORIGINS 登记的 Web Origin 应允许")
	}
	if !strings.HasPrefix("https://example.test", "https") {
		t.Fatal("unreachable")
	}
}

// 标准宝塔部署不改服务端 .env：只在管理台填站点地址（site_url），
// 独立部署的 Web 域名也必须能建立 WebSocket 连接。
func TestDefaultOriginAllowedTrustsSiteURL(t *testing.T) {
	oldOrigins, had := os.LookupEnv("LD_ALLOWED_ORIGINS")
	prev := conf.System().All()
	_ = os.Unsetenv("LD_ALLOWED_ORIGINS")
	conf.Load()
	t.Cleanup(func() {
		conf.System().Reload(prev)
		if had {
			_ = os.Setenv("LD_ALLOWED_ORIGINS", oldOrigins)
		} else {
			_ = os.Unsetenv("LD_ALLOWED_ORIGINS")
		}
		conf.Load()
	})
	raw, err := json.Marshal(map[string]any{"site_url": "https://app.example.com"})
	if err != nil {
		t.Fatalf("构造 site 配置失败：%v", err)
	}
	conf.System().Reload(map[string]json.RawMessage{"site": raw})

	r := httptest.NewRequest(http.MethodGet, "https://api.example.com/ws", nil)
	r.Host = "api.example.com"
	if !defaultOriginAllowed(r, "https://app.example.com") {
		t.Fatal("site_url 对应的 Web Origin 应允许建立实时连接")
	}
	if defaultOriginAllowed(r, "https://evil.example.com") {
		t.Fatal("未登记来源必须拒绝")
	}
}

func TestMemoryStoreFencing(t *testing.T) {
	store := NewMemoryRoomStore()
	epochA, _ := store.Claim("p", "a", time.Minute)
	if _, err := store.AppendUpdate("p", "a", epochA, 1, []byte{1}, time.Minute); err != nil {
		t.Fatal(err)
	}
	// 租约未过期时其他实例不得夺主。
	if _, err := store.Claim("p", "b", time.Minute); !errors.Is(err, ErrRoomBusy) {
		t.Fatalf("未过期租约应返回 ErrRoomBusy，实际 %v", err)
	}
	store.ExpireLease("p")
	epochB, err := store.Claim("p", "b", time.Minute)
	if err != nil {
		t.Fatalf("租约过期后接管失败: %v", err)
	}
	if epochB == epochA {
		t.Fatal("接管必须递增 epoch")
	}
	if _, err := store.AppendUpdate("p", "a", epochA, 1, []byte{1}, time.Minute); !errors.Is(err, ErrFenced) {
		t.Fatalf("旧 epoch 写入应返回 ErrFenced，实际 %v", err)
	}
}

func TestMemoryStoreSameInstanceRenewsWithoutEpochBump(t *testing.T) {
	store := NewMemoryRoomStore()
	epoch1, err := store.Claim("p", "a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	epoch2, err := store.Claim("p", "a", time.Minute)
	if err != nil {
		t.Fatalf("同实例续租失败: %v", err)
	}
	if epoch2 != epoch1 {
		t.Fatalf("同实例续租不得递增 epoch: %d -> %d", epoch1, epoch2)
	}
}

func TestSnapshotReadDoesNotClaimOrFence(t *testing.T) {
	updates, _ := loadGoldenUpdates(t)
	store := NewMemoryRoomStore()
	mgr := NewRoomManager(store, RoomManagerOptions{InstanceID: "node-a", SnapshotEvery: 100})
	room, err := mgr.Get("p-snap")
	if err != nil {
		t.Fatalf("加载 Room 失败: %v", err)
	}
	if _, _, err := room.ApplyUpdate(1, updates[0]); err != nil {
		t.Fatalf("首次更新失败: %v", err)
	}
	// 高频只读快照不得抢占宿主所有权。
	for i := 0; i < 10; i++ {
		state, seq, err := mgr.SnapshotRead("p-snap")
		if err != nil {
			t.Fatalf("第 %d 次只读快照失败: %v", i, err)
		}
		if len(state) == 0 || seq <= 0 {
			t.Fatalf("快照结果为空: len=%d seq=%d", len(state), seq)
		}
	}
	if _, _, err := room.ApplyUpdate(1, updates[1]); err != nil {
		t.Fatalf("快照读后宿主写入不应被 fencing: %v", err)
	}
	// 另一个实例在租约未过期时不能接管。
	other := NewRoomManager(store, RoomManagerOptions{InstanceID: "node-b"})
	if _, err := other.Get("p-snap"); !errors.Is(err, ErrRoomBusy) {
		t.Fatalf("租约未过期应返回 ErrRoomBusy，实际 %v", err)
	}
	// 租约过期后可接管，旧宿主被 fencing。
	store.ExpireLease("p-snap")
	if _, err := other.Get("p-snap"); err != nil {
		t.Fatalf("租约过期后接管失败: %v", err)
	}
	if _, _, err := room.ApplyUpdate(1, updates[2]); !errors.Is(err, ErrFenced) {
		t.Fatalf("旧宿主写入应被 fencing，实际 %v", err)
	}
}

type fakeFrameBus struct {
	mu        sync.Mutex
	published [][]byte
	onPublish func([]byte)
}

func (b *fakeFrameBus) Publish(_ context.Context, payload []byte) error {
	b.mu.Lock()
	b.published = append(b.published, append([]byte(nil), payload...))
	fn := b.onPublish
	b.mu.Unlock()
	if fn != nil {
		fn(payload)
	}
	return nil
}

func (b *fakeFrameBus) Subscribe(_ context.Context, _ func([]byte)) {}

func newTestClient(h *Hub, id string, uid uint64) *Client {
	c := &Client{
		hub: h, id: id, userID: uid,
		send:        make(chan outboundMsg, 16),
		done:        make(chan struct{}),
		subs:        make(map[string]struct{}),
		projectSubs: make(map[string]int),
	}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	return c
}

func TestHubPublishesAcrossInstancesViaBus(t *testing.T) {
	hubA := NewHub(HubOptions{DisableOutbox: true})
	hubB := NewHub(HubOptions{DisableOutbox: true})
	hubA.bus = &fakeFrameBus{onPublish: func(raw []byte) { hubB.handleBusMessage(raw) }}
	hubA.busID = "hub-a"
	hubB.busID = "hub-b"

	ca := newTestClient(hubA, "ca", 7)
	cb := newTestClient(hubB, "cb", 7)
	channel := protocol.ProjectChannel("p1", protocol.ChannelChat)
	parsed := &protocol.ParsedChannel{Scope: "project", ProjectID: "p1", Kind: protocol.ChannelChat}
	hubA.addSub(parsed, channel, ca)
	hubB.addSub(parsed, channel, cb)

	frame := protocol.RealtimeFrame{
		Type: protocol.FrameChat, Channel: channel, ProjectID: "p1",
		Payload: mustRaw(map[string]any{"event": "typing", "userId": 7, "typing": true}),
	}
	hubA.publishJSON(channel, frame)
	if len(ca.send) != 1 {
		t.Fatalf("本实例客户端应收到 1 帧，实际 %d", len(ca.send))
	}
	if len(cb.send) != 1 {
		t.Fatalf("跨实例客户端应收到 1 帧，实际 %d", len(cb.send))
	}
	// 同源信封（origin == 本实例）必须跳过，避免回环重复投递。
	raw, _ := json.Marshal(busEnvelope{
		Origin: "hub-b", Kind: "frame", Channel: channel, MsgType: "text",
		Data: string(mustRaw(frame)),
	})
	hubB.handleBusMessage(raw)
	if len(cb.send) != 1 {
		t.Fatalf("同源信封不应重复投递，实际 %d", len(cb.send))
	}
}

func TestRevokeBroadcastsAcrossInstances(t *testing.T) {
	hubA := NewHub(HubOptions{DisableOutbox: true})
	hubB := NewHub(HubOptions{DisableOutbox: true})
	bus := &fakeFrameBus{onPublish: func(raw []byte) { hubB.handleBusMessage(raw) }}
	hubA.bus = bus
	hubA.busID = "hub-a"
	hubB.busID = "hub-b"

	cb := newTestClient(hubB, "cb", 9)
	channel := protocol.ProjectChannel("p1", protocol.ChannelChat)
	hubB.addSub(&protocol.ParsedChannel{Scope: "project", ProjectID: "p1", Kind: protocol.ChannelChat}, channel, cb)

	hubA.revokeProjectAccess(9, "p1")
	if _, ok := cb.subs[channel]; ok {
		t.Fatal("远端实例上的项目订阅应被撤销")
	}
	select {
	case msg := <-cb.send:
		var frame protocol.RealtimeFrame
		if err := json.Unmarshal(msg.data, &frame); err != nil {
			t.Fatalf("解析撤销通知帧失败: %v", err)
		}
		if frame.Type != protocol.FrameError {
			t.Fatalf("撤销后应收到 error 帧，实际 %q", frame.Type)
		}
	default:
		t.Fatal("撤销后应通知客户端")
	}
}

func TestMemberChangedPublishesActivityBeforeRevoke(t *testing.T) {
	hub := NewHub(HubOptions{DisableOutbox: true})
	c := newTestClient(hub, "c1", 7)
	channel := protocol.ProjectChannel("p1", protocol.ChannelActivity)
	hub.addSub(&protocol.ParsedChannel{Scope: "project", ProjectID: "p1", Kind: protocol.ChannelActivity}, channel, c)

	row := &model.TaskOutbox{
		ProjectID: "p1", EventType: events.EventMemberChanged,
		Payload: model.JSON([]byte(`{"projectId":"p1","userId":7,"action":"removed"}`)),
	}
	hub.handleOutboxEvent(row)

	first := <-c.send
	second := <-c.send
	var f1, f2 protocol.RealtimeFrame
	_ = json.Unmarshal(first.data, &f1)
	_ = json.Unmarshal(second.data, &f2)
	if f1.Type != protocol.FrameActivity {
		t.Fatalf("应先收到 activity 帧（member_changed），实际 %q", f1.Type)
	}
	if f2.Type != protocol.FrameError {
		t.Fatalf("随后应收到撤销 error 帧，实际 %q", f2.Type)
	}
	if _, ok := c.subs[channel]; ok {
		t.Fatal("撤销后项目订阅应被移除")
	}
}
