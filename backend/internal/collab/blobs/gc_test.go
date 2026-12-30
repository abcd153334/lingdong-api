package blobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/model"
)

type blobS3Stub struct {
	mu       sync.Mutex
	objects  map[string][]byte
	modified map[string]time.Time
}

func newBlobS3Stub(t *testing.T) (*blobS3Stub, *httptest.Server) {
	t.Helper()
	t.Setenv("LD_UPSTREAM_ALLOW_PRIVATE", "1")
	st := &blobS3Stub{objects: map[string][]byte{}, modified: map[string]time.Time{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		if r.URL.Query().Has("versioning") {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<VersioningConfiguration><Status>Suspended</Status></VersioningConfiguration>`)
			return
		}
		trimmed := strings.TrimPrefix(r.URL.Path, "/")
		parts := strings.SplitN(trimmed, "/", 2)
		if r.Method == http.MethodHead && len(parts) == 1 && parts[0] == "b" {
			w.WriteHeader(http.StatusOK)
			return
		}
		key := ""
		if len(parts) == 2 {
			key = parts[1]
		}
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			prefix := r.URL.Query().Get("prefix")
			type item struct {
				Key          string `xml:"Key"`
				Size         int    `xml:"Size"`
				LastModified string `xml:"LastModified"`
			}
			resp := struct {
				XMLName     xml.Name `xml:"ListBucketResult"`
				IsTruncated bool     `xml:"IsTruncated"`
				Contents    []item   `xml:"Contents"`
			}{}
			for k, b := range st.objects {
				if !strings.HasPrefix(k, prefix) {
					continue
				}
				resp.Contents = append(resp.Contents, item{
					Key: k, Size: len(b), LastModified: st.modified[k].UTC().Format(time.RFC3339),
				})
			}
			raw, _ := xml.Marshal(resp)
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write(raw)
			return
		}
		switch r.Method {
		case http.MethodHead:
			b, ok := st.objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(b)))
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			delete(st.objects, key)
			delete(st.modified, key)
			w.WriteHeader(http.StatusNoContent)
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			st.objects[key] = b
			st.modified[key] = time.Now()
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(srv.Close)
	return st, srv
}

func withBlobS3Config(t *testing.T, endpoint string) {
	t.Helper()
	prev := conf.System().All()
	raw := fmt.Sprintf(`{"active":"s3","channels":{"s3":{"endpoint":"%s","bucket":"b","access_key":"ak","secret_key":"sk","path_style":"true"}}}`, endpoint)
	conf.System().Reload(map[string]json.RawMessage{"storage": json.RawMessage(raw)})
	t.Cleanup(func() { conf.System().Reload(prev) })
}

func seedBlob(t *testing.T, gdb *gorm.DB, sha string, size int64, lastUsed time.Time, deletingAt *time.Time) {
	t.Helper()
	row := model.Blob{
		Sha256: sha, Size: size, Mime: "text/plain",
		Backend: "s3", Bucket: "b", StorageKey: "blobs/" + sha,
		CreatedAt: lastUsed, LastUsedAt: lastUsed, DeletingAt: deletingAt,
	}
	if err := gdb.Create(&row).Error; err != nil {
		t.Fatalf("建 blob %s 失败: %v", sha[:6], err)
	}
}

func testSha(ch byte) string { return strings.Repeat(string(ch), 64) }

// TestClaimUnreferencedBlobsLiveRefMatrix 覆盖唯一 live ref 口径、宽限期、归属租约与墓碑幂等。
func TestClaimUnreferencedBlobsLiveRefMatrix(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	old := now.Add(-72 * time.Hour)
	fresh := now.Add(-1 * time.Hour)
	p1 := "P_GC_LIVE_1"
	p2 := "P_GC_LIVE_2"
	for _, p := range []string{p1, p2} {
		if err := gdb.Create(&model.CanvasProject{
			ID: p, Name: p, Status: model.CanvasProjectStatusEnabled,
			Revision: 1, CreatedAt: old, UpdatedAt: old,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	// cover_blob_id 不是 live ref：只在项目封面字段上的旧 blob 应该被回收。
	coverOnly := testSha('c')
	if err := gdb.Model(&model.CanvasProject{}).Where("id = ?", p2).Update("cover_blob_id", coverOnly).Error; err != nil {
		t.Fatal(err)
	}

	pathRef := testSha('a')
	outputRef := testSha('b')
	chatActive := testSha('d')
	chatDeleted := testSha('e')
	chatRecalled := testSha('f')
	deletedProjectRef := testSha('1')
	recentLink := testSha('2')
	oldLink := testSha('3')
	young := testSha('4')
	orphan := testSha('5')
	all := []string{coverOnly, pathRef, outputRef, chatActive, chatDeleted, chatRecalled,
		deletedProjectRef, recentLink, oldLink, young, orphan}
	for i, sha := range all {
		lu := old
		if sha == young {
			lu = fresh
		}
		seedBlob(t, gdb, sha, int64(100+i), lu, nil)
	}
	if err := gdb.Create(&model.WorkspacePath{ProjectID: p1, Path: "assets/path.txt", BlobID: pathRef, Version: 1, UpdatedAt: old}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.ProjectOutput{ProjectID: p1, NodeID: "n1", Port: "out", BlobID: outputRef, AppliedAt: old}).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Create(&model.WorkspacePath{ProjectID: "P_GONE", Path: "assets/gone.txt", BlobID: deletedProjectRef, Version: 1, UpdatedAt: old}).Error; err != nil {
		t.Fatal(err)
	}
	deletedAt := old
	recalledAt := old
	msgs := []model.ProjectChatMessage{
		{ID: "m1", ProjectID: p1, Seq: 1, SenderID: 1, CreatedAt: old,
			Attachments: model.JSON([]byte(`[{"blobId":"` + chatActive + `"}]`))},
		{ID: "m2", ProjectID: p1, Seq: 2, SenderID: 1, CreatedAt: old, DeletedAt: &deletedAt,
			Attachments: model.JSON([]byte(`[{"blobId":"` + chatDeleted + `"}]`))},
		{ID: "m3", ProjectID: p1, Seq: 3, SenderID: 1, CreatedAt: old, RecalledAt: &recalledAt,
			Attachments: model.JSON([]byte(`[{"blobId":"` + chatRecalled + `"}]`))},
	}
	for i := range msgs {
		if err := gdb.Create(&msgs[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 旧归属不保护；近期归属作为上传→引用落盘的租约必须保护。
	links := []model.ProjectBlob{
		{ProjectID: p1, BlobID: oldLink, CreatedAt: old},
		{ProjectID: p1, BlobID: recentLink, CreatedAt: fresh},
	}
	for i := range links {
		if err := gdb.Create(&links[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	svc := NewService(gdb)
	res, err := svc.ClaimUnreferencedBlobs(ctx, ClaimOptions{
		Limit: 100, MinAge: BlobGCGracePeriod, LinkGrace: BlobGCGracePeriod, Now: now,
	})
	if err != nil {
		t.Fatalf("claim 失败: %v", err)
	}
	got := map[string]bool{}
	for _, sha := range res.BlobIDs {
		got[sha] = true
	}
	wantClaimed := map[string]bool{
		coverOnly: true, chatDeleted: true, chatRecalled: true,
		deletedProjectRef: true, oldLink: true, orphan: true,
	}
	for sha, want := range wantClaimed {
		if got[sha] != want {
			t.Fatalf("blob %s claim=%v，期望 %v（实际集合=%v）", sha[:6], got[sha], want, res.BlobIDs)
		}
	}
	for _, sha := range []string{pathRef, outputRef, chatActive, recentLink, young} {
		if got[sha] {
			t.Fatalf("blob %s 仍受 live ref/租约/宽限期保护，不应被 claim", sha[:6])
		}
	}
	// 墓碑行已置 deleting_at；旧归属被清，近期归属保留。
	for sha := range wantClaimed {
		var b model.Blob
		if err := gdb.Where("sha256 = ?", sha).First(&b).Error; err != nil {
			t.Fatal(err)
		}
		if b.DeletingAt == nil {
			t.Fatalf("blob %s 应已置 deleting_at", sha[:6])
		}
	}
	var oldLinkCnt, recentLinkCnt int64
	gdb.Model(&model.ProjectBlob{}).Where("blob_id = ?", oldLink).Count(&oldLinkCnt)
	gdb.Model(&model.ProjectBlob{}).Where("blob_id = ?", recentLink).Count(&recentLinkCnt)
	if oldLinkCnt != 0 || recentLinkCnt != 1 {
		t.Fatalf("归属清理不符: oldLink=%d recentLink=%d", oldLinkCnt, recentLinkCnt)
	}
	// 墓碑对所有读/写引用入口不可见。
	if _, _, _, err := svc.Open(ctx, orphan); err == nil {
		t.Fatal("Open 墓碑应视为不存在")
	}
	if _, err := svc.PutPath(ctx, p1, "assets/tombstone.txt", "file", orphan, 1, 0); err == nil {
		t.Fatal("PutPath 引用墓碑 blob 必须拒绝")
	}
	if err := svc.LinkProjectBlob(ctx, p1, orphan); err == nil {
		t.Fatal("LinkProjectBlob 引用墓碑 blob 必须拒绝")
	}
	// 再次 claim 不应重复挑中已墓碑行。
	res2, err := svc.ClaimUnreferencedBlobs(ctx, ClaimOptions{
		Limit: 100, MinAge: BlobGCGracePeriod, LinkGrace: BlobGCGracePeriod, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, sha := range res2.BlobIDs {
		if got[sha] {
			t.Fatalf("已墓碑 blob %s 不应重复 claim", sha[:6])
		}
	}
}

// TestPutPathAndClaimLockOrder 验证项目锁与 blob 锁能阻断并发引用写入和 GC 回收。
func TestPutPathAndClaimLockOrder(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	old := now.Add(-72 * time.Hour)
	p := "P_GC_LOCK_1"
	if err := gdb.Create(&model.CanvasProject{
		ID: p, Name: p, Status: model.CanvasProjectStatusEnabled,
		Revision: 1, CreatedAt: old, UpdatedAt: old,
	}).Error; err != nil {
		t.Fatal(err)
	}
	blobA := testSha('6')
	seedBlob(t, gdb, blobA, 10, old, nil)

	// 1) 删除项目持有项目行 FOR UPDATE 时，PutPath 必须等待并在项目消失后失败，不产生幽灵路径。
	tx1 := gdb.Begin()
	if tx1.Error != nil {
		t.Fatal(tx1.Error)
	}
	if err := tx1.Exec(`SELECT id FROM canvas_projects WHERE id = ? FOR UPDATE`, p).Error; err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := NewService(gdb).PutPath(ctx, p, "assets/ghost.txt", "file", blobA, 1, 0)
		done <- err
	}()
	time.Sleep(150 * time.Millisecond)
	if err := tx1.Exec(`DELETE FROM canvas_projects WHERE id = ?`, p).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx1.Commit().Error; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("项目已删除后 PutPath 必须失败")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PutPath 未在删除提交后返回")
	}
	var pathCnt int64
	gdb.Model(&model.WorkspacePath{}).Where("project_id = ?", p).Count(&pathCnt)
	if pathCnt != 0 {
		t.Fatalf("项目删除后不得出现幽灵路径，cnt=%d", pathCnt)
	}

	// 2) GC 持有 blob 行 FOR UPDATE 并置墓碑提交后，等待中的 PutPath 必须失败，不能写悬空引用。
	p2 := "P_GC_LOCK_2"
	if err := gdb.Create(&model.CanvasProject{
		ID: p2, Name: p2, Status: model.CanvasProjectStatusEnabled,
		Revision: 1, CreatedAt: old, UpdatedAt: old,
	}).Error; err != nil {
		t.Fatal(err)
	}
	blobB := testSha('7')
	seedBlob(t, gdb, blobB, 20, old, nil)
	tx2 := gdb.Begin()
	if err := tx2.Exec(`SELECT sha256 FROM blobs WHERE sha256 = ? FOR UPDATE`, blobB).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx2.Exec(`UPDATE blobs SET deleting_at = now() WHERE sha256 = ?`, blobB).Error; err != nil {
		t.Fatal(err)
	}
	done2 := make(chan error, 1)
	go func() {
		_, err := NewService(gdb).PutPath(ctx, p2, "assets/race.txt", "file", blobB, 1, 0)
		done2 <- err
	}()
	time.Sleep(150 * time.Millisecond)
	if err := tx2.Commit().Error; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done2:
		if err == nil {
			t.Fatal("blob 已置墓碑提交后 PutPath 必须失败")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PutPath 未在 GC 提交后返回")
	}
	gdb.Model(&model.WorkspacePath{}).Where("project_id = ? AND path = ?", p2, "assets/race.txt").Count(&pathCnt)
	if pathCnt != 0 {
		t.Fatal("不得写入指向墓碑 blob 的路径")
	}
}

// TestPurgeDeletingBlobsVerifiedAndRetry 覆盖对象删除确认、失败保留墓碑并排到队尾后重试成功。
func TestPurgeDeletingBlobsVerifiedAndRetry(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	stub, srv := newBlobS3Stub(t)
	withBlobS3Config(t, srv.URL)
	now := time.Now().UTC()
	old := now.Add(-5 * time.Hour)

	okSha := testSha('8')
	stub.objects["blobs/"+okSha] = []byte("payload")
	stub.modified["blobs/"+okSha] = old
	key := "blobs/" + okSha
	if err := gdb.Create(&model.Blob{
		Sha256: okSha, Size: 7, Backend: "s3", Bucket: "b", StorageKey: key,
		CreatedAt: old, LastUsedAt: old, DeletingAt: &old,
	}).Error; err != nil {
		t.Fatal(err)
	}
	retrySha := testSha('9')
	if err := gdb.Create(&model.Blob{
		Sha256: retrySha, Size: 3, Backend: "", Bucket: "", StorageKey: "blobs/" + retrySha,
		CreatedAt: old, LastUsedAt: old, DeletingAt: &old,
	}).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewService(gdb)
	res, err := svc.PurgeDeletingBlobs(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || res.Failed != 1 || res.Bytes != 7 {
		t.Fatalf("purge 统计不符: %+v", res)
	}
	var cnt int64
	gdb.Model(&model.Blob{}).Where("sha256 = ?", okSha).Count(&cnt)
	if cnt != 0 {
		t.Fatal("确认删除后的 blob 行应删除")
	}
	if _, exists := stub.objects["blobs/"+okSha]; exists {
		t.Fatal("确认删除后的对象应删除")
	}
	var left model.Blob
	if err := gdb.Where("sha256 = ?", retrySha).First(&left).Error; err != nil {
		t.Fatalf("失败行应保留墓碑: %v", err)
	}
	if left.DeletingAt == nil || !left.DeletingAt.After(old) {
		t.Fatalf("失败墓碑应刷新 deleting_at 排到队尾: %v", left.DeletingAt)
	}
	// 修好后重试成功并删行。
	if err := gdb.Model(&model.Blob{}).Where("sha256 = ?", retrySha).
		Updates(map[string]any{"backend": "s3", "bucket": "b"}).Error; err != nil {
		t.Fatal(err)
	}
	stub.objects["blobs/"+retrySha] = []byte("abc")
	stub.modified["blobs/"+retrySha] = old
	res2, err := svc.PurgeDeletingBlobs(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Deleted != 1 || res2.Failed != 0 {
		t.Fatalf("重试 purge 应成功: %+v", res2)
	}
}

// TestSweepOrphanBlobObjectsClaimsOnlyOldValidUnreferencedObjects 覆盖桶扫描只登记墓碑、不直接删对象。
func TestSweepOrphanBlobObjectsClaimsOnlyOldValidUnreferencedObjects(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	stub, srv := newBlobS3Stub(t)
	withBlobS3Config(t, srv.URL)
	now := time.Now().UTC()
	old := now.Add(-72 * time.Hour)
	fresh := now.Add(-1 * time.Hour)

	orphan := testSha('a')
	live := testSha('b')
	young := testSha('c')
	for _, sha := range []string{orphan, live, young} {
		stub.objects["blobs/"+sha] = []byte("x")
		if sha == young {
			stub.modified["blobs/"+sha] = fresh
		} else {
			stub.modified["blobs/"+sha] = old
		}
	}
	badKey := "blobs/not-a-sha"
	stub.objects[badKey] = []byte("x")
	stub.modified[badKey] = old
	// live 有活跃 DB 行，必须跳过；orphan 无行，应被登记墓碑。
	seedBlob(t, gdb, live, 1, now, nil)

	svc := NewService(gdb)
	res, err := svc.SweepOrphanBlobObjects(ctx, BucketSweepOptions{MinAge: BlobObjectMinAge, Now: now})
	if err != nil {
		t.Fatalf("桶扫描失败: %v", err)
	}
	if !res.Supported || res.Claimed != 1 {
		t.Fatalf("应只登记 1 个无主对象墓碑: %+v", res)
	}
	var tb model.Blob
	if err := gdb.Where("sha256 = ?", orphan).First(&tb).Error; err != nil {
		t.Fatalf("orphan 应插入墓碑行: %v", err)
	}
	if tb.DeletingAt == nil || tb.Source != "gc_bucket_sweep" || tb.StorageKey != "blobs/"+orphan {
		t.Fatalf("墓碑行内容不符: %+v", tb)
	}
	// 扫描阶段对象仍在，由统一 purge 经 DeleteRefVerified 删除。
	if _, ok := stub.objects["blobs/"+orphan]; !ok {
		t.Fatal("桶扫描不得直接删除对象")
	}
	if _, ok := stub.objects["blobs/"+young]; !ok {
		t.Fatal("年轻对象不得动")
	}
	if _, ok := stub.objects[badKey]; !ok {
		t.Fatal("非法形状对象不得动")
	}
	// 复用结构体时清零主键，避免 GORM 把旧 sha256 条件叠加到新查询。
	tb = model.Blob{}
	if err := gdb.Where("sha256 = ?", live).First(&tb).Error; err != nil || tb.DeletingAt != nil {
		t.Fatalf("活跃 blob 不得被占墓碑: %v", err)
	}
	purge, err := svc.PurgeDeletingBlobs(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if purge.Deleted != 1 {
		t.Fatalf("墓碑对象应被 purge 删除: %+v", purge)
	}
	if _, ok := stub.objects["blobs/"+orphan]; ok {
		t.Fatal("purge 后对象应删除")
	}
}

// TestPutResurrectsTombstoneWithNewGeneration 守墓碑不再阻塞同内容上传：
// Put 写入新代 key 并原子复活行，旧 tombstone 行/对象不会阻止或覆盖新写入。
func TestPutResurrectsTombstoneWithNewGeneration(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	stub, srv := newBlobS3Stub(t)
	withBlobS3Config(t, srv.URL)
	payload := "resurrect-payload"
	sum := sha256.Sum256([]byte(payload))
	sha := hex.EncodeToString(sum[:])
	old := time.Now().UTC().Add(-72 * time.Hour)
	seedBlob(t, gdb, sha, int64(len(payload)), old, &old)
	stub.objects["blobs/"+sha] = []byte(payload)

	got, err := NewService(gdb).Put(ctx, 1, strings.NewReader(payload), int64(len(payload)), "text/plain", "test")
	if err != nil {
		t.Fatalf("墓碑命中时上传必须立即复活而非阻塞: %v", err)
	}
	if got.Sha256 != sha || got.DeletingAt != nil {
		t.Fatalf("复活 blob 状态不符: %+v", got)
	}
	if got.StorageKey == "blobs/"+sha || !strings.HasPrefix(got.StorageKey, "blobs/"+sha+"/") {
		t.Fatalf("复活应使用新代 key: %q", got.StorageKey)
	}
	if string(stub.objects[got.StorageKey]) != payload {
		t.Fatal("新代对象应写入存储")
	}
	var row model.Blob
	if err := gdb.Where("sha256 = ?", sha).First(&row).Error; err != nil {
		t.Fatalf("复活行不存在: %v", err)
	}
	if row.DeletingAt != nil || row.StorageKey != got.StorageKey {
		t.Fatalf("数据库行未切到新代: %+v", row)
	}
}

// TestPutConcurrentResurrectionKeepsWinner 守并发同内容上传：只保留一个活跃行与一个被采用的对象。
func TestPutConcurrentResurrectionKeepsWinner(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	stub, srv := newBlobS3Stub(t)
	withBlobS3Config(t, srv.URL)
	payload := "concurrent-payload"
	sum := sha256.Sum256([]byte(payload))
	sha := hex.EncodeToString(sum[:])
	old := time.Now().UTC().Add(-72 * time.Hour)
	seedBlob(t, gdb, sha, int64(len(payload)), old, &old)
	stub.objects["blobs/"+sha] = []byte(payload)

	svc := NewService(gdb)
	type result struct {
		blob *model.Blob
		err  error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			got, err := svc.Put(ctx, 1, strings.NewReader(payload), int64(len(payload)), "text/plain", "test")
			results <- result{got, err}
		}()
	}
	var first, second result
	first = <-results
	second = <-results
	for i, r := range []result{first, second} {
		if r.err != nil || r.blob == nil || r.blob.DeletingAt != nil || r.blob.Sha256 != sha {
			t.Fatalf("并发 Put #%d 失败: %+v", i, r)
		}
	}
	var rows []model.Blob
	if err := gdb.Where("sha256 = ?", sha).Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].DeletingAt != nil {
		t.Fatalf("应只有一条活跃行: %+v %v", rows, err)
	}
}

func TestPutRefreshesLastUsedAt(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	stub, srv := newBlobS3Stub(t)
	withBlobS3Config(t, srv.URL)
	sum := sha256.Sum256([]byte("hello"))
	sha := hex.EncodeToString(sum[:])
	old := time.Now().UTC().Add(-72 * time.Hour)
	seedBlob(t, gdb, sha, 5, old, nil)
	stub.objects["blobs/"+sha] = []byte("hello")
	got, err := NewService(gdb).Put(ctx, 1, strings.NewReader("hello"), 5, "text/plain", "test")
	if err != nil {
		t.Fatalf("Put 命中已有行失败: %v", err)
	}
	if got.Sha256 != sha || !got.LastUsedAt.After(old) || got.StorageKey != "blobs/"+sha {
		t.Fatalf("Put 应复用可用对象并刷新 last_used_at: %+v", got)
	}
}

// TestPutRepairsMissingLiveObject 守内容寻址不能复用物理对象已丢失的活跃行：
// 重复上传同内容必须写新代对象并重绑记录，否则同 sha 的所有路径永久 404。
func TestPutRepairsMissingLiveObject(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	stub, srv := newBlobS3Stub(t)
	withBlobS3Config(t, srv.URL)
	payload := "repair-missing-object"
	sum := sha256.Sum256([]byte(payload))
	sha := hex.EncodeToString(sum[:])
	old := time.Now().UTC().Add(-72 * time.Hour)
	seedBlob(t, gdb, sha, int64(len(payload)), old, nil)
	// 故意不向 stub 写入旧对象，模拟对象存储丢对象/切换后端后的悬空行。

	got, err := NewService(gdb).Put(ctx, 2, strings.NewReader(payload), int64(len(payload)), "text/plain", "test")
	if err != nil {
		t.Fatalf("缺失对象时应重建并成功: %v", err)
	}
	if got.StorageKey == "blobs/"+sha || !strings.HasPrefix(got.StorageKey, "blobs/"+sha+"/") {
		t.Fatalf("应写入新代对象 key: %q", got.StorageKey)
	}
	if string(stub.objects[got.StorageKey]) != payload {
		t.Fatal("新代对象必须写入当前生效存储")
	}
	var row model.Blob
	if err := gdb.Where("sha256 = ?", sha).First(&row).Error; err != nil {
		t.Fatalf("记录不存在: %v", err)
	}
	if row.DeletingAt != nil || row.StorageKey != got.StorageKey || row.Backend != "s3" || row.Bucket != "b" {
		t.Fatalf("记录未重绑到新代对象: %+v", row)
	}
}

func TestBlobShaOfObjectKey(t *testing.T) {
	sha := testSha('a')
	gen := strings.Repeat("A", 26)
	for _, key := range []string{"blobs/" + sha, "blobs/" + sha + "/" + gen} {
		if got, ok := blobShaOfObjectKey(key); !ok || got != sha {
			t.Fatalf("合法 key 识别失败: %q %q %v", key, got, ok)
		}
	}
	for _, k := range []string{
		"blobs/" + strings.Repeat("A", 64),
		"blobs/short",
		"blobs/" + sha + "/x",
		"blobs/" + sha + "/" + strings.Repeat("A", 25),
		"blobs/" + sha + "/" + strings.Repeat("A", 27),
		"blobs/" + sha + "/" + strings.Repeat("A", 26) + "/x",
		"files/" + sha,
	} {
		if _, ok := blobShaOfObjectKey(k); ok {
			t.Fatalf("非法 key 不应识别: %s", k)
		}
	}
}

// TestSweepReclaimsObsoleteGenerationObjects 守行已指向新代 key 时，旧代对象会被回收且当前对象保留。
func TestSweepReclaimsObsoleteGenerationObjects(t *testing.T) {
	gdb := blobTestDB(t)
	ctx := context.Background()
	stub, srv := newBlobS3Stub(t)
	withBlobS3Config(t, srv.URL)
	now := time.Now().UTC()
	old := now.Add(-72 * time.Hour)
	sha := testSha('d')
	gen := strings.Repeat("B", 26)
	oldKey := "blobs/" + sha
	newKey := "blobs/" + sha + "/" + gen
	stub.objects[oldKey] = []byte("old")
	stub.objects[newKey] = []byte("new")
	stub.modified[oldKey] = old
	stub.modified[newKey] = old
	if err := gdb.Create(&model.Blob{
		Sha256: sha, Size: 3, Backend: "s3", Bucket: "b", StorageKey: newKey,
		CreatedAt: old, LastUsedAt: old,
	}).Error; err != nil {
		t.Fatal(err)
	}
	res, err := NewService(gdb).SweepOrphanBlobObjects(ctx, BucketSweepOptions{MinAge: BlobObjectMinAge, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reclaimed != 1 {
		t.Fatalf("应回收 1 个旧代对象: %+v", res)
	}
	if _, ok := stub.objects[oldKey]; ok {
		t.Fatal("旧代对象应被删除")
	}
	if _, ok := stub.objects[newKey]; !ok {
		t.Fatal("当前代对象不得删除")
	}
}
