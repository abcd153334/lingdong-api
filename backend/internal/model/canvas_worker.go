package model

import "time"

// 本文件是画布执行面的保留表（D2）：
//   - `canvas_worker_instances`：执行节点注册表，能力派生与同步调用转发的唯一来源；
//   - `canvas_calls`：服务端 → 执行节点的同步请求/响应（会话 CRUD / queue / steer / command）。

// CanvasWorkerInstance 是执行节点的在线注册表。
//
// 唯一的用途有两件：① `host-capabilities` 派生「是否有可用执行节点」；
// ② 会话 CRUD 的同步转发需要地址。其余业务（长任务分发）走 canvas_tasks 租约，不读这里。
type CanvasWorkerInstance struct {
	ID      string `gorm:"size:64;primaryKey"`
	Addr    string `gorm:"size:200;not null"`
	Version string `gorm:"size:32;not null;default:''"`
	// Protocol 是协议号；不与服务端一致时拒绝发任务（避免新旧混跑）。
	Protocol int       `gorm:"not null;default:0"`
	Caps     JSON      `gorm:"type:jsonb;not null;default:'[]'"`
	Slots    int       `gorm:"not null;default:0"`
	Inflight int       `gorm:"not null;default:0"`
	LastSeen time.Time `gorm:"type:timestamptz;not null;index:idx_canvas_worker_instances_seen"`
}

func (CanvasWorkerInstance) TableName() string { return "canvas_worker_instances" }

// 画布同步调用（服务端 → 执行节点的一次请求/响应）。
//
// 为什么不用任务邮箱：会话 CRUD、queue/steer/command 这些操作**必须拿到返回值**
// （会话内容、队列快照、计划），邮箱是单向的。表 + 短轮询是最小实现：
// 服务端写 pending，worker 领走执行后写回 done/failed，服务端拿到就返回。
type CanvasCall struct {
	ID        uint64 `gorm:"primaryKey"`
	UserID    uint64 `gorm:"not null"`
	ProjectID string `gorm:"size:26;not null;default:'';index"`
	// Op 是操作名（`session.list` / `session.queue` …），worker 按它分派。
	Op        string `gorm:"size:48;not null;index:idx_canvas_calls_claim,priority:1"`
	Payload   JSON   `gorm:"type:jsonb;not null;default:'{}'"`
	Status    string `gorm:"size:12;not null;index:idx_canvas_calls_claim,priority:2"`
	Result    JSON   `gorm:"type:jsonb"`
	ErrorCode string `gorm:"size:64;not null;default:''"`
	// LeaseOwner/LeaseUntil：同一调用只被一个实例领走；实例崩了由过期回收。
	LeaseOwner string     `gorm:"size:64;not null;default:''"`
	LeaseUntil *time.Time `gorm:"type:timestamptz;index:idx_canvas_calls_claim,priority:3"`
	// TargetWorker 是会话类调用的归属实例：有活动 run 的会话必须由持有 run 的进程执行，
	// 空串表示任意 agent 实例可领。
	TargetWorker string    `gorm:"size:64;not null;default:''"`
	CreatedAt    time.Time `gorm:"type:timestamptz;not null"`
	ExpiresAt    time.Time `gorm:"type:timestamptz;not null;index"`
}

func (CanvasCall) TableName() string { return "canvas_calls" }

// 同步调用状态。
const (
	CanvasCallPending = "pending"
	CanvasCallDone    = "done"
	CanvasCallFailed  = "failed"
)
