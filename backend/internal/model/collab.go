package model

import "time"

// 本文件是「画布多端团队实时协作」的新增数据模型（总方案 §5.2）。
// 原则：每类状态只有一个权威表；旧表在阶段 4/5 迁移后删除，不与新表双写。

// 角色枚举唯一真相（project_members.role）。
const (
	ProjectRoleOwner  = "owner"
	ProjectRoleAdmin  = "admin"
	ProjectRoleEditor = "editor"
	ProjectRoleViewer = "viewer"
)

// 邀请类型。
const (
	InvitationKindDirect = "direct"
	InvitationKindLink   = "link"
)

// 任务状态。
const (
	CanvasTaskStatusQueued    = "queued"
	CanvasTaskStatusRunning   = "running"
	CanvasTaskStatusSucceeded = "succeeded"
	CanvasTaskStatusFailed    = "failed"
	CanvasTaskStatusCanceled  = "canceled"
)

// CanvasTaskKind 是画布统一任务内核支持的全部类型（单一任务表）。
const (
	CanvasTaskKindMediaGeneration = "media_generation"
	CanvasTaskKindLocalModel      = "local_model"
	CanvasTaskKindFFmpeg          = "ffmpeg"
	CanvasTaskKindAgentRun        = "agent_run"
	CanvasTaskKindPrevizRun       = "previz_run"
	CanvasTaskKindKiln            = "kiln"
)

// ProjectMember 是项目成员与角色的唯一真相表。
// 唯一 owner 由 db/indexes.go 的部分唯一索引 uq_project_members_owner 保证。
type ProjectMember struct {
	ProjectID string    `gorm:"size:26;primaryKey"`
	UserID    uint64    `gorm:"primaryKey"`
	Role      string    `gorm:"size:16;not null"`
	InvitedBy *uint64   `gorm:"column:invited_by"`
	JoinedAt  time.Time `gorm:"type:timestamptz;not null"`
	UpdatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (ProjectMember) TableName() string { return "project_members" }

// ProjectInvitation 记录直接邀请与邀请链接。
// 链接 token 只保存 SHA-256 哈希与前缀，明文只在创建响应返回一次。
type ProjectInvitation struct {
	ID           string     `gorm:"size:26;primaryKey"`
	ProjectID    string     `gorm:"size:26;not null"`
	InviterID    uint64     `gorm:"not null"`
	Kind         string     `gorm:"size:16;not null"`
	TargetUserID *uint64    `gorm:"column:target_user_id"`
	Role         string     `gorm:"size:16;not null"`
	TokenHash    []byte     `gorm:"column:token_hash;type:bytea"`
	TokenPrefix  string     `gorm:"size:16;not null;default:''"`
	ExpiresAt    *time.Time `gorm:"type:timestamptz"`
	MaxUses      *int
	UsedCount    int        `gorm:"not null;default:0"`
	RevokedAt    *time.Time `gorm:"type:timestamptz"`
	CreatedAt    time.Time  `gorm:"type:timestamptz;not null"`
	LastUsedAt   *time.Time `gorm:"type:timestamptz"`
	UpdatedAt    time.Time  `gorm:"type:timestamptz;not null"`
}

func (ProjectInvitation) TableName() string { return "project_invitations" }

// UserNotification 是持久化通知（离线保留，多设备已读同步）。
type UserNotification struct {
	ID        string     `gorm:"size:26;primaryKey"`
	UserID    uint64     `gorm:"not null"`
	Type      string     `gorm:"size:48;not null"`
	Payload   JSON       `gorm:"type:jsonb;not null;default:'{}'"`
	ReadAt    *time.Time `gorm:"type:timestamptz"`
	CreatedAt time.Time  `gorm:"type:timestamptz;not null"`
}

func (UserNotification) TableName() string { return "user_notifications" }

// ProjectActivity 是项目级只追加审计。
type ProjectActivity struct {
	ID        string    `gorm:"size:26;primaryKey"`
	ProjectID string    `gorm:"size:26;not null"`
	ActorID   uint64    `gorm:"not null;default:0"`
	Action    string    `gorm:"size:64;not null"`
	Target    string    `gorm:"size:128;not null;default:''"`
	Metadata  JSON      `gorm:"type:jsonb;not null;default:'{}'"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (ProjectActivity) TableName() string { return "project_activity" }

// ProjectChatMessage 是项目聊天消息（服务端分配单调 seq）。
type ProjectChatMessage struct {
	ID              string    `gorm:"size:26;primaryKey"`
	ProjectID       string    `gorm:"size:26;not null"`
	Seq             int64     `gorm:"not null"`
	ClientMessageID string    `gorm:"size:64;not null;default:''"`
	SenderID        uint64    `gorm:"not null"`
	Kind            string    `gorm:"size:16;not null;default:'text'"`
	Body            JSON      `gorm:"type:jsonb;not null;default:'{}'"`
	ReplyTo         *string   `gorm:"size:26"`
	Mentions        JSON      `gorm:"type:jsonb;not null;default:'[]'"`
	Attachments     JSON      `gorm:"type:jsonb;not null;default:'[]'"`
	CreatedAt       time.Time `gorm:"type:timestamptz;not null"`
	// 历史字段：消息编辑已下线，保留列兼容存量数据，不再读写。
	EditedAt   *time.Time `gorm:"type:timestamptz"`
	DeletedAt  *time.Time `gorm:"type:timestamptz"`
	RecalledAt *time.Time `gorm:"type:timestamptz"`
}

func (ProjectChatMessage) TableName() string { return "project_chat_messages" }

// ProjectChatRead 是成员在项目聊天中的已读水位。
type ProjectChatRead struct {
	ProjectID   string    `gorm:"size:26;primaryKey"`
	UserID      uint64    `gorm:"primaryKey"`
	LastReadSeq int64     `gorm:"not null;default:0"`
	UpdatedAt   time.Time `gorm:"type:timestamptz;not null"`
}

func (ProjectChatRead) TableName() string { return "project_chat_reads" }

// CollabRoom 是项目文档 Room 的 owner 租约与版本水位（多实例 fencing）。
type CollabRoom struct {
	ProjectID       string     `gorm:"size:26;primaryKey"`
	OwnerInstance   string     `gorm:"size:64;not null;default:''"`
	OwnerEpoch      int64      `gorm:"not null;default:0"`
	LeaseUntil      *time.Time `gorm:"type:timestamptz"`
	LastSeq         int64      `gorm:"not null;default:0"`
	SnapshotVersion int64      `gorm:"not null;default:0"`
	UpdatedAt       time.Time  `gorm:"type:timestamptz;not null"`
}

func (CollabRoom) TableName() string { return "collab_rooms" }

// DocUpdate 是 userDoc 的追加式 Yjs V1 增量日志。
type DocUpdate struct {
	ID        int64     `gorm:"primaryKey;autoIncrement"`
	ProjectID string    `gorm:"size:26;not null"`
	Seq       int64     `gorm:"not null"`
	Update    []byte    `gorm:"type:bytea;not null"`
	AuthorID  uint64    `gorm:"not null;default:0"`
	ClientID  uint64    `gorm:"not null;default:0"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (DocUpdate) TableName() string { return "doc_updates" }

// DocSnapshot 是 userDoc 的完整状态快照（V1 update 字节）。
type DocSnapshot struct {
	ProjectID string    `gorm:"size:26;primaryKey"`
	Version   int64     `gorm:"primaryKey"`
	State     []byte    `gorm:"type:bytea;not null"`
	LastSeq   int64     `gorm:"not null;default:0"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (DocSnapshot) TableName() string { return "doc_snapshots" }

// CanvasTask 是画布唯一任务表（服务端任务内核与 worker 执行面共用）。
type CanvasTask struct {
	ID              string  `gorm:"size:26;primaryKey"`
	ProjectID       string  `gorm:"size:26;not null"`
	CanvasID        string  `gorm:"size:64;not null;default:''"`
	NodeID          string  `gorm:"size:64;not null;default:''"`
	Kind            string  `gorm:"size:32;not null"`
	MediaType       string  `gorm:"size:16;not null;default:''"`
	ModelEntryID    string  `gorm:"size:128;not null;default:''"`
	Params          JSON    `gorm:"type:jsonb;not null;default:'{}'"`
	BatchID         *string `gorm:"size:26"`
	IdempotencyKey  string  `gorm:"size:128;not null;default:''"`
	CreatedBy       uint64  `gorm:"not null"`
	PayerUserID     uint64  `gorm:"not null"`
	Status          string  `gorm:"size:16;not null;default:'queued'"`
	Progress        *int
	WorkerID        string     `gorm:"size:64;not null;default:''"`
	LeaseExpiresAt  *time.Time `gorm:"type:timestamptz"`
	FenceToken      int64      `gorm:"not null;default:0"`
	Attempt         int        `gorm:"not null;default:0"`
	MaxAttempts     int        `gorm:"not null;default:1"`
	ResultArtifacts JSON       `gorm:"type:jsonb;not null;default:'[]'"`
	// ExecState 是执行器内部状态（上游任务号、通道、待入库产物等），只供执行器续跑使用，不对外暴露。
	ExecState JSON `gorm:"type:jsonb;not null;default:'{}'"`
	// AmountMicro 是创建时冻结的预估金额（微）：成员限额统计与对账引用；价格快照在 billing 侧锁定。
	AmountMicro  int64  `gorm:"not null;default:0"`
	ErrorCode    string `gorm:"size:64;not null;default:''"`
	ErrorMessage string `gorm:"type:text;not null;default:''"`
	BillingRef   string `gorm:"size:128;not null;default:''"`
	// BillingSettlePending：终态已提交但结算失败，待周期补偿任务重试（只追加字段）。
	BillingSettlePending bool       `gorm:"not null;default:false"`
	CreatedAt            time.Time  `gorm:"type:timestamptz;not null"`
	StartedAt            *time.Time `gorm:"type:timestamptz"`
	FinishedAt           *time.Time `gorm:"type:timestamptz"`
}

func (CanvasTask) TableName() string { return "canvas_tasks" }

// CanvasTaskBatch 表示同节点一次生成批次（多子任务并行 retake）。
type CanvasTaskBatch struct {
	ID             string     `gorm:"size:26;primaryKey"`
	ProjectID      string     `gorm:"size:26;not null"`
	CanvasID       string     `gorm:"size:64;not null;default:''"`
	NodeID         string     `gorm:"size:64;not null;default:''"`
	Kind           string     `gorm:"size:32;not null"`
	CreatedBy      uint64     `gorm:"not null"`
	IdempotencyKey string     `gorm:"size:128;not null;default:''"`
	Status         string     `gorm:"size:16;not null;default:'active'"`
	CreatedAt      time.Time  `gorm:"type:timestamptz;not null"`
	FinishedAt     *time.Time `gorm:"type:timestamptz"`
}

func (CanvasTaskBatch) TableName() string { return "canvas_task_batches" }

// NodeGenerationGuard 保证同一节点同时只有一个活跃批次。
type NodeGenerationGuard struct {
	ProjectID     string    `gorm:"size:26;primaryKey"`
	CanvasID      string    `gorm:"size:64;primaryKey"`
	NodeID        string    `gorm:"size:64;primaryKey"`
	ActiveBatchID *string   `gorm:"size:26"`
	UpdatedAt     time.Time `gorm:"type:timestamptz;not null"`
}

func (NodeGenerationGuard) TableName() string { return "node_generation_guards" }

// TaskOutbox 是任务/团队/聊天事件的可靠 outbox。
type TaskOutbox struct {
	ID        int64     `gorm:"primaryKey;autoIncrement"`
	ProjectID string    `gorm:"size:26;not null;default:''"`
	TaskID    string    `gorm:"size:26;not null;default:''"`
	EventType string    `gorm:"size:64;not null"`
	Payload   JSON      `gorm:"type:jsonb;not null;default:'{}'"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
	// ClaimedAt/ClaimedBy：多实例分发认领（只追加字段）；超时未完成的认领可被重新认领。
	ClaimedAt   *time.Time `gorm:"type:timestamptz"`
	ClaimedBy   string     `gorm:"size:64;not null;default:''"`
	ProcessedAt *time.Time `gorm:"type:timestamptz"`
}

func (TaskOutbox) TableName() string { return "task_outbox" }

// ProjectBlob 是项目与不可变 blob 的归属与权限关联。
//
// blobs 以 sha256 全局去重，同一内容可被多个项目引用；项目可见性/读取权限
// 由本表裁决，避免仅凭 sha 跨项目读取。归属不等于引用：对象是否存活由
// workspace_paths / project_outputs / 活跃聊天附件的 live ref 决定，回收时清理。
type ProjectBlob struct {
	ProjectID string    `gorm:"size:26;primaryKey"`
	BlobID    string    `gorm:"size:64;primaryKey"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (ProjectBlob) TableName() string { return "project_blobs" }

// ProjectUploadPending 是项目 blob 上传的「预留 + 待绑定」账本。
//
// 客户端两步上传（POST /blobs → PUT /paths 或聊天消息落库）之间，对象已写入
// 但尚无 live ref；本表记录这段窗口的字节，使配额预检/写后校验与实际上传量一致。
// BlobID 为空表示正在流式上传的预留，Put 成功后回填 sha256；路径/聊天绑定或
// Blob 回收时删除对应行。它不改变 ProjectBlob 的归属语义，也不参与路径豁免判断。
type ProjectUploadPending struct {
	ID        string    `gorm:"primaryKey;size:26"`
	ProjectID string    `gorm:"size:26;not null"`
	BlobID    string    `gorm:"size:64;not null;default:''"`
	SizeBytes int64     `gorm:"not null"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null"`
	UpdatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (ProjectUploadPending) TableName() string { return "project_upload_pending" }

// Blob 是内容寻址不可变对象元数据（字节在对象存储）。
type Blob struct {
	Sha256 string `gorm:"column:sha256;size:64;primaryKey"`
	Size   int64  `gorm:"not null;default:0"`
	Mime   string `gorm:"size:128;not null;default:''"`
	// 存储定位三元组（与 storage.Ref 对齐；读/删只认记录，不读当前配置）。
	Backend    string    `gorm:"size:32;not null;default:''"`
	Bucket     string    `gorm:"size:128;not null;default:''"`
	StorageKey string    `gorm:"size:256;not null;default:''"`
	OwnerID    uint64    `gorm:"not null;default:0"`
	Source     string    `gorm:"size:32;not null;default:''"`
	CreatedAt  time.Time `gorm:"type:timestamptz;not null"`
	// LastUsedAt 是最近一次被 Put 复用或创建的时间；旧对象在宽限期后才允许回收。
	LastUsedAt time.Time `gorm:"type:timestamptz;not null;default:now()"`
	// DeletingAt 非空表示已进入两阶段回收墓碑：对读写/引用入口不可见，待对象确认删除后删行。
	DeletingAt *time.Time `gorm:"type:timestamptz"`
}

func (Blob) TableName() string { return "blobs" }

// WorkspacePath 是项目工作区路径索引（只由服务端命令修改，指向不可变 blob）。
type WorkspacePath struct {
	ProjectID string    `gorm:"size:26;primaryKey"`
	Path      string    `gorm:"size:512;primaryKey"`
	Kind      string    `gorm:"size:16;not null;default:'file'"`
	BlobID    string    `gorm:"size:64;not null;default:''"`
	Version   int64     `gorm:"not null;default:1"`
	UpdatedBy uint64    `gorm:"not null;default:0"`
	UpdatedAt time.Time `gorm:"type:timestamptz;not null"`
}

func (WorkspacePath) TableName() string { return "workspace_paths" }

// CanvasTaskMessage 是统一任务内核下执行节点与浏览器之间的邮箱（agent/previz 的
// stop/steer/answer/tool-result 等），以 canvas_tasks.id + run_id 关联（替代旧 canvas_job_messages）。
type CanvasTaskMessage struct {
	ID          uint64     `gorm:"primaryKey"`
	TaskID      string     `gorm:"size:26;not null;index"`
	RunID       string     `gorm:"size:64;not null;default:'';index:idx_canvas_task_messages_run,priority:1"`
	Kind        string     `gorm:"size:24;not null"`
	Body        JSON       `gorm:"type:jsonb;not null;default:'{}'"`
	DeliveredAt *time.Time `gorm:"type:timestamptz"`
	AckedAt     *time.Time `gorm:"type:timestamptz"`
	Attempts    int        `gorm:"not null;default:0"`
	ExpiresAt   time.Time  `gorm:"type:timestamptz;not null;index:idx_canvas_task_messages_run,priority:2"`
	CreatedAt   time.Time  `gorm:"type:timestamptz;not null"`
}

func (CanvasTaskMessage) TableName() string { return "canvas_task_messages" }

// CanvasTaskCall 是统一任务内核下的回调句柄（question/canvas/previz），以 task_id 关联。
type CanvasTaskCall struct {
	ID        uint64     `gorm:"primaryKey"`
	TaskID    string     `gorm:"size:26;not null;index"`
	RunID     string     `gorm:"size:64;not null;default:'';index:idx_canvas_task_calls_run,priority:1"`
	CallID    string     `gorm:"size:64;not null;uniqueIndex:uq_canvas_task_calls_call"`
	Kind      string     `gorm:"size:16;not null"`
	Payload   JSON       `gorm:"type:jsonb"`
	CreatedAt time.Time  `gorm:"type:timestamptz;not null"`
	ExpiresAt time.Time  `gorm:"type:timestamptz;not null;index:idx_canvas_task_calls_run,priority:2"`
	RepliedAt *time.Time `gorm:"type:timestamptz"`
}

func (CanvasTaskCall) TableName() string { return "canvas_task_calls" }

// CanvasRunEvent 是画布/白模助手运行期事件日志（运行期唯一真相，终态后按保留窗口清理）。
type CanvasRunEvent struct {
	RunID     string    `gorm:"size:64;primaryKey"`
	Seq       int64     `gorm:"primaryKey"`
	ProjectID string    `gorm:"size:26;not null;index:idx_canvas_run_events_project,priority:1"`
	Kind      string    `gorm:"size:16;not null"`
	Type      string    `gorm:"size:32;not null;default:''"`
	Payload   JSON      `gorm:"type:jsonb;not null"`
	CreatedAt time.Time `gorm:"type:timestamptz;not null;index:idx_canvas_run_events_created"`
}

func (CanvasRunEvent) TableName() string { return "canvas_run_events" }

// ProjectOutput 是服务端只读输出投影（节点端口 → blob）。
type ProjectOutput struct {
	ProjectID    string     `gorm:"size:26;primaryKey"`
	NodeID       string     `gorm:"size:64;primaryKey"`
	Port         string     `gorm:"size:32;primaryKey"`
	BlobID       string     `gorm:"size:64;not null;default:''"`
	Path         string     `gorm:"size:512;not null;default:''"`
	Mime         string     `gorm:"size:128;not null;default:''"`
	SourceTaskID string     `gorm:"size:26;not null;default:''"`
	Version      int64      `gorm:"not null;default:1"`
	AppliedAt    time.Time  `gorm:"type:timestamptz;not null"`
	ArchivedAt   *time.Time `gorm:"type:timestamptz"`
}

func (ProjectOutput) TableName() string { return "project_outputs" }
