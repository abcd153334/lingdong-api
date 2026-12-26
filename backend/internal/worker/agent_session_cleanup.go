package worker

import (
	"context"
	"sync/atomic"
	"time"

	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/db"
)

const (
	agentSessionCleanupInterval = 6 * time.Hour
	agentSessionRetention       = 30 * 24 * time.Hour
	agentSessionCleanupBatch    = 200
)

// AgentSessionCleanupJob 清理超期的 .agent/sessions/** 内部运行态路径。
//
// 内部态不计用户 billable，但受每项目内部字节上限约束；过期会话回收可避免
// 旧会话长期占满上限导致执行节点无法写入新会话。
type AgentSessionCleanupJob struct {
	last atomic.Int64
}

func NewAgentSessionCleanupJob() *AgentSessionCleanupJob { return &AgentSessionCleanupJob{} }
func (*AgentSessionCleanupJob) Name() string             { return "agent_session_cleanup" }
func (*AgentSessionCleanupJob) Interval() time.Duration  { return agentSessionCleanupInterval }
func (j *AgentSessionCleanupJob) LastCount() int         { return int(j.last.Load()) }

func (j *AgentSessionCleanupJob) Run(ctx context.Context) error {
	if db.DB == nil {
		return nil
	}
	svc := blobs.NewService(db.DB)
	n, err := svc.PruneExpiredAgentSessions(ctx, time.Now().Add(-agentSessionRetention), agentSessionCleanupBatch)
	j.last.Store(int64(n))
	return err
}
