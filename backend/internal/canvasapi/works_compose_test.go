package canvasapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"testing"

	dm "lingdong-api/apps/default/model"
	worksvc "lingdong-api/apps/default/service"
	"lingdong-api/internal/service/storage"
)

func makeProjectPayload(size int) []byte {
	payload := make([]byte, size)
	copy(payload, []byte("PK\x03\x04"))
	for i := 4; i < size; i++ {
		payload[i] = byte('a' + i%26)
	}
	return payload
}

func TestUploadSessionCompleteComposeMultiChunk(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	ctx := context.Background()
	// 9MiB 载荷：首片 8MiB + 尾片 1MiB+，走 local Composer。
	payload := makeProjectPayload(9 << 20)
	hash := sha256.Sum256(payload)
	sha := hex.EncodeToString(hash[:])
	work, err := worksvc.CreateDraft(ctx, gdb, appID, uid, worksvc.CreateDraftInput{
		Title: "合并测试", CategoryID: "other", LicenseVersion: "2026-12-11", Agreed: true,
		ProjectName: "合并项目", SchemaVersion: 1, ProjectSHA256: sha,
	})
	if err != nil {
		t.Fatalf("建草稿失败: %v", err)
	}
	view, err := worksvc.CreateUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, worksvc.CreateUploadSessionInput{
		Size: int64(len(payload)), SHA256: sha, Ext: "zip", Filename: "project.zip",
	})
	if err != nil {
		t.Fatalf("建会话失败: %v", err)
	}
	chunkSize := int(worksvc.WorkUploadChunkSize)
	for i := 0; i*chunkSize < len(payload); i++ {
		start := i * chunkSize
		end := start + chunkSize
		if end > len(payload) {
			end = len(payload)
		}
		if _, err := worksvc.PutUploadChunk(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID, i, bytes.NewReader(payload[start:end])); err != nil {
			t.Fatalf("传分片 %d 失败: %v", i, err)
		}
	}
	asset, err := worksvc.CompleteUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID)
	if err != nil {
		t.Fatalf("complete 失败: %v", err)
	}
	if asset.SHA256 != sha {
		t.Fatalf("摘要不一致: %s", asset.SHA256)
	}
	var row dm.WorkAsset
	if err := gdb.Where("work_id = ? AND kind = ?", work.ID, dm.WorkAssetProject).First(&row).Error; err != nil {
		t.Fatalf("资产行缺失: %v", err)
	}
	if !strings.HasPrefix(row.StorageKey, "works/"+work.ID+"/project/"+asset.ID+".") {
		t.Fatalf("资产 key 形状不符: %s", row.StorageKey)
	}
	ref := storage.Ref{Backend: row.StorageBackend, Bucket: row.StorageBucket, Key: row.StorageKey}
	rc, size, err := storage.OpenRef(ctx, ref)
	if err != nil {
		t.Fatalf("合成对象不可读: %v", err)
	}
	_ = rc.Close()
	if size != int64(len(payload)) {
		t.Fatalf("合成对象大小不符: %d", size)
	}
	var sessions, chunks int64
	gdb.Model(&dm.WorkUploadSession{}).Where("id = ?", view.SessionID).Count(&sessions)
	gdb.Model(&dm.WorkUploadChunk{}).Where("session_id = ?", view.SessionID).Count(&chunks)
	if sessions != 0 || chunks != 0 {
		t.Fatalf("完成后应清理会话/分片: sessions=%d chunks=%d", sessions, chunks)
	}

	// 幂等重试：session 已清理，工作仍 draft 或已 submit 都应返回同一资产。
	retry, err := worksvc.CompleteUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID)
	if err != nil || retry.ID != asset.ID {
		t.Fatalf("draft 重试应幂等返回同一资产: retry=%+v err=%v", retry, err)
	}
	if err := gdb.Model(&dm.Work{}).Where("id = ?", work.ID).Update("status", dm.WorkStatusPending).Error; err != nil {
		t.Fatal(err)
	}
	retryPending, err := worksvc.CompleteUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID)
	if err != nil || retryPending.ID != asset.ID {
		t.Fatalf("pending 重试应幂等返回同一资产: retry=%+v err=%v", retryPending, err)
	}

	// 对象缺失时幂等兜底不得返回成功。
	if _, err := storage.DeleteRefVerified(ctx, ref); err != nil {
		t.Fatalf("删除对象失败: %v", err)
	}
	if _, err := worksvc.CompleteUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID); err == nil {
		t.Fatal("对象缺失时不应返回成功")
	}
}

func TestUploadSessionCompleteRejectsInvalidMagicAndKeepsChunks(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	ctx := context.Background()
	payload := makeProjectPayload(9 << 20)
	copy(payload[:4], []byte("NOPE"))
	hash := sha256.Sum256(payload)
	sha := hex.EncodeToString(hash[:])
	work, err := worksvc.CreateDraft(ctx, gdb, appID, uid, worksvc.CreateDraftInput{
		Title: "坏魔数", CategoryID: "other", LicenseVersion: "2026-12-11", Agreed: true,
		ProjectName: "坏项目", SchemaVersion: 1, ProjectSHA256: sha,
	})
	if err != nil {
		t.Fatal(err)
	}
	view, err := worksvc.CreateUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, worksvc.CreateUploadSessionInput{
		Size: int64(len(payload)), SHA256: sha, Ext: "zip", Filename: "project.zip",
	})
	if err != nil {
		t.Fatal(err)
	}
	chunkSize := int(worksvc.WorkUploadChunkSize)
	for i := 0; i*chunkSize < len(payload); i++ {
		start := i * chunkSize
		end := start + chunkSize
		if end > len(payload) {
			end = len(payload)
		}
		if _, err := worksvc.PutUploadChunk(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID, i, bytes.NewReader(payload[start:end])); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := worksvc.CompleteUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID); !errors.Is(err, worksvc.ErrWorkTypeUnsupported) {
		t.Fatalf("非法魔数应返回类型不支持，实际 %v", err)
	}
	var sessions, chunks, assets int64
	gdb.Model(&dm.WorkUploadSession{}).Where("id = ?", view.SessionID).Count(&sessions)
	gdb.Model(&dm.WorkUploadChunk{}).Where("session_id = ?", view.SessionID).Count(&chunks)
	gdb.Model(&dm.WorkAsset{}).Where("work_id = ?", work.ID).Count(&assets)
	if sessions != 1 || chunks != 2 || assets != 0 {
		t.Fatalf("校验失败不得改动会话或落资产: sessions=%d chunks=%d assets=%d", sessions, chunks, assets)
	}
}

func TestUploadSessionCompleteConcurrentSingleflight(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	appID, uid := seedImportBase(t, gdb)
	ctx := context.Background()
	payload := makeProjectPayload(9 << 20)
	hash := sha256.Sum256(payload)
	sha := hex.EncodeToString(hash[:])
	work, err := worksvc.CreateDraft(ctx, gdb, appID, uid, worksvc.CreateDraftInput{
		Title: "并发", CategoryID: "other", LicenseVersion: "2026-12-11", Agreed: true,
		ProjectName: "并发项目", SchemaVersion: 1, ProjectSHA256: sha,
	})
	if err != nil {
		t.Fatal(err)
	}
	view, err := worksvc.CreateUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, worksvc.CreateUploadSessionInput{
		Size: int64(len(payload)), SHA256: sha, Ext: "zip", Filename: "project.zip",
	})
	if err != nil {
		t.Fatal(err)
	}
	chunkSize := int(worksvc.WorkUploadChunkSize)
	for i := 0; i*chunkSize < len(payload); i++ {
		start := i * chunkSize
		end := start + chunkSize
		if end > len(payload) {
			end = len(payload)
		}
		if _, err := worksvc.PutUploadChunk(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID, i, bytes.NewReader(payload[start:end])); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	results := make([]*worksvc.AssetResult, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = worksvc.CompleteUploadSession(ctx, gdb, appID, uid, work.ID, dm.WorkAssetProject, view.SessionID)
		}(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("并发 complete 失败: %v / %v", errs[0], errs[1])
	}
	if results[0].ID != results[1].ID {
		t.Fatalf("并发 complete 应返回同一资产: %s vs %s", results[0].ID, results[1].ID)
	}
	var assets int64
	gdb.Model(&dm.WorkAsset{}).Where("work_id = ? AND kind = ?", work.ID, dm.WorkAssetProject).Count(&assets)
	if assets != 1 {
		t.Fatalf("应仅有一个资产行，实际 %d", assets)
	}
}
