package worker

import (
	"context"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/logger"
)

const (
	blobGCInterval       = 10 * time.Minute
	blobBucketSweepEvery = 24 * time.Hour
	blobGCBatch          = 200
)

// CanvasBlobGCJob 是云项目 blob 的统一回收任务：默认启用，无需人工开关。
//
// 每轮先 claim 无引用 blob 进墓碑，再 purge 确认对象已删除的墓碑行；
// 桶级无主对象对账每天最多一轮，先登记墓碑再走同一 purge，不直接删对象。
type CanvasBlobGCJob struct {
	last      atomic.Int64
	lastSweep atomic.Int64
}

func NewCanvasBlobGCJob() *CanvasBlobGCJob { return &CanvasBlobGCJob{} }
func (*CanvasBlobGCJob) Name() string      { return "canvas_blob_gc" }
func (*CanvasBlobGCJob) Interval() time.Duration {
	return blobGCInterval
}

// LastCount 返回上一轮真正删除的 blob 数。
func (j *CanvasBlobGCJob) LastCount() int { return int(j.last.Load()) }

func (j *CanvasBlobGCJob) Run(ctx context.Context) error {
	if db.DB == nil {
		return nil
	}
	svc := blobs.NewService(db.DB)
	now := time.Now()
	claimed, err := svc.ClaimUnreferencedBlobs(ctx, blobs.ClaimOptions{
		Limit:  blobGCBatch,
		MinAge: blobs.BlobGCGracePeriod,
		Now:    now,
	})
	if err != nil {
		return err
	}
	purged, err := svc.PurgeDeletingBlobs(ctx, blobGCBatch)
	if err != nil {
		return err
	}
	deleted := purged.Deleted
	// 桶扫描：本地后端或不支持列举时直接跳过；按天节拍避免每 10 分钟全量列举。
	lastSweep := j.lastSweep.Load()
	if lastSweep == 0 || now.Sub(time.Unix(0, lastSweep)) >= blobBucketSweepEvery {
		sweep, serr := svc.SweepOrphanBlobObjects(ctx, blobs.BucketSweepOptions{
			MinAge: blobs.BlobObjectMinAge,
			Limit:  blobGCBatch,
			Now:    now,
		})
		if serr != nil {
			logger.L().Warn("blob 桶无主对象对账失败，下轮重试", zap.Error(serr))
		} else {
			j.lastSweep.Store(now.UnixNano())
			if sweep != nil && sweep.Supported && sweep.Claimed > 0 {
				if extra, perr := svc.PurgeDeletingBlobs(ctx, blobGCBatch); perr != nil {
					return perr
				} else {
					deleted += extra.Deleted
				}
			}
		}
	}
	j.last.Store(int64(deleted))
	if claimed != nil && (len(claimed.BlobIDs) > 0 || purged.Failed > 0) {
		logger.L().Info("canvas blob GC 完成",
			zap.Int("claimed", len(claimed.BlobIDs)),
			zap.Int64("claimed_bytes", claimed.Bytes),
			zap.Int("deleted", deleted),
			zap.Int("failed", purged.Failed))
	}
	return nil
}
