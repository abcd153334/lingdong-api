package blobs

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"lingdong-api/internal/model"
)

// TestConcurrentLinkProjectBlobNoDeadlock 守住并发上传同字节时的行锁升级死锁：
// 多个事务先 FOR SHARE 锁 blob 再 UPDATE last_used_at 会互相升级成 40P01；
// 改为项目行 → blob 行 FOR UPDATE 后并发引用登记必须全部成功。
func TestConcurrentLinkProjectBlobNoDeadlock(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	svc := NewService(gdb)
	now := time.Now()
	const pid = "P-LINK-CONC"
	if err := gdb.Create(&model.CanvasProject{ID: pid, Name: "p", Status: model.CanvasProjectStatusEnabled, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
		t.Fatalf("建项目失败: %v", err)
	}
	sha := strings.Repeat("f", 64)
	if err := gdb.Create(&model.Blob{Sha256: sha, Size: 1, Mime: "image/png", Backend: "none", CreatedAt: now, LastUsedAt: now}).Error; err != nil {
		t.Fatalf("建 blob 失败: %v", err)
	}
	const n = 6
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := svc.LinkProjectBlob(ctx, pid, sha); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("并发引用登记不应失败/死锁: %v", err)
	}
	var count int64
	if err := gdb.Model(&model.ProjectBlob{}).Where("project_id = ? AND blob_id = ?", pid, sha).Count(&count).Error; err != nil {
		t.Fatalf("统计引用失败: %v", err)
	}
	if count != 1 {
		t.Fatalf("同一项目同一 blob 只能有一行，实际 %d", count)
	}
}
