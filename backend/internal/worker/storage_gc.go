package worker

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/storage"
)

// storageGCInterval：孤儿对账每天一轮。它不是时效性任务 ——
// 孤儿对象是「库外残留」，多留一天只影响成本，不影响正确性。
const storageGCInterval = 24 * time.Hour

// StorageGCJob 做「桶里有、库里没有」的对象对账。
//
// 默认**不跑**（LD_STORAGE_GC 未设置），设置了也默认 dry-run：
// 删除是自治行为，必须先让运维看清它会删什么，再显式切成 enforce。
type StorageGCJob struct{ last atomic.Int64 }

// NewStorageGCJob 构造对账任务。
func NewStorageGCJob() *StorageGCJob { return &StorageGCJob{} }

// Name 返回任务标识。
func (*StorageGCJob) Name() string { return "storage_gc" }

// Interval 返回节拍。
func (*StorageGCJob) Interval() time.Duration { return storageGCInterval }

// Run 执行一轮对账。
//
// 环境变量（唯一开关来源）：
//   - LD_STORAGE_GC=dry|enforce（未设置 = 不跑）
//   - LD_STORAGE_GC_SELFTEST=1（额外扫描 _selftest/ 前缀，供真机验证兜底清理）
func (j *StorageGCJob) Run(ctx context.Context) error {
	ref, err := storage.ActiveRef()
	if err != nil {
		return err
	}
	localMode := ref.Bucket == "" && ref.Backend == "none"
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("LD_STORAGE_GC")))
	if localMode {
		// 本地后端没有版本化/跨租户共享风险，且磁盘孤儿直接占用宿主机空间：
		// 默认 enforce（仍受受管前缀、严格形状、48h 年龄三重保护），不新增环境开关。
		mode = "enforce"
	} else {
		if mode == "" {
			return nil
		}
		if ref.Bucket == "" {
			return nil
		}
	}
	prefixes := []string{"files/", "artifacts/", "icons/", "longterm/", "works/", "app-default/", "blobs/"}
	if os.Getenv("LD_STORAGE_GC_SELFTEST") == "1" {
		prefixes = append(prefixes, "_selftest/")
	}
	rep, err := storage.RunStorageGC(ctx, storage.GCOptions{
		Buckets:  []storage.Ref{ref},
		Prefixes: prefixes,
		MinAge:   48 * time.Hour,
		Limit:    200,
		DryRun:   mode != "enforce",
		Exists:   tableKeysExist,
	})
	deleted := 0
	for _, br := range rep.ByBucket {
		deleted += br.Deleted
	}
	j.last.Store(int64(deleted))
	if err != nil {
		return err
	}
	if rep.Error != "" {
		logger.L().Warn("孤儿对账未完整执行", zap.String("error", rep.Error))
	}
	return nil
}

// LastCount 返回上一轮真正删掉的对象数。
func (j *StorageGCJob) LastCount() int { return int(j.last.Load()) }

// tableKeysExist 回答「这批 key 里哪些在库里有行」。
//
// 三张表各自承接一类前缀：uploads ← files/、files ← artifacts/、icons ← icons/。
// 用一张表查全部 key 会把「对象在 icons、行在 uploads」这种错配漏掉。
func tableKeysExist(ctx context.Context, backend, bucket string, keys []string) (map[string]bool, error) {
	out := make(map[string]bool, len(keys))
	byTable := map[string][]string{}
	for _, k := range keys {
		if table := tableOfKey(k); table != "" {
			byTable[table] = append(byTable[table], k)
		}
	}
	for table, ks := range byTable {
		backendCol, bucketCol := storageColsOf(table)
		var found []string
		q := db.DB.WithContext(ctx).Table(table).Where("storage_key IN ?", ks)
		if backend != "" {
			q = q.Where(backendCol+" = ?", backend)
		}
		if bucket != "" {
			q = q.Where(bucketCol+" = ?", bucket)
		}
		if err := q.Pluck("storage_key", &found).Error; err != nil {
			return nil, err
		}
		for _, k := range found {
			out[k] = true
		}
	}
	return out, nil
}

// storageColsOf 返回各表的后端/桶列名（blobs 表列名与其它表不同：backend/bucket）。
func storageColsOf(table string) (backendCol, bucketCol string) {
	if table == "blobs" {
		return "backend", "bucket"
	}
	return "storage_backend", "storage_bucket"
}

// tableOfKey 把对象 key 映射到承接它的表；不受管的前缀返回空串。
func tableOfKey(key string) string {
	switch {
	case strings.HasPrefix(key, "files/"):
		return "uploads"
	case strings.HasPrefix(key, "artifacts/"):
		return "files"
	case strings.HasPrefix(key, "icons/"):
		return "icons"
	case strings.HasPrefix(key, "longterm/"):
		return "longterm_files"
	case strings.HasPrefix(key, "works/"):
		return "app_default_work_assets"
	case strings.HasPrefix(key, "app-default/"):
		return "app_default_media"
	case strings.HasPrefix(key, "blobs/"):
		return "blobs"
	}
	return ""
}
