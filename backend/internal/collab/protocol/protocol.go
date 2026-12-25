// Package protocol 定义画布协作的跨端契约（HTTP DTO + WebSocket 帧）。
// TS 侧对应实现见 packages/collab-client/src/protocol.ts。
// 修改本文件必须同步 TS 侧并补充契约测试。
package protocol

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

const (
	Version                  = 2
	WSSubprotocol            = "ld-collab.v2"
	TicketSubprotocolPrefix  = "ticket."
	RealtimePath             = "/api/canvas/realtime"
	RealtimeDesktopPath      = "/api/canvas-desktop/realtime"
	MaxProjectIDBytes        = 32
	MaxDocFrameUpdateBytes   = 512 * 1024
	MaxJSONFrameBytes        = 64 * 1024
	DefaultHeartbeatInterval = 15 // 秒
	DefaultHeartbeatTimeout  = 45 // 秒
)

// 角色枚举（唯一真相：project_members.role）。
const (
	RoleOwner  = "owner"
	RoleAdmin  = "admin"
	RoleEditor = "editor"
	RoleViewer = "viewer"
)

// 通道类型。
const (
	ChannelDoc        = "doc"
	ChannelPresence   = "presence"
	ChannelTasks      = "tasks"
	ChannelProjection = "projection"
	ChannelChat       = "chat"
	ChannelActivity   = "activity"
	ChannelNotify     = "notify"
	// ChannelStream 是用户级流式通道（LLM 文本增量与长任务进度帧）。
	ChannelStream = "stream"
)

// WS 帧类型。
const (
	FrameHello          = "hello"
	FrameSubscribe      = "subscribe"
	FrameUnsubscribe    = "unsubscribe"
	FrameSubscribed     = "subscribed"
	FrameUnsubscribed   = "unsubscribed"
	FramePing           = "ping"
	FramePong           = "pong"
	FrameDocSync        = "doc_sync"
	FrameDocAck         = "doc_ack"
	FrameDocStateVector = "doc_state_vector"
	FrameResyncRequired = "resync_required"
	FramePresence       = "presence"
	FrameTasks          = "tasks"
	FrameProjection     = "projection"
	FrameChat           = "chat"
	FrameActivity       = "activity"
	FrameNotify         = "notify"
	FrameStream         = "stream"
	// FrameStorage 是用户级存储用量失效通知（复用 notify 通道；旧客户端按类型忽略）。
	FrameStorage = "storage"
	FrameResume         = "resume"
	FrameError          = "error"
)

// WS 错误码。
const (
	ErrUnauthorized   = "unauthorized"
	ErrForbidden      = "forbidden"
	ErrNotFound       = "not_found"
	ErrInvalidFrame   = "invalid_frame"
	ErrProtocolVer    = "protocol_version"
	ErrRateLimited    = "rate_limited"
	ErrSlowConsumer   = "slow_consumer"
	ErrResyncRequired = "resync_required"
	ErrInternal       = "internal"
)

// 文档二进制帧头。
const (
	DocBinaryFrameVersion   byte = 1
	DocBinaryFrameKindUpdat byte = 1
)

// ErrMalformedFrame 表示跨端帧/通道格式非法（区别于错误码 ErrInvalidFrame）。
var ErrMalformedFrame = errors.New("protocol: invalid frame")

// RealtimeFrame 是文本 JSON 帧的统一信封。
type RealtimeFrame struct {
	Type      string          `json:"type"`
	ID        string          `json:"id,omitempty"`
	Channel   string          `json:"channel,omitempty"`
	ProjectID string          `json:"projectId,omitempty"`
	Seq       *int64          `json:"seq,omitempty"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Error     *RealtimeError  `json:"error,omitempty"`
}

type RealtimeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func NewErrorFrame(code, message string, reqID string) RealtimeFrame {
	return RealtimeFrame{
		Type:  FrameError,
		ID:    reqID,
		Error: &RealtimeError{Code: code, Message: message},
	}
}

type SubscribePayload struct {
	Resume      *ResumeCursor `json:"resume,omitempty"`
	StateVector string        `json:"stateVector,omitempty"`
}

type ResumeCursor struct {
	LastSeq *int64 `json:"lastSeq,omitempty"`
}

type RealtimeTicketResponse struct {
	Ticket              string `json:"ticket"`
	ExpiresAt           string `json:"expiresAt"`
	ProtocolVersion     int    `json:"protocolVersion"`
	HeartbeatIntervalMs int    `json:"heartbeatIntervalMs"`
	HeartbeatTimeoutMs  int    `json:"heartbeatTimeoutMs"`
}

// ParsedChannel 描述订阅通道的解析结果。
type ParsedChannel struct {
	Scope     string // project | user
	ProjectID string
	UserID    uint64
	Kind      string // doc/presence/tasks/projection/chat/activity/notify
}

var (
	projectChannelRe = regexp.MustCompile(`^project:([A-Za-z0-9_-]{1,32}):(doc|presence|tasks|projection|chat|activity)$`)
	userChannelRe    = regexp.MustCompile(`^user:(\d+):(notify|stream)$`)
)

// ParseChannel 解析并校验通道名；非法返回 nil。
func ParseChannel(channel string) *ParsedChannel {
	if m := projectChannelRe.FindStringSubmatch(channel); m != nil {
		return &ParsedChannel{Scope: "project", ProjectID: m[1], Kind: m[2]}
	}
	if m := userChannelRe.FindStringSubmatch(channel); m != nil {
		uid, err := strconv.ParseUint(m[1], 10, 64)
		if err != nil || uid == 0 {
			return nil
		}
		return &ParsedChannel{Scope: "user", UserID: uid, Kind: m[2]}
	}
	return nil
}

func ProjectChannel(projectID, kind string) string {
	return "project:" + projectID + ":" + kind
}

func UserNotifyChannel(userID uint64) string {
	return "user:" + strconv.FormatUint(userID, 10) + ":notify"
}

// UserStreamChannel 是用户级流式通道（LLM 增量与长任务进度）。
func UserStreamChannel(userID uint64) string {
	return "user:" + strconv.FormatUint(userID, 10) + ":stream"
}

// EncodeDocUpdateFrame 编码文档二进制帧：[version:1][kind:1][pidLen:1][pid][update]。
func EncodeDocUpdateFrame(projectID string, update []byte) ([]byte, error) {
	pid := []byte(projectID)
	if len(pid) == 0 || len(pid) > 255 {
		return nil, ErrMalformedFrame
	}
	out := make([]byte, 3+len(pid)+len(update))
	out[0] = DocBinaryFrameVersion
	out[1] = DocBinaryFrameKindUpdat
	out[2] = byte(len(pid))
	copy(out[3:], pid)
	copy(out[3+len(pid):], update)
	return out, nil
}

// DecodeDocUpdateFrame 解码文档二进制帧；非法返回 ErrInvalidFrame。
func DecodeDocUpdateFrame(frame []byte) (projectID string, update []byte, err error) {
	if len(frame) < 4 || frame[0] != DocBinaryFrameVersion || frame[1] != DocBinaryFrameKindUpdat {
		return "", nil, ErrMalformedFrame
	}
	pidLen := int(frame[2])
	if pidLen == 0 || len(frame) < 3+pidLen {
		return "", nil, ErrMalformedFrame
	}
	pid := string(frame[3 : 3+pidLen])
	if strings.ContainsRune(pid, '\n') {
		return "", nil, ErrMalformedFrame
	}
	return pid, frame[3+pidLen:], nil
}

// ── HTTP DTO（JSON tag 与 TS 侧一一对应）─────────────────────────────────────

type PublicUserCard struct {
	UserID           uint64 `json:"userId"`
	Username         string `json:"username"`
	Avatar           string `json:"avatar"`
	MaskedIdentifier string `json:"maskedIdentifier,omitempty"`
}

type ProjectMemberView struct {
	UserID    uint64  `json:"userId"`
	Username  string  `json:"username"`
	Avatar    string  `json:"avatar"`
	Role      string  `json:"role"`
	JoinedAt  string  `json:"joinedAt"`
	InvitedBy *uint64 `json:"invitedBy,omitempty"`
	Status    int16   `json:"status,omitempty"`
	IsOwner   bool    `json:"isOwner,omitempty"`
}

type CreateDirectInvitationRequest struct {
	IdentifierType string `json:"identifierType"`
	Identifier     string `json:"identifier"`
	Role           string `json:"role"`
}

type DirectInvitationResponse struct {
	Member        ProjectMemberView `json:"member"`
	AlreadyMember bool              `json:"alreadyMember"`
	InvitationID  string            `json:"invitationId,omitempty"`
}

type CreateLinkInvitationRequest struct {
	Role             string `json:"role"`
	ExpiresInSeconds *int64 `json:"expiresInSeconds,omitempty"`
	MaxUses          *int   `json:"maxUses,omitempty"`
}

type ProjectInvitationView struct {
	ID           string  `json:"id"`
	ProjectID    string  `json:"projectId"`
	Kind         string  `json:"kind"`
	Role         string  `json:"role"`
	InviterID    uint64  `json:"inviterId"`
	InviterName  string  `json:"inviterName,omitempty"`
	TargetUserID *uint64 `json:"targetUserId,omitempty"`
	TokenPrefix  string  `json:"tokenPrefix,omitempty"`
	ExpiresAt    *string `json:"expiresAt,omitempty"`
	MaxUses      *int    `json:"maxUses,omitempty"`
	UsedCount    int     `json:"usedCount"`
	RevokedAt    *string `json:"revokedAt,omitempty"`
	CreatedAt    string  `json:"createdAt"`
	LastUsedAt   *string `json:"lastUsedAt,omitempty"`
}

type CreateLinkInvitationResponse struct {
	Invitation ProjectInvitationView `json:"invitation"`
	Token      string                `json:"token"`
	URL        string                `json:"url"`
}

type InvitationPreview struct {
	ProjectID     string         `json:"projectId"`
	ProjectName   string         `json:"projectName"`
	Owner         PublicUserCard `json:"owner"`
	Role          string         `json:"role"`
	ExpiresAt     *string        `json:"expiresAt,omitempty"`
	AlreadyMember bool           `json:"alreadyMember"`
	MemberRole    string         `json:"memberRole,omitempty"`
}

type AcceptInvitationResponse struct {
	ProjectID     string `json:"projectId"`
	Role          string `json:"role"`
	AlreadyMember bool   `json:"alreadyMember"`
}

type UpdateMemberRoleRequest struct {
	Role string `json:"role"`
}

type TransferOwnershipRequest struct {
	UserID       uint64 `json:"userId"`
	NewOwnerRole string `json:"newOwnerRole"`
}

type ChatAttachment struct {
	BlobID string `json:"blobId"`
	Mime   string `json:"mime"`
	Size   int64  `json:"size"`
	Name   string `json:"name,omitempty"`
}

type ChatMessageBody struct {
	Text string `json:"text,omitempty"`
}

type ChatMessageView struct {
	ID              string           `json:"id"`
	ProjectID       string           `json:"projectId"`
	Seq             int64            `json:"seq"`
	ClientMessageID string           `json:"clientMessageId,omitempty"`
	SenderID        uint64           `json:"senderId"`
	SenderName      string           `json:"senderName,omitempty"`
	SenderAvatar    string           `json:"senderAvatar,omitempty"`
	Kind            string           `json:"kind"`
	Body            ChatMessageBody  `json:"body"`
	ReplyTo         string           `json:"replyTo,omitempty"`
	Mentions        []uint64         `json:"mentions,omitempty"`
	Attachments     []ChatAttachment `json:"attachments,omitempty"`
	CreatedAt       string           `json:"createdAt"`
	RecalledAt      *string          `json:"recalledAt,omitempty"`
	DeletedAt       *string          `json:"deletedAt,omitempty"`
}

type SendChatMessageRequest struct {
	ClientMessageID string           `json:"clientMessageId"`
	Text            string           `json:"text"`
	ReplyTo         string           `json:"replyTo,omitempty"`
	Mentions        []uint64         `json:"mentions,omitempty"`
	Attachments     []ChatAttachment `json:"attachments,omitempty"`
}

type ChatHistoryResponse struct {
	Messages    []ChatMessageView `json:"messages"`
	NextCursor  *int64            `json:"nextCursor,omitempty"`
	LastReadSeq int64             `json:"lastReadSeq"`
	LatestSeq   int64             `json:"latestSeq"`
}

type UserNotificationView struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	Payload   map[string]any `json:"payload"`
	ReadAt    *string        `json:"readAt,omitempty"`
	CreatedAt string         `json:"createdAt"`
}

type ProjectActivityView struct {
	ID        string         `json:"id"`
	ProjectID string         `json:"projectId"`
	ActorID   uint64         `json:"actorId"`
	ActorName string         `json:"actorName,omitempty"`
	Action    string         `json:"action"`
	Target    string         `json:"target,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	CreatedAt string         `json:"createdAt"`
}

type PresenceMemberState struct {
	UserID      uint64 `json:"userId"`
	Username    string `json:"username,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
	DeviceCount int    `json:"deviceCount"`
}

type PresenceSnapshotPayload struct {
	Members []PresenceMemberState `json:"members"`
}
