package realtime

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/docengine"
	"lingdong-api/internal/collab/events"
	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/siteurl"
)

// HubOptions 配置实时网关。
type HubOptions struct {
	TicketStore   TicketStore
	RoomManager   *RoomManager
	WriteWait     time.Duration
	PongWait      time.Duration
	PingInterval  time.Duration
	SendBuffer    int
	MaxChannels   int
	FramesPerSec  int
	OutboxPoll    time.Duration
	OutboxBatch   int
	DisableOutbox bool
	CheckOrigin   func(r *http.Request, origin string) bool
	// Bus 是跨实例实时帧广播；nil 时仅本地投递（单实例/测试）。
	Bus FrameBus
}

func (o HubOptions) withDefaults() HubOptions {
	if o.TicketStore == nil {
		o.TicketStore = NewMemoryTicketStore()
	}
	if o.RoomManager == nil {
		o.RoomManager = NewRoomManager(NewMemoryRoomStore(), RoomManagerOptions{InstanceID: "test"})
	}
	if o.WriteWait <= 0 {
		o.WriteWait = 10 * time.Second
	}
	if o.PongWait <= 0 {
		o.PongWait = protocol.DefaultHeartbeatTimeout * time.Second
	}
	if o.PingInterval <= 0 {
		o.PingInterval = protocol.DefaultHeartbeatInterval * time.Second
	}
	if o.SendBuffer <= 0 {
		o.SendBuffer = 128
	}
	if o.MaxChannels <= 0 {
		o.MaxChannels = 32
	}
	if o.FramesPerSec <= 0 {
		o.FramesPerSec = 120
	}
	if o.OutboxPoll <= 0 {
		o.OutboxPoll = 300 * time.Millisecond
	}
	if o.OutboxBatch <= 0 {
		o.OutboxBatch = 100
	}
	if o.CheckOrigin == nil {
		o.CheckOrigin = defaultOriginAllowed
	}
	return o
}

// NewHub 创建实时网关。
func NewHub(opts HubOptions) *Hub {
	opts = opts.withDefaults()
	return &Hub{
		opts:         opts,
		tickets:      opts.TicketStore,
		rooms:        opts.RoomManager,
		clients:      make(map[*Client]struct{}),
		channels:     make(map[string]map[*Client]struct{}),
		presence:     make(map[string]map[uint64]map[string]*presenceEntry),
		cardCache:    make(map[uint64]cachedCard),
		stopCh:       make(chan struct{}),
		outboxWorker: defaultInstanceID() + "-outbox-" + randomID()[:8],
		bus:          opts.Bus,
		busID:        randomID(),
	}
}

// Hub 是单连接多通道实时网关。
type Hub struct {
	opts    HubOptions
	tickets TicketStore
	rooms   *RoomManager

	mu       sync.RWMutex
	clients  map[*Client]struct{}
	channels map[string]map[*Client]struct{}
	presence map[string]map[uint64]map[string]*presenceEntry

	cardMu    sync.Mutex
	cardCache map[uint64]cachedCard

	startOnce    sync.Once
	busOnce      sync.Once
	stopCh       chan struct{}
	outboxWorker string
	bus          FrameBus
	busID        string
}

// busEnvelope 是跨实例广播信封：origin 用于跳过本实例回环。
type busEnvelope struct {
	Origin    string `json:"origin"`
	Kind      string `json:"kind"` // frame | revoke
	Channel   string `json:"channel,omitempty"`
	MsgType   string `json:"msgType,omitempty"`
	Data      string `json:"data,omitempty"`
	UserID    uint64 `json:"userId,omitempty"`
	ProjectID string `json:"projectId,omitempty"`
}

type cachedCard struct {
	username string
	avatar   string
	expires  time.Time
}

type presenceEntry struct {
	userID   uint64
	clientID string
	lastSeen time.Time
}

type outboundMsg struct {
	msgType int
	data    []byte
}

// Client 是一条实时 WebSocket 连接。
type Client struct {
	hub    *Hub
	conn   *websocket.Conn
	id     string
	userID uint64
	origin string
	kind   string
	send   chan outboundMsg
	done   chan struct{}
	once   sync.Once

	// 由 hub.mu 保护。
	subs        map[string]struct{}
	projectSubs map[string]int

	// 仅 readPump 使用。
	rateStart time.Time
	rateCount int
}

func (c *Client) close() {
	c.once.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

func (c *Client) enqueue(msgType int, data []byte) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	select {
	case c.send <- outboundMsg{msgType: msgType, data: data}:
		return true
	case <-c.done:
		return false
	default:
		// 慢消费者：缓冲已满直接断开，由 readPump 清理订阅。
		c.close()
		return false
	}
}

func (c *Client) allowRate(limit int) bool {
	if limit <= 0 {
		return true
	}
	now := time.Now()
	if now.Sub(c.rateStart) >= time.Second {
		c.rateStart = now
		c.rateCount = 0
	}
	c.rateCount++
	return c.rateCount <= limit
}

// RoomSnapshot 返回项目 userDoc 当前完整状态（Yjs V1 update）与最新 seq。
//
// 走只读 SnapshotRead：不 Claim、不缓存 Room，绝不改变房间 epoch/宿主所有权。
func (h *Hub) RoomSnapshot(projectID string) ([]byte, int64, error) {
	return h.rooms.SnapshotRead(projectID)
}

// IssueTicket 签发一次性短效 WS 连接票据。
func (h *Hub) IssueTicket(userID uint64, origin, kind string) (protocol.RealtimeTicketResponse, error) {
	if userID == 0 {
		return protocol.RealtimeTicketResponse{}, errs.Unauthorized
	}
	ticket, err := generateTicket()
	if err != nil {
		return protocol.RealtimeTicketResponse{}, err
	}
	expires := time.Now().Add(TicketTTL)
	payload := TicketPayload{
		UserID:    userID,
		Origin:    origin,
		Kind:      kind,
		ExpiresAt: expires.Unix(),
	}
	if err := h.tickets.Save(ticket, payload, TicketTTL); err != nil {
		return protocol.RealtimeTicketResponse{}, err
	}
	return protocol.RealtimeTicketResponse{
		Ticket:              ticket,
		ExpiresAt:           expires.UTC().Format(time.RFC3339),
		ProtocolVersion:     protocol.Version,
		HeartbeatIntervalMs: int(h.opts.PingInterval / time.Millisecond),
		HeartbeatTimeoutMs:  int(h.opts.PongWait / time.Millisecond),
	}, nil
}

// ServeWS 处理 WebSocket 升级。
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	// 协议版本协商：旧版客户端（ld-collab.v1）明确返回 426，让它刷新加载新版前端。
	offered := r.Header.Get("Sec-WebSocket-Protocol")
	if strings.Contains(offered, "ld-collab.") && !hasSubprotocol(offered, protocol.WSSubprotocol) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = w.Write([]byte(`{"code":426,"message":"客户端版本过旧，请刷新页面后重试","error_code":"client_update_required"}`))
		return
	}
	ticket := extractTicket(r)
	if ticket == "" {
		http.Error(w, "missing ticket", http.StatusUnauthorized)
		return
	}
	payload, err := h.tickets.Consume(ticket)
	if err != nil || payload == nil || payload.UserID == 0 {
		http.Error(w, "invalid ticket", http.StatusUnauthorized)
		return
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if payload.Origin != "" && origin != "" && origin != payload.Origin {
		http.Error(w, "origin mismatch", http.StatusForbidden)
		return
	}
	if origin != "" && !h.opts.CheckOrigin(r, origin) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	upgrader := websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
		Subprotocols:    []string{protocol.WSSubprotocol},
		CheckOrigin:     func(*http.Request) bool { return true },
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	client := &Client{
		hub:         h,
		conn:        conn,
		id:          randomID(),
		userID:      payload.UserID,
		origin:      origin,
		kind:        payload.Kind,
		send:        make(chan outboundMsg, h.opts.SendBuffer),
		done:        make(chan struct{}),
		subs:        make(map[string]struct{}),
		projectSubs: make(map[string]int),
	}
	h.register(client)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logger.L().Error("实时写协程 panic", zap.Any("error", r))
				client.close()
			}
		}()
		client.writePump()
	}()
	func() {
		defer func() {
			if r := recover(); r != nil {
				logger.L().Error("实时读协程 panic", zap.Any("error", r))
			}
		}()
		client.readPump()
	}()
}

// hasSubprotocol 判断 Sec-WebSocket-Protocol 头里是否包含指定子协议。
func hasSubprotocol(header, want string) bool {
	for _, part := range strings.Split(header, ",") {
		if strings.TrimSpace(part) == want {
			return true
		}
	}
	return false
}

// PublishProjectChannel 向项目通道广播一帧（画布事件与任务帧统一出口）。
func (h *Hub) PublishProjectChannel(projectID, kind string, payload any) {
	if strings.TrimSpace(projectID) == "" {
		return
	}
	channel := protocol.ProjectChannel(projectID, kind)
	frameType := protocol.FrameTasks
	switch kind {
	case protocol.ChannelProjection:
		frameType = protocol.FrameProjection
	case protocol.ChannelActivity:
		frameType = protocol.FrameActivity
	case protocol.ChannelChat:
		frameType = protocol.FrameChat
	}
	h.publishJSON(channel, protocol.RealtimeFrame{
		Type:      frameType,
		Channel:   channel,
		ProjectID: projectID,
		Payload:   mustRaw(payload),
	})
}

// PublishUserStream 向用户级流式通道广播一帧（LLM 文本增量等）。
func (h *Hub) PublishUserStream(userID uint64, payload any) {
	if userID == 0 {
		return
	}
	channel := protocol.UserStreamChannel(userID)
	h.publishJSON(channel, protocol.RealtimeFrame{
		Type:    protocol.FrameStream,
		Channel: channel,
		Payload: mustRaw(payload),
	})
}

func extractTicket(r *http.Request) string {
	// 优先 Sec-WebSocket-Protocol：ticket 不进 URL/访问日志。
	if raw := r.Header.Get("Sec-WebSocket-Protocol"); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			p := strings.TrimSpace(part)
			if strings.HasPrefix(p, protocol.TicketSubprotocolPrefix) {
				return strings.TrimSpace(strings.TrimPrefix(p, protocol.TicketSubprotocolPrefix))
			}
		}
	}
	return strings.TrimSpace(r.URL.Query().Get("ticket"))
}

func defaultOriginAllowed(r *http.Request, origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	originHost := strings.ToLower(u.Host)
	originHostname := strings.ToLower(u.Hostname())
	reqHost := strings.ToLower(r.Host)
	if originHost == reqHost {
		return true
	}
	reqHostname := reqHost
	if i := strings.LastIndex(reqHost, ":"); i > 0 {
		reqHostname = reqHost[:i]
	}
	if originHostname == reqHostname {
		return true
	}
	// 与 CORS/CSRF 共用同一份浏览器来源判定：只认 LD_ALLOWED_ORIGINS。
	return siteurl.BrowserOriginAllowed(origin)
}

func randomID() string {
	buf := make([]byte, 12)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func (h *Hub) register(c *Client) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	// 自动订阅本人的通知通道（离线通知由客户端 HTTP 拉取未读补偿）与流式通道。
	h.addSub(&protocol.ParsedChannel{Scope: "user", UserID: c.userID, Kind: protocol.ChannelNotify}, protocol.UserNotifyChannel(c.userID), c)
	h.addSub(&protocol.ParsedChannel{Scope: "user", UserID: c.userID, Kind: protocol.ChannelStream}, protocol.UserStreamChannel(c.userID), c)
	h.sendJSON(c, protocol.RealtimeFrame{
		Type: protocol.FrameHello,
		Payload: mustRaw(map[string]any{
			"protocolVersion":     protocol.Version,
			"userId":              c.userID,
			"heartbeatIntervalMs": int(h.opts.PingInterval / time.Millisecond),
			"heartbeatTimeoutMs":  int(h.opts.PongWait / time.Millisecond),
		}),
	})
}

func (h *Hub) removeClient(c *Client) {
	c.close()
	var touchedProjects []string
	h.mu.Lock()
	delete(h.clients, c)
	for ch := range c.subs {
		if set, ok := h.channels[ch]; ok {
			delete(set, c)
			if len(set) == 0 {
				delete(h.channels, ch)
			}
		}
		if parsed := protocol.ParseChannel(ch); parsed != nil && parsed.Scope == "project" {
			if h.removePresenceLocked(parsed.ProjectID, c) {
				touchedProjects = append(touchedProjects, parsed.ProjectID)
			}
		}
	}
	c.subs = make(map[string]struct{})
	c.projectSubs = make(map[string]int)
	h.mu.Unlock()
	for _, pid := range dedupStrings(touchedProjects) {
		h.broadcastPresence(pid)
	}
}

func dedupStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func (h *Hub) addSub(parsed *protocol.ParsedChannel, channel string, c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := c.subs[channel]; exists {
		return
	}
	if len(c.subs) >= h.opts.MaxChannels {
		return
	}
	c.subs[channel] = struct{}{}
	set := h.channels[channel]
	if set == nil {
		set = make(map[*Client]struct{})
		h.channels[channel] = set
	}
	set[c] = struct{}{}
	if parsed != nil && parsed.Scope == "project" {
		h.addPresenceLocked(parsed.ProjectID, c)
	}
}

func (h *Hub) removeSub(channel string, c *Client) (projectID string, gone bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := c.subs[channel]; !ok {
		return "", false
	}
	delete(c.subs, channel)
	if set, ok := h.channels[channel]; ok {
		delete(set, c)
		if len(set) == 0 {
			delete(h.channels, channel)
		}
	}
	if parsed := protocol.ParseChannel(channel); parsed != nil && parsed.Scope == "project" {
		if h.removePresenceLocked(parsed.ProjectID, c) {
			return parsed.ProjectID, true
		}
	}
	return "", false
}

func (h *Hub) hasSub(c *Client, channel string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	_, ok := c.subs[channel]
	return ok
}

func (h *Hub) addPresenceLocked(projectID string, c *Client) {
	users := h.presence[projectID]
	if users == nil {
		users = make(map[uint64]map[string]*presenceEntry)
		h.presence[projectID] = users
	}
	entries := users[c.userID]
	if entries == nil {
		entries = make(map[string]*presenceEntry)
		users[c.userID] = entries
	}
	if c.projectSubs[projectID] == 0 {
		entries[c.id] = &presenceEntry{userID: c.userID, clientID: c.id, lastSeen: time.Now()}
	}
	c.projectSubs[projectID]++
}

func (h *Hub) removePresenceLocked(projectID string, c *Client) bool {
	n := c.projectSubs[projectID]
	if n <= 0 {
		return false
	}
	n--
	if n > 0 {
		c.projectSubs[projectID] = n
		return false
	}
	delete(c.projectSubs, projectID)
	users := h.presence[projectID]
	if users == nil {
		return false
	}
	if entries := users[c.userID]; entries != nil {
		delete(entries, c.id)
		if len(entries) == 0 {
			delete(users, c.userID)
		}
	}
	if len(users) == 0 {
		delete(h.presence, projectID)
	}
	return true
}

func (h *Hub) sendJSON(c *Client, frame protocol.RealtimeFrame) {
	data, err := json.Marshal(frame)
	if err != nil {
		return
	}
	c.enqueue(websocket.TextMessage, data)
}

func (h *Hub) sendError(c *Client, reqID, code, message string) {
	h.sendJSON(c, protocol.NewErrorFrame(code, message, reqID))
}

func mustRaw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return b
}

// deliverLocal 把一帧投递给本实例订阅该通道的客户端（不触发跨实例广播）。
func (h *Hub) deliverLocal(channel, msgType string, data []byte) {
	if channel == "" || len(data) == 0 {
		return
	}
	mt := websocket.TextMessage
	if msgType == "binary" {
		mt = websocket.BinaryMessage
	}
	h.mu.RLock()
	var targets []*Client
	for c := range h.channels[channel] {
		targets = append(targets, c)
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(mt, data)
	}
}

// publishBus 尽力把信封发到跨实例总线；失败只影响其他实例的实时性（持久事件可重放）。
func (h *Hub) publishBus(env busEnvelope) {
	if h.bus == nil {
		return
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return
	}
	if err := h.bus.Publish(context.Background(), raw); err != nil {
		logger.L().Warn("协作实时帧跨实例广播失败", zap.Error(err))
	}
}

func (h *Hub) publishJSON(channel string, frame protocol.RealtimeFrame) {
	if channel == "" {
		return
	}
	data, err := json.Marshal(frame)
	if err != nil {
		return
	}
	h.deliverLocal(channel, "text", data)
	h.publishBus(busEnvelope{
		Origin: h.busID, Kind: "frame", Channel: channel, MsgType: "text", Data: string(data),
	})
}

func (h *Hub) publishBinary(channel string, data []byte, exclude *Client) {
	if channel == "" || len(data) == 0 {
		return
	}
	h.mu.RLock()
	var targets []*Client
	for c := range h.channels[channel] {
		if c == exclude {
			continue
		}
		targets = append(targets, c)
	}
	h.mu.RUnlock()
	for _, c := range targets {
		c.enqueue(websocket.BinaryMessage, data)
	}
	h.publishBus(busEnvelope{
		Origin: h.busID, Kind: "frame", Channel: channel, MsgType: "binary",
		Data: base64.StdEncoding.EncodeToString(data),
	})
}

// StartBus 启动跨实例广播订阅（幂等）。无总线或未配置 Redis 时为空操作。
func (h *Hub) StartBus() {
	if h.bus == nil || db.RDB == nil {
		return
	}
	h.busOnce.Do(func() {
		go h.bus.Subscribe(context.Background(), h.handleBusMessage)
	})
}

// handleBusMessage 处理来自其他实例的广播信封；本实例发出的跳过，避免回环。
func (h *Hub) handleBusMessage(raw []byte) {
	var env busEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}
	if env.Origin == h.busID {
		return
	}
	switch env.Kind {
	case "revoke":
		h.revokeLocalProjectAccess(env.UserID, env.ProjectID)
	case "frame":
		if env.Channel == "" {
			return
		}
		if env.MsgType == "binary" {
			data, err := base64.StdEncoding.DecodeString(env.Data)
			if err != nil {
				return
			}
			h.deliverLocal(env.Channel, "binary", data)
			return
		}
		h.deliverLocal(env.Channel, "text", []byte(env.Data))
	}
}

func (c *Client) writePump() {
	ticker := time.NewTicker(c.hub.opts.PingInterval)
	defer ticker.Stop()
	for {
		select {
		case msg := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(c.hub.opts.WriteWait))
			if err := c.conn.WriteMessage(msg.msgType, msg.data); err != nil {
				c.close()
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(c.hub.opts.WriteWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				c.close()
				return
			}
		case <-c.done:
			return
		}
	}
}

func (c *Client) readPump() {
	defer func() {
		c.hub.removeClient(c)
	}()
	maxFrame := protocol.MaxDocFrameUpdateBytes + 4096
	if maxFrame < protocol.MaxJSONFrameBytes+4096 {
		maxFrame = protocol.MaxJSONFrameBytes + 4096
	}
	c.conn.SetReadLimit(int64(maxFrame))
	_ = c.conn.SetReadDeadline(time.Now().Add(c.hub.opts.PongWait))
	c.conn.SetPongHandler(func(string) error {
		_ = c.conn.SetReadDeadline(time.Now().Add(c.hub.opts.PongWait))
		return nil
	})
	for {
		mt, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(c.hub.opts.PongWait))
		if !c.allowRate(c.hub.opts.FramesPerSec) {
			c.hub.sendError(c, "", protocol.ErrRateLimited, "消息过于频繁")
			c.close()
			return
		}
		switch mt {
		case websocket.BinaryMessage:
			c.hub.handleBinary(c, data)
		case websocket.TextMessage:
			c.hub.handleText(c, data)
		}
	}
}

func (h *Hub) handleText(c *Client, data []byte) {
	if len(data) > protocol.MaxJSONFrameBytes {
		h.sendError(c, "", protocol.ErrInvalidFrame, "帧过大")
		return
	}
	var frame protocol.RealtimeFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		h.sendError(c, "", protocol.ErrInvalidFrame, "帧格式非法")
		return
	}
	switch frame.Type {
	case protocol.FrameSubscribe:
		h.handleSubscribe(c, frame)
	case protocol.FrameUnsubscribe:
		h.handleUnsubscribe(c, frame)
	case protocol.FramePing:
		h.sendJSON(c, protocol.RealtimeFrame{Type: protocol.FramePong, ID: frame.ID, Payload: frame.Payload})
	case protocol.FramePresence:
		h.handlePresenceInbound(c, frame)
	case protocol.FrameChat:
		h.handleChatEphemeral(c, frame)
	default:
		h.sendError(c, frame.ID, protocol.ErrInvalidFrame, "不支持的帧类型")
	}
}

func decodeStateVectorB64(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(raw)
	if err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(raw)
}

func (h *Hub) handleSubscribe(c *Client, frame protocol.RealtimeFrame) {
	parsed := protocol.ParseChannel(frame.Channel)
	if parsed == nil {
		h.sendError(c, frame.ID, protocol.ErrInvalidFrame, "无效的订阅通道")
		return
	}
	switch parsed.Scope {
	case "user":
		if parsed.UserID != c.userID {
			h.sendError(c, frame.ID, protocol.ErrForbidden, "不能订阅他人的用户通道")
			return
		}
		h.addSub(parsed, frame.Channel, c)
		h.sendJSON(c, protocol.RealtimeFrame{Type: protocol.FrameSubscribed, ID: frame.ID, Channel: frame.Channel, Payload: mustRaw(map[string]any{})})
	case "project":
		if _, err := acl.RequireRole(db.DB, c.userID, parsed.ProjectID, model.ProjectRoleOwner, model.ProjectRoleAdmin, model.ProjectRoleEditor, model.ProjectRoleViewer); err != nil {
			code := protocol.ErrForbidden
			if errors.Is(err, errs.CanvasProjectNotFound) {
				code = protocol.ErrNotFound
			}
			h.sendError(c, frame.ID, code, "无权访问该项目")
			return
		}
		h.mu.RLock()
		_, already := c.subs[frame.Channel]
		tooMany := !already && len(c.subs) >= h.opts.MaxChannels
		h.mu.RUnlock()
		if tooMany {
			h.sendError(c, frame.ID, protocol.ErrRateLimited, "订阅通道数超限")
			return
		}
		var docUpdate, serverSV []byte
		var seq int64
		var sp protocol.SubscribePayload
		if len(frame.Payload) > 0 {
			if err := json.Unmarshal(frame.Payload, &sp); err != nil {
				h.sendError(c, frame.ID, protocol.ErrInvalidFrame, "订阅负载非法")
				return
			}
		}
		if parsed.Kind == protocol.ChannelDoc {
			sv, err := decodeStateVectorB64(sp.StateVector)
			if err != nil {
				h.sendError(c, frame.ID, protocol.ErrInvalidFrame, "stateVector 非法")
				return
			}
			room, err := h.rooms.Get(parsed.ProjectID)
			if err != nil {
				if errors.Is(err, ErrRoomBusy) {
					h.sendResyncForRequest(c, frame.ID, frame.Channel, parsed.ProjectID, "room_busy")
					return
				}
				h.sendError(c, frame.ID, protocol.ErrInternal, "文档房间加载失败")
				return
			}
			// 先注册订阅再取差量：若在 Sync 与 addSub 之间发生并发更新，本连接会以二进制帧收到
			// （Yjs 幂等合并），不会因窗口期漏发导致协作端停留在旧文档状态；后续 doc_sync 重放同一更新无副作用。
			h.addSub(parsed, frame.Channel, c)
			docUpdate, serverSV, seq, err = room.Sync(sv)
			if err != nil {
				h.removeSub(frame.Channel, c)
				if errors.Is(err, ErrRoomBusy) {
					h.sendResyncForRequest(c, frame.ID, frame.Channel, parsed.ProjectID, "room_busy")
					return
				}
				h.sendResyncForRequest(c, frame.ID, frame.Channel, parsed.ProjectID, "doc_sync_failed")
				return
			}
		} else {
			h.addSub(parsed, frame.Channel, c)
		}
		ackPayload := map[string]any{"projectId": parsed.ProjectID}
		if parsed.Kind == protocol.ChannelDoc {
			ackPayload["seq"] = seq
		}
		h.sendJSON(c, protocol.RealtimeFrame{Type: protocol.FrameSubscribed, ID: frame.ID, Channel: frame.Channel, Payload: mustRaw(ackPayload)})
		if parsed.Kind == protocol.ChannelDoc {
			h.sendJSON(c, protocol.RealtimeFrame{
				Type:      protocol.FrameDocSync,
				Channel:   frame.Channel,
				ProjectID: parsed.ProjectID,
				Seq:       int64Ptr(seq),
				Payload: mustRaw(map[string]any{
					"projectId":   parsed.ProjectID,
					"stateVector": base64.StdEncoding.EncodeToString(serverSV),
					"update":      base64.StdEncoding.EncodeToString(docUpdate),
					"seq":         seq,
				}),
			})
		}
		if parsed.Kind == protocol.ChannelPresence {
			h.broadcastPresence(parsed.ProjectID)
		}
		// 持久通道断线重连：带 resume 游标时尽量补齐，无法补齐则要求客户端全量校准。
		if parsed.Kind != protocol.ChannelDoc && sp.Resume != nil && sp.Resume.LastSeq != nil && *sp.Resume.LastSeq > 0 {
			h.handleResume(c, parsed, frame.Channel, *sp.Resume.LastSeq)
		}
	}
}

func int64Ptr(v int64) *int64 { return &v }

// sendResyncRequired 通知客户端当前通道无法按游标补齐，需要重拉快照/历史后重新订阅。
func (h *Hub) sendResyncRequired(c *Client, channel, projectID, reason string) {
	h.sendJSON(c, protocol.RealtimeFrame{
		Type:      protocol.FrameResyncRequired,
		Channel:   channel,
		ProjectID: projectID,
		Payload:   mustRaw(map[string]any{"channel": channel, "reason": reason}),
	})
}

// sendResyncForRequest 是对订阅请求（带请求 id）的 resync 应答：
// 保留请求 id 与通道，客户端据此结算 pending 并按通道退避重订阅（不再用 error 帧）。
func (h *Hub) sendResyncForRequest(c *Client, reqID, channel, projectID, reason string) {
	h.sendJSON(c, protocol.RealtimeFrame{
		Type:      protocol.FrameResyncRequired,
		ID:        reqID,
		Channel:   channel,
		ProjectID: projectID,
		Payload:   mustRaw(map[string]any{"channel": channel, "reason": reason}),
	})
}

// handleResume 处理持久通道的断线重连游标。
//
// 聊天按 seq 从库里重放窗口内消息；activity 没有 seq、tasks/projection 没有事件日志，
// 统一返回 resync_required 让客户端用 HTTP 全量校准（ChatTab 重拉历史、workspace-runtime
// 重拉任务/投影/路径、Team 页签重拉团队概览）。
func (h *Hub) handleResume(c *Client, parsed *protocol.ParsedChannel, channel string, lastSeq int64) {
	switch parsed.Kind {
	case protocol.ChannelChat:
		if !h.replayChat(c, parsed.ProjectID, channel, lastSeq) {
			h.sendResyncRequired(c, channel, parsed.ProjectID, "chat_replay_overflow")
		}
	default:
		h.sendResyncRequired(c, channel, parsed.ProjectID, "resume_requires_snapshot")
	}
}

func (h *Hub) handleUnsubscribe(c *Client, frame protocol.RealtimeFrame) {
	pid, touched := h.removeSub(frame.Channel, c)
	h.sendJSON(c, protocol.RealtimeFrame{Type: protocol.FrameUnsubscribed, ID: frame.ID, Channel: frame.Channel})
	if touched && pid != "" {
		h.broadcastPresence(pid)
	}
}

func (h *Hub) handleBinary(c *Client, data []byte) {
	pid, update, err := protocol.DecodeDocUpdateFrame(data)
	if err != nil {
		h.sendError(c, "", protocol.ErrInvalidFrame, "非法文档帧")
		return
	}
	channel := protocol.ProjectChannel(pid, protocol.ChannelDoc)
	if !h.hasSub(c, channel) {
		h.sendError(c, "", protocol.ErrForbidden, "未订阅该项目的文档通道")
		return
	}
	if _, err := acl.RequireRole(db.DB, c.userID, pid,
		model.ProjectRoleOwner, model.ProjectRoleAdmin, model.ProjectRoleEditor); err != nil {
		code := protocol.ErrForbidden
		if errors.Is(err, errs.CanvasProjectNotFound) {
			code = protocol.ErrNotFound
		}
		h.sendError(c, "", code, "当前角色无权编辑该文档")
		return
	}
	room, err := h.rooms.Get(pid)
	if err != nil {
		if errors.Is(err, ErrRoomBusy) {
			h.sendResyncRequired(c, channel, pid, "文档房间正由其他节点处理，请稍后重试")
			return
		}
		h.sendError(c, "", protocol.ErrInternal, "文档房间加载失败")
		return
	}
	seq, delta, err := room.ApplyUpdate(c.userID, update)
	if err != nil {
		switch {
		case errors.Is(err, docengine.ErrUpdateTooLarge):
			h.sendError(c, "", protocol.ErrInvalidFrame, "文档更新超过大小上限")
		case errors.Is(err, docengine.ErrInvalidUpdate), errors.Is(err, docengine.ErrEmptyUpdate), errors.Is(err, docengine.ErrInvalidStateVector):
			h.sendError(c, "", protocol.ErrInvalidFrame, "文档更新非法")
		case errors.Is(err, ErrFenced):
			h.sendError(c, "", protocol.ErrResyncRequired, "文档房间所有权变更，请重新同步")
		default:
			h.sendError(c, "", protocol.ErrInternal, "文档更新失败")
		}
		return
	}
	if len(delta) > 0 {
		out, ferr := protocol.EncodeDocUpdateFrame(pid, delta)
		if ferr == nil {
			h.publishBinary(channel, out, c)
		}
	}
	h.sendJSON(c, protocol.RealtimeFrame{
		Type:      protocol.FrameDocAck,
		Channel:   channel,
		ProjectID: pid,
		Seq:       int64Ptr(seq),
	})
}

// handlePresenceInbound 处理在线心跳/刷新：只更新 lastSeen 并广播最新在线快照。
func (h *Hub) handlePresenceInbound(c *Client, frame protocol.RealtimeFrame) {
	parsed := protocol.ParseChannel(frame.Channel)
	if parsed == nil || parsed.Scope != "project" || parsed.Kind != protocol.ChannelPresence {
		h.sendError(c, frame.ID, protocol.ErrInvalidFrame, "presence 通道非法")
		return
	}
	if !h.hasSub(c, frame.Channel) {
		h.sendError(c, frame.ID, protocol.ErrForbidden, "未订阅在线通道")
		return
	}
	if len(frame.Payload) > 0 {
		var payload map[string]any
		if err := json.Unmarshal(frame.Payload, &payload); err != nil {
			h.sendError(c, frame.ID, protocol.ErrInvalidFrame, "presence 负载非法")
			return
		}
	}
	h.mu.Lock()
	if entry := h.presenceEntryLocked(parsed.ProjectID, c); entry != nil {
		entry.lastSeen = time.Now()
	}
	h.mu.Unlock()
	h.broadcastPresence(parsed.ProjectID)
}

func (h *Hub) presenceEntryLocked(projectID string, c *Client) *presenceEntry {
	users := h.presence[projectID]
	if users == nil {
		return nil
	}
	entries := users[c.userID]
	if entries == nil {
		return nil
	}
	return entries[c.id]
}

func (h *Hub) handleChatEphemeral(c *Client, frame protocol.RealtimeFrame) {
	parsed := protocol.ParseChannel(frame.Channel)
	if parsed == nil || parsed.Scope != "project" || parsed.Kind != protocol.ChannelChat {
		return
	}
	if !h.hasSub(c, frame.Channel) {
		h.sendError(c, frame.ID, protocol.ErrForbidden, "未订阅聊天通道")
		return
	}
	if _, err := acl.RequireRole(db.DB, c.userID, parsed.ProjectID,
		model.ProjectRoleOwner, model.ProjectRoleAdmin, model.ProjectRoleEditor); err != nil {
		h.sendError(c, frame.ID, protocol.ErrForbidden, "当前角色不能发言")
		return
	}
	var in struct {
		Typing bool `json:"typing"`
	}
	if len(frame.Payload) > 0 {
		if err := json.Unmarshal(frame.Payload, &in); err != nil {
			h.sendError(c, frame.ID, protocol.ErrInvalidFrame, "聊天负载非法")
			return
		}
	}
	username, _ := h.cardFor(c.userID)
	h.publishJSON(frame.Channel, protocol.RealtimeFrame{
		Type:    protocol.FrameChat,
		Channel: frame.Channel,
		Payload: mustRaw(map[string]any{
			"event":    "typing",
			"userId":   c.userID,
			"username": username,
			"typing":   in.Typing,
		}),
	})
}

type presenceMember struct {
	UserID      uint64 `json:"userId"`
	Username    string `json:"username,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
	DeviceCount int    `json:"deviceCount"`
}

func (h *Hub) broadcastPresence(projectID string) {
	h.mu.RLock()
	users := h.presence[projectID]
	if len(users) == 0 {
		h.mu.RUnlock()
		return
	}
	members := make([]presenceMember, 0, len(users))
	for uid, entries := range users {
		members = append(members, presenceMember{UserID: uid, DeviceCount: len(entries)})
	}
	h.mu.RUnlock()
	for i := range members {
		name, avatar := h.cardFor(members[i].UserID)
		members[i].Username = name
		members[i].Avatar = avatar
	}
	payload := protocol.PresenceSnapshotPayload{Members: make([]protocol.PresenceMemberState, 0, len(members))}
	for _, m := range members {
		payload.Members = append(payload.Members, protocol.PresenceMemberState{
			UserID: m.UserID, Username: m.Username, Avatar: m.Avatar, DeviceCount: m.DeviceCount,
		})
	}
	h.publishJSON(protocol.ProjectChannel(projectID, protocol.ChannelPresence), protocol.RealtimeFrame{
		Type:      protocol.FramePresence,
		Channel:   protocol.ProjectChannel(projectID, protocol.ChannelPresence),
		ProjectID: projectID,
		Payload:   mustRaw(payload),
	})
}

func (h *Hub) cardFor(userID uint64) (string, string) {
	if userID == 0 {
		return "", ""
	}
	h.cardMu.Lock()
	if c, ok := h.cardCache[userID]; ok && time.Now().Before(c.expires) {
		h.cardMu.Unlock()
		return c.username, c.avatar
	}
	h.cardMu.Unlock()
	var u model.User
	name, avatar := "", ""
	if db.DB != nil {
		if err := db.DB.Select("username", "avatar").Where("id = ?", userID).First(&u).Error; err == nil {
			name, avatar = u.Username, u.Avatar
		}
	}
	h.cardMu.Lock()
	h.cardCache[userID] = cachedCard{username: name, avatar: avatar, expires: time.Now().Add(time.Minute)}
	h.cardMu.Unlock()
	return name, avatar
}

// StartOutbox 启动 outbox 分发器（幂等）。
func (h *Hub) StartOutbox() {
	if h.opts.DisableOutbox {
		return
	}
	h.startOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(h.opts.OutboxPoll)
			defer ticker.Stop()
			for {
				select {
				case <-h.stopCh:
					return
				case <-ticker.C:
					h.processOutbox()
				}
			}
		}()
	})
}

func (h *Hub) processOutbox() {
	if db.DB == nil {
		return
	}
	var rows []model.TaskOutbox
	// 认领事务：FOR UPDATE SKIP LOCKED 抢占待分发事件，写 claimed_at/claimed_by 后提交。
	if err := db.DB.Transaction(func(tx *gorm.DB) error {
		var claimErr error
		rows, claimErr = events.ClaimBatch(tx, h.opts.OutboxBatch, h.outboxWorker, 2*time.Minute)
		return claimErr
	}); err != nil {
		logger.L().Warn("协作 outbox 认领失败", zap.Error(err))
		return
	}
	if len(rows) == 0 {
		return
	}
	ids := make([]int64, 0, len(rows))
	for i := range rows {
		h.handleOutboxEvent(&rows[i])
		ids = append(ids, rows[i].ID)
	}
	if err := db.DB.Transaction(func(tx *gorm.DB) error {
		return events.MarkProcessed(tx, ids, h.outboxWorker)
	}); err != nil {
		logger.L().Warn("协作 outbox 标记已处理失败", zap.Error(err))
	}
}

func (h *Hub) handleOutboxEvent(row *model.TaskOutbox) {
	payload := []byte(row.Payload)
	switch row.EventType {
	case events.EventNotificationCreated:
		var p struct {
			UserID       uint64          `json:"userId"`
			Notification json.RawMessage `json:"notification"`
		}
		if json.Unmarshal(payload, &p) == nil && p.UserID != 0 {
			h.publishJSON(protocol.UserNotifyChannel(p.UserID), protocol.RealtimeFrame{
				Type:    protocol.FrameNotify,
				Payload: p.Notification,
			})
		}
	case events.EventStorageUsageChanged:
		var p struct {
			UserID string `json:"userId"`
		}
		if json.Unmarshal(payload, &p) == nil {
			if uid, perr := strconv.ParseUint(strings.TrimSpace(p.UserID), 10, 64); perr == nil && uid > 0 {
				// 复用用户 notify 通道（不新增 WS 通道）；旧客户端按未知帧类型忽略。
				h.publishJSON(protocol.UserNotifyChannel(uid), protocol.RealtimeFrame{
					Type:    protocol.FrameStorage,
					Payload: json.RawMessage(payload),
				})
			}
		}
	case events.EventActivityCreated:
		var p struct {
			Activity json.RawMessage `json:"activity"`
		}
		if json.Unmarshal(payload, &p) == nil && row.ProjectID != "" {
			h.publishJSON(protocol.ProjectChannel(row.ProjectID, protocol.ChannelActivity), protocol.RealtimeFrame{
				Type:      protocol.FrameActivity,
				Channel:   protocol.ProjectChannel(row.ProjectID, protocol.ChannelActivity),
				ProjectID: row.ProjectID,
				Payload:   p.Activity,
			})
		}
	case events.EventChatMessage:
		h.publishChatEvent(row.ProjectID, "message", payload, "message")
	case events.EventChatMessageUpdated:
		h.publishChatEvent(row.ProjectID, "message_updated", payload, "message")
	case events.EventChatRead:
		if row.ProjectID != "" {
			var p map[string]any
			_ = json.Unmarshal(payload, &p)
			p["event"] = "read"
			if p["projectId"] == nil {
				p["projectId"] = row.ProjectID
			}
			h.publishJSON(protocol.ProjectChannel(row.ProjectID, protocol.ChannelChat), protocol.RealtimeFrame{
				Type:      protocol.FrameChat,
				Channel:   protocol.ProjectChannel(row.ProjectID, protocol.ChannelChat),
				ProjectID: row.ProjectID,
				Payload:   mustRaw(p),
			})
		}
	case events.EventInvitationChanged:
		h.publishActivityEvent(row.ProjectID, "invitation_changed", payload)
	case events.EventMemberChanged:
		var p struct {
			ProjectID string `json:"projectId"`
			UserID    uint64 `json:"userId"`
			Action    string `json:"action"`
		}
		if json.Unmarshal(payload, &p) == nil {
			pid := p.ProjectID
			if pid == "" {
				pid = row.ProjectID
			}
			// 先发 activity 再撤销：被移除/退出的成员需要先收到 member_changed 才能立即关闭聊天入口。
			h.publishActivityEvent(pid, "member_changed", payload)
			if p.UserID != 0 && (p.Action == "removed" || p.Action == "left") {
				h.revokeProjectAccess(p.UserID, pid)
			}
		}
	case events.EventTaskChanged:
		if row.ProjectID != "" {
			h.publishJSON(protocol.ProjectChannel(row.ProjectID, protocol.ChannelTasks), protocol.RealtimeFrame{
				Type:      protocol.FrameTasks,
				Channel:   protocol.ProjectChannel(row.ProjectID, protocol.ChannelTasks),
				ProjectID: row.ProjectID,
				Payload:   json.RawMessage(payload),
			})
		}
	case events.EventProjectionChanged:
		if row.ProjectID != "" {
			h.publishJSON(protocol.ProjectChannel(row.ProjectID, protocol.ChannelProjection), protocol.RealtimeFrame{
				Type:      protocol.FrameProjection,
				Channel:   protocol.ProjectChannel(row.ProjectID, protocol.ChannelProjection),
				ProjectID: row.ProjectID,
				Payload:   json.RawMessage(payload),
			})
		}
	default:
		// 未识别事件必须可见：静默吞掉会让新事件类型「发了但没人收到」且无任何线索。
		logger.L().Warn("协作 outbox 未识别的事件类型",
			zap.String("event_type", row.EventType), zap.Int64("outbox_id", row.ID))
	}
}

// publishActivityEvent 把成员/邀请变更合并到 activity 通道帧（event 字段区分事件语义）。
func (h *Hub) publishActivityEvent(projectID, eventName string, payload []byte) {
	if projectID == "" {
		return
	}
	out := map[string]json.RawMessage{}
	if len(payload) > 0 {
		var p map[string]json.RawMessage
		if json.Unmarshal(payload, &p) == nil {
			for k, v := range p {
				out[k] = v
			}
		}
	}
	out["event"] = mustRaw(eventName)
	if _, ok := out["projectId"]; !ok {
		out["projectId"] = mustRaw(projectID)
	}
	channel := protocol.ProjectChannel(projectID, protocol.ChannelActivity)
	h.publishJSON(channel, protocol.RealtimeFrame{
		Type:      protocol.FrameActivity,
		Channel:   channel,
		ProjectID: projectID,
		Payload:   mustRaw(out),
	})
}

func (h *Hub) publishChatEvent(projectID, eventName string, payload []byte, field string) {
	if projectID == "" {
		return
	}
	var p map[string]json.RawMessage
	if json.Unmarshal(payload, &p) != nil {
		return
	}
	out := map[string]json.RawMessage{
		"event": mustRaw(eventName),
	}
	if raw, ok := p[field]; ok {
		out[field] = raw
	} else {
		out["data"] = json.RawMessage(payload)
	}
	channel := protocol.ProjectChannel(projectID, protocol.ChannelChat)
	h.publishJSON(channel, protocol.RealtimeFrame{
		Type:      protocol.FrameChat,
		Channel:   channel,
		ProjectID: projectID,
		Payload:   mustRaw(out),
	})
}

// revokeProjectAccess 在成员被移除/离开后撤销其该项目全部订阅并通知客户端。
// 多实例下同时通过总线通知其他实例执行本地撤销。
func (h *Hub) revokeProjectAccess(userID uint64, projectID string) {
	if userID == 0 || projectID == "" {
		return
	}
	h.revokeLocalProjectAccess(userID, projectID)
	if h.bus != nil {
		raw, err := json.Marshal(busEnvelope{
			Origin: h.busID, Kind: "revoke", UserID: userID, ProjectID: projectID,
		})
		if err == nil {
			if err := h.bus.Publish(context.Background(), raw); err != nil {
				logger.L().Warn("协作撤销广播失败", zap.Error(err))
			}
		}
	}
}

// revokeLocalProjectAccess 仅撤销本实例上的订阅（不触发总线广播）。
func (h *Hub) revokeLocalProjectAccess(userID uint64, projectID string) {
	if userID == 0 || projectID == "" {
		return
	}
	var affected []*Client
	h.mu.Lock()
	for c := range h.clients {
		if c.userID != userID {
			continue
		}
		removedAny := false
		for ch := range c.subs {
			parsed := protocol.ParseChannel(ch)
			if parsed == nil || parsed.Scope != "project" || parsed.ProjectID != projectID {
				continue
			}
			delete(c.subs, ch)
			if set, ok := h.channels[ch]; ok {
				delete(set, c)
				if len(set) == 0 {
					delete(h.channels, ch)
				}
			}
			removedAny = true
		}
		if removedAny {
			delete(c.projectSubs, projectID)
			if users := h.presence[projectID]; users != nil {
				delete(users, userID)
				if len(users) == 0 {
					delete(h.presence, projectID)
				}
			}
			affected = append(affected, c)
		}
	}
	h.mu.Unlock()
	for _, c := range affected {
		h.sendError(c, "", protocol.ErrForbidden, "你已被移出该项目")
	}
	h.broadcastPresence(projectID)
}

// ── 全局单例与 HTTP 入口 ─────────────────────────────────────────────────────

var (
	defaultHubOnce sync.Once
	defaultHubInst *Hub
)

// DefaultHub 返回生产单例（使用 Postgres RoomStore + 可选 Redis 票据存储）。
func DefaultHub() *Hub {
	defaultHubOnce.Do(func() {
		defaultHubInst = NewHub(HubOptions{
			TicketStore: NewTicketStore(db.RDB),
			RoomManager: NewRoomManager(NewPGRoomStore(db.DB), RoomManagerOptions{
				InstanceID: defaultInstanceID(),
			}),
			Bus: newRedisFrameBus(),
		})
	})
	return defaultHubInst
}

func defaultInstanceID() string {
	// 实例标识必须稳定：同一实例重启后复用 owner 身份走续租，避免旧租约未过期时
	// 被自己的上一进程租约挡住（ErrRoomBusy）。多实例部署必须显式配置不同 LD_INSTANCE_ID。
	if v := strings.TrimSpace(os.Getenv("LD_INSTANCE_ID")); v != "" {
		return v
	}
	host, _ := os.Hostname()
	if host == "" {
		host = "api"
	}
	return host
}

// UpgradeHTTP 是注册到路由上的 WebSocket 升级处理器。
func UpgradeHTTP(w http.ResponseWriter, r *http.Request) {
	DefaultHub().ServeWS(w, r)
}

// StartDefaultOutbox 启动默认 Hub 的 outbox 分发与跨实例广播订阅。
func StartDefaultOutbox() {
	hub := DefaultHub()
	hub.StartBus()
	hub.StartOutbox()
}
