package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"math/rand"
	"sync"
	"testing"
	"time"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/storage"
)

func withLongTermConfig(t *testing.T, storageMB, retentionDays int64) {
	t.Helper()
	setUploads(t, uploadcfg.Defaults())
	raw := fmt.Sprintf(`{"default":{"discount":1000000,"storage_mb":%d,"retention_days":%d}}`, storageMB, retentionDays)
	conf.System().Set("group_discount", json.RawMessage(raw))
}

func noisyPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewSource(1))
	if _, err := r.Read(img.Pix); err != nil {
		t.Fatalf("生成噪声像素失败: %v", err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("编码 PNG 失败: %v", err)
	}
	return buf.Bytes()
}

func TestCreateLongTermReusesCompression(t *testing.T) {
	withTestDB(t)
	withTestStorage(t)
	snapshotSystem(t)
	withLongTermConfig(t, 10, 30)
	uid, _ := seedUserAndKey(t, db.DB)

	src := noisyPNG(t, 512, 512)
	if len(src) < minCompressBytes {
		t.Fatalf("测试图太小，无法触发压缩: %d", len(src))
	}
	rec, err := CreateLongTerm(context.Background(), CreateInput{
		UserID: uid, Filename: "photo.png", Size: int64(len(src)), Reader: bytes.NewReader(src),
	})
	if err != nil {
		t.Fatalf("CreateLongTerm 失败: %v", err)
	}
	if rec.ContentType != "image/jpeg" || rec.SizeBytes >= int64(len(src)) {
		t.Fatalf("压缩未生效: ct=%s size=%d src=%d", rec.ContentType, rec.SizeBytes, len(src))
	}
	if len(rec.Filename) < 4 || rec.Filename[len(rec.Filename)-4:] != ".jpg" {
		t.Fatalf("压缩后文件名未同步后缀: %s", rec.Filename)
	}
	if rec.SizeBytes > 10<<20 {
		t.Fatalf("落库大小异常: %d", rec.SizeBytes)
	}
	body, n, err := storage.OpenRef(context.Background(), storage.Ref{
		Backend: rec.StorageBackend, Bucket: rec.StorageBucket, Key: rec.StorageKey,
	})
	if err != nil {
		t.Fatalf("读取落盘对象失败: %v", err)
	}
	defer body.Close()
	if _, err := io.Copy(io.Discard, body); err != nil {
		t.Fatalf("读取对象内容失败: %v", err)
	}
	if n != rec.SizeBytes {
		t.Fatalf("对象长度 %d 与落库 %d 不一致", n, rec.SizeBytes)
	}
}

func TestCreateLongTermDisabledGroup(t *testing.T) {
	withTestDB(t)
	withTestStorage(t)
	snapshotSystem(t)
	withLongTermConfig(t, 0, 0)
	uid, _ := seedUserAndKey(t, db.DB)

	body := []byte("hello longterm")
	_, err := CreateLongTerm(context.Background(), CreateInput{
		UserID: uid, Filename: "a.txt", Size: int64(len(body)), Reader: bytes.NewReader(body),
	})
	if !errors.Is(err, ErrLongTermStorageDisabled) {
		t.Fatalf("未分配分组应拒绝，实际 %v", err)
	}
}

func TestCreateLongTermQuotaExceeded(t *testing.T) {
	withTestDB(t)
	withTestStorage(t)
	snapshotSystem(t)
	withLongTermConfig(t, 1, 30)
	uid, _ := seedUserAndKey(t, db.DB)

	body := bytes.Repeat([]byte("x"), 2<<20)
	_, err := CreateLongTerm(context.Background(), CreateInput{
		UserID: uid, Filename: "big.txt", Size: int64(len(body)), Reader: bytes.NewReader(body),
	})
	if !errors.Is(err, ErrLongTermQuotaExceeded) {
		t.Fatalf("超容量应拒绝，实际 %v", err)
	}
	var n int64
	db.DB.Model(&model.LongTermFile{}).Where("user_id = ?", uid).Count(&n)
	if n != 0 {
		t.Fatalf("超容量不应落库，实际 %d 行", n)
	}
}

func TestCreateLongTermConcurrentQuota(t *testing.T) {
	withTestDB(t)
	withTestStorage(t)
	snapshotSystem(t)
	withLongTermConfig(t, 1, 30)
	uid, _ := seedUserAndKey(t, db.DB)

	const size = 700 << 10
	var wg sync.WaitGroup
	var mu sync.Mutex
	okCount, quotaCount := 0, 0
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := bytes.Repeat([]byte("y"), size)
			_, err := CreateLongTerm(context.Background(), CreateInput{
				UserID: uid, Filename: fmt.Sprintf("c%d.txt", i), Size: size, Reader: bytes.NewReader(body),
			})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				okCount++
			case errors.Is(err, ErrLongTermQuotaExceeded):
				quotaCount++
			default:
				t.Errorf("并发上传出现意外错误: %v", err)
			}
		}()
	}
	wg.Wait()
	if okCount != 1 || quotaCount != 1 {
		t.Fatalf("并发配额应恰好一成一败，实际 ok=%d quota=%d", okCount, quotaCount)
	}
	var used int64
	db.DB.Model(&model.LongTermFile{}).Where("user_id = ?", uid).
		Select("COALESCE(SUM(size_bytes),0)").Scan(&used)
	if used > 1<<20 {
		t.Fatalf("在存容量突破上限: %d", used)
	}
}

func TestLongTermDeleteUsageAndOwnership(t *testing.T) {
	withTestDB(t)
	withTestStorage(t)
	snapshotSystem(t)
	withLongTermConfig(t, 10, 30)
	uid, _ := seedUserAndKey(t, db.DB)
	other, _ := seedUserAndKey(t, db.DB)

	body := []byte("longterm-usage")
	rec, err := CreateLongTerm(context.Background(), CreateInput{
		UserID: uid, Filename: "u.txt", Size: int64(len(body)), Reader: bytes.NewReader(body),
	})
	if err != nil {
		t.Fatalf("CreateLongTerm 失败: %v", err)
	}
	usage, err := LongTermUsageOf(context.Background(), uid)
	if err != nil {
		t.Fatalf("LongTermUsageOf 失败: %v", err)
	}
	if !usage.Enabled || usage.UsedBytes != rec.SizeBytes || usage.FileCount != 1 {
		t.Fatalf("用量不正确: %+v rec=%d", usage, rec.SizeBytes)
	}
	if _, err := GetLongTerm(context.Background(), rec.ID, Scope{UserID: other}, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("跨用户详情应 404，实际 %v", err)
	}
	if err := DeleteLongTerm(context.Background(), rec.ID, Scope{UserID: other}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("跨用户删除应 404，实际 %v", err)
	}
	if err := DeleteLongTerm(context.Background(), rec.ID, Scope{UserID: uid}); err != nil {
		t.Fatalf("本人删除失败: %v", err)
	}
	usage, err = LongTermUsageOf(context.Background(), uid)
	if err != nil {
		t.Fatalf("删除后用量失败: %v", err)
	}
	if usage.UsedBytes != 0 || usage.FileCount != 0 {
		t.Fatalf("删除后用量未归零: %+v", usage)
	}
}

func TestLongTermPurgeAndDirect(t *testing.T) {
	withTestDB(t)
	withTestStorage(t)
	snapshotSystem(t)
	withLongTermConfig(t, 10, 30)
	uid, _ := seedUserAndKey(t, db.DB)

	body := []byte("longterm-direct")
	rec, err := CreateLongTerm(context.Background(), CreateInput{
		UserID: uid, Filename: "d.txt", Size: int64(len(body)), Reader: bytes.NewReader(body),
	})
	if err != nil {
		t.Fatalf("CreateLongTerm 失败: %v", err)
	}
	d, err := OpenLongTermDirect(context.Background(), rec.ID, 0, 0, false)
	if err != nil {
		t.Fatalf("OpenLongTermDirect 失败: %v", err)
	}
	got, _ := io.ReadAll(d.Body)
	d.Body.Close()
	if !bytes.Equal(got, body) {
		t.Fatalf("直链内容不一致: %q", got)
	}
	item := LongTermView(&model.LongTermFile{ID: rec.ID, SafeName: rec.SafeName}, "", "https://x")
	if item.URL != "https://x/sf/"+rec.ID+"/"+rec.SafeName {
		t.Fatalf("长期存储 URL 必须走平台 /sf/：%s", item.URL)
	}
	if got := BuildLongTermURL("https://x", rec.ID, rec.SafeName); got != "https://x/sf/"+rec.ID+"/"+rec.SafeName {
		t.Fatalf("直链格式错误: %s", got)
	}

	if err := db.DB.Model(&model.LongTermFile{}).Where("id = ?", rec.ID).
		Update("expires_at", time.Now().Add(-time.Hour)).Error; err != nil {
		t.Fatalf("改过期时间失败: %v", err)
	}
	st, err := PurgeExpiredLongTerm(context.Background(), 10)
	if err != nil {
		t.Fatalf("PurgeExpiredLongTerm 失败: %v", err)
	}
	if st.Deleted != 1 {
		t.Fatalf("应清理 1 行，实际 %+v", st)
	}
	var n int64
	db.DB.Model(&model.LongTermFile{}).Where("id = ?", rec.ID).Count(&n)
	if n != 0 {
		t.Fatal("到期记录未删除")
	}
}
