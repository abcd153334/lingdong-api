package canvasapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	dm "lingdong-api/apps/default/model"
	worksvc "lingdong-api/apps/default/service"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/service/storage"
)

func seedWorkspaceBlobForTest(t *testing.T, ctx context.Context, projectID, relPath string, body []byte, mime string) {
	t.Helper()
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	ref, err := storage.PutActive(ctx, "blobs/"+sha, bytes.NewReader(body), int64(len(body)), mime)
	if err != nil {
		t.Fatalf("写测试 blob 对象失败: %v", err)
	}
	now := time.Now()
	blob := &model.Blob{
		Sha256: sha, Size: int64(len(body)), Mime: mime,
		Backend: ref.Backend, Bucket: ref.Bucket, StorageKey: ref.Key,
		OwnerID: 1, Source: "works_test", CreatedAt: now, LastUsedAt: now,
	}
	if err := db.DB.Create(blob).Error; err != nil {
		t.Fatalf("写 blob 行失败: %v", err)
	}
	row := model.WorkspacePath{
		ProjectID: projectID, Path: relPath, Kind: "file", BlobID: sha,
		Version: 1, UpdatedAt: now,
	}
	if err := db.DB.Create(&row).Error; err != nil {
		t.Fatalf("写 workspace_path 行失败: %v", err)
	}
}

func TestPreflightWorkspaceAsset(t *testing.T) {
	gdb := worksImportTestDB(t)
	worksImportTestEnv(t)
	_ = gdb
	ctx := context.Background()
	// 1x1 PNG
	pngBytes, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
	if err != nil {
		t.Fatal(err)
	}
	seedWorkspaceBlobForTest(t, ctx, "P1", "assets/cover.png", pngBytes, "image/png")
	if err := preflightWorkspaceAsset(ctx, "P1", dm.WorkAssetCover, "assets/cover.png"); err != nil {
		t.Fatalf("合法封面应通过预校验: %v", err)
	}
	bad := bytes.Repeat([]byte("not an image"), 64)
	seedWorkspaceBlobForTest(t, ctx, "P1", "assets/bad.png", bad, "image/png")
	if err := preflightWorkspaceAsset(ctx, "P1", dm.WorkAssetCover, "assets/bad.png"); !errors.Is(err, worksvc.ErrWorkTypeUnsupported) {
		t.Fatalf("非法魔数应返回类型不支持，实际 %v", err)
	}
	if err := preflightWorkspaceAsset(ctx, "P1", dm.WorkAssetCover, "assets/missing.png"); err == nil {
		t.Fatal("缺失路径应报错")
	}
}
