package worker

import (
	"context"
	"sync/atomic"
	"time"

	worksvc "lingdong-api/apps/default/service"
	"lingdong-api/internal/db"
)

// workUploadGCInterval：发布分片过期清理节拍。会话 TTL 24h，小时级清理即可。
const workUploadGCInterval = time.Hour

// WorkUploadSessionGCJob 周期清理过期作品发布上传会话、分片行与分片对象。
//
// 旧实现只在新建上传会话时惰性清理；用户放弃发布后不再新建会话，分片会长期残留。
type WorkUploadSessionGCJob struct {
	last atomic.Int64
}

func NewWorkUploadSessionGCJob() *WorkUploadSessionGCJob { return &WorkUploadSessionGCJob{} }
func (*WorkUploadSessionGCJob) Name() string             { return "work_upload_session_gc" }
func (*WorkUploadSessionGCJob) Interval() time.Duration  { return workUploadGCInterval }
func (j *WorkUploadSessionGCJob) LastCount() int         { return int(j.last.Load()) }

func (j *WorkUploadSessionGCJob) Run(ctx context.Context) error {
	if db.DB == nil {
		return nil
	}
	// CleanupExpiredWorkUploadSessions 按有界批次清理（内部每轮取上限条会话）。
	worksvc.CleanupExpiredWorkUploadSessions(ctx, db.DB.WithContext(ctx), 200)
	j.last.Add(1)
	return nil
}
