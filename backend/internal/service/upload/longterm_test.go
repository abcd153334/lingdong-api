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
	"strings"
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

// TestLongTermDeleteGuardByOrigin 守：非开放接口来源被 owner 表引用时禁止直删，
// 开放接口文件允许直删；owner 已删的遗留孤儿允许删除；强制删除（内部流程）不受守卫限制。
func TestLongTermDeleteGuardByOrigin(t *testing.T) {
	gdb := withTestDB(t)
	withTestStorage(t)
	snapshotSystem(t)
	withLongTermConfig(t, 10, 30)
	uid, _ := seedUserAndKey(t, gdb)
	ctx := context.Background()
	now := time.Now().UTC()

	create := func(origin string) *model.LongTermFile {
		rec, err := CreateLongTerm(ctx, CreateInput{
			UserID: uid, Filename: "g.txt", Size: 4, Reader: strings.NewReader("guard"), Origin: origin,
		})
		if err != nil {
			t.Fatalf("造 %s 长期文件失败: %v", origin, err)
		}
		return rec
	}

	mediaRec := create(model.LongTermOriginMediaLibrary)
	if err := gdb.Create(&model.CanvasMediaItem{
		ID: "MI_GUARD", UserID: uid, Type: "file", Name: "g", LongTermFileID: mediaRec.ID,
		Origin: "upload", CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	err := DeleteLongTerm(ctx, mediaRec.ID, Scope{UserID: uid})
	if !errors.Is(err, ErrLongTermInUse) {
		t.Fatalf("被素材引用的长期文件应拒绝直删，实际 %v", err)
	}
	var inUse *LongTermInUseError
	if !errors.As(err, &inUse) || inUse.Source != "素材库" {
		t.Fatalf("来源提示应为素材库，实际 %#v", err)
	}
	if err := gdb.Where("id = ?", "MI_GUARD").Delete(&model.CanvasMediaItem{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DeleteLongTerm(ctx, mediaRec.ID, Scope{UserID: uid}); err != nil {
		t.Fatalf("owner 已删的遗留孤儿应允许删除: %v", err)
	}

	chatRec := create(model.LongTermOriginChatAttachment)
	if err := gdb.Create(&model.LlmChatAttachment{
		ID: "lca_guard", UserID: uid, Name: "g", Kind: "file", Mime: "text/plain", Size: 4,
		LongtermFileID: chatRec.ID, CreatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	err = DeleteLongTerm(ctx, chatRec.ID, Scope{UserID: uid})
	if !errors.As(err, &inUse) || inUse.Source != "对话附件" {
		t.Fatalf("被对话附件引用的长期文件应拒绝直删并提示来源，实际 %v", err)
	}
	// 强制删除（素材/对话内部流程）不走守卫。
	if err := DeleteLongTermForce(ctx, chatRec.ID, Scope{UserID: uid}); err != nil {
		t.Fatalf("强制删除应允许: %v", err)
	}

	openRec := create(model.LongTermOriginOpenAPI)
	if err := DeleteLongTerm(ctx, openRec.ID, Scope{UserID: uid}); err != nil {
		t.Fatalf("开放接口文件应允许直删: %v", err)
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

// 素材库/对话附件永久保存：写哨兵 expires_at，视图不返回过期字段，清理任务不删除；
// 开放接口文件仍按分组 retention_days 到期。
func TestLongTermPermanentOrigins(t *testing.T) {
	withTestDB(t)
	withTestStorage(t)
	snapshotSystem(t)
	withLongTermConfig(t, 50, 30)
	uid, _ := seedUserAndKey(t, db.DB)
	ctx := context.Background()
	body := []byte("permanent-origin-content")

	cases := []struct {
		origin    string
		permanent bool
	}{
		{model.LongTermOriginMediaLibrary, true},
		{model.LongTermOriginChatAttachment, true},
		{model.LongTermOriginOpenAPI, false},
	}
	permanentIDs := make([]string, 0, 2)
	for _, tc := range cases {
		rec, err := CreateLongTerm(ctx, CreateInput{
			UserID: uid, Filename: tc.origin + ".txt", Size: int64(len(body)),
			Reader: bytes.NewReader(body), Origin: tc.origin,
		})
		if err != nil {
			t.Fatalf("CreateLongTerm(%s) 失败: %v", tc.origin, err)
		}
		item := LongTermView(rec, "", "https://x")
		if tc.permanent {
			permanentIDs = append(permanentIDs, rec.ID)
			if !model.IsPermanentExpiresAt(rec.ExpiresAt) {
				t.Fatalf("%s 应写永久哨兵，实际 %v", tc.origin, rec.ExpiresAt)
			}
			if item.ExpiresAt != nil || item.RemainingSeconds != 0 {
				t.Fatalf("%s 视图不应返回过期字段：%+v", tc.origin, item)
			}
			raw, _ := json.Marshal(item)
			if strings.Contains(string(raw), "expires_at") || strings.Contains(string(raw), "remaining_seconds") {
				t.Fatalf("%s 序列化不应包含过期字段：%s", tc.origin, raw)
			}
			d, openErr := OpenLongTermDirect(ctx, rec.ID, 0, 0, false)
			if openErr != nil {
				t.Fatalf("%s 永久文件应可打开：%v", tc.origin, openErr)
			}
			_ = d.Body.Close()
		} else {
			if model.IsPermanentExpiresAt(rec.ExpiresAt) || !rec.ExpiresAt.After(time.Now().Add(29*24*time.Hour)) {
				t.Fatalf("openapi 应按分组保留期到期，实际 %v", rec.ExpiresAt)
			}
			if item.ExpiresAt == nil || item.RemainingSeconds <= 0 {
				t.Fatalf("openapi 视图应返回过期字段：%+v", item)
			}
		}
	}

	// 清理任务不删除永久文件（即使执行多轮）。
	for i := 0; i < 2; i++ {
		if _, err := PurgeExpiredLongTerm(ctx, 50); err != nil {
			t.Fatalf("PurgeExpiredLongTerm 失败: %v", err)
		}
	}
	for _, id := range permanentIDs {
		var n int64
		if err := db.DB.Model(&model.LongTermFile{}).Where("id = ?", id).Count(&n).Error; err != nil {
			t.Fatalf("查询永久文件失败: %v", err)
		}
		if n != 1 {
			t.Fatalf("永久文件 %s 不应被到期清理", id)
		}
	}
}
