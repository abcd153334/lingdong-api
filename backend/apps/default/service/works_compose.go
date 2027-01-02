package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/service/storage"
)

var errWorkDigestMismatch = errors.New("work: 完整文件摘要校验失败")

type workCompleteCall struct {
	done   chan struct{}
	result *AssetResult
	err    error
}

var (
	workCompleteMu       sync.Mutex
	workCompleteInFlight = map[string]*workCompleteCall{}
)

// CompleteUploadSession 完成分片上传：同 session 并发请求合并为一次执行，
// 完成后按原语义清理会话；session 已清理时按既有资产做幂等兜底。
func CompleteUploadSession(ctx context.Context, gdb *gorm.DB, appID, uid uint64, workID, kind, sessionID string) (*AssetResult, error) {
	workCompleteMu.Lock()
	if call, ok := workCompleteInFlight[sessionID]; ok {
		workCompleteMu.Unlock()
		select {
		case <-call.done:
			return call.result, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &workCompleteCall{done: make(chan struct{})}
	workCompleteInFlight[sessionID] = call
	workCompleteMu.Unlock()

	result, err := completeUploadSessionOnce(ctx, gdb, appID, uid, workID, kind, sessionID)
	call.result, call.err = result, err
	workCompleteMu.Lock()
	delete(workCompleteInFlight, sessionID)
	workCompleteMu.Unlock()
	close(call.done)
	return result, err
}

func workCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
}

// withWorkCleanup 在脱离请求取消的后台短 ctx 中执行补偿清理（取消后仍能删除对象/入待删队列）。
func withWorkCleanup(ctx context.Context, fn func(context.Context)) {
	bg, cancel := workCleanupContext(ctx)
	defer cancel()
	fn(bg)
}

func chunkRef(sessionID string, chunk dm.WorkUploadChunk) storage.Ref {
	return storage.Ref{
		Backend: chunk.StorageBackend,
		Bucket:  chunk.StorageBucket,
		Key:     chunkObjectKey(sessionID, chunk.Index),
	}
}

func existingWorkAssetResult(ctx context.Context, gdb *gorm.DB, workID, kind, expectSHA string, expectSize int64, requireMatch bool) (*AssetResult, bool, error) {
	asset, err := assetOf(ctx, gdb, workID, kind)
	if err != nil {
		if errors.Is(err, ErrWorkNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if requireMatch && (asset.SHA256 != expectSHA || asset.SizeBytes != expectSize) {
		return nil, false, nil
	}
	ref := storage.Ref{Backend: asset.StorageBackend, Bucket: asset.StorageBucket, Key: asset.StorageKey}
	if _, herr := storage.HeadRef(ctx, ref); herr != nil {
		if errors.Is(herr, storage.ErrObjectNotFound) {
			return nil, false, nil
		}
		return nil, false, herr
	}
	return &AssetResult{ID: asset.ID, Kind: asset.Kind, SizeBytes: asset.SizeBytes, SHA256: asset.SHA256}, true, nil
}

func completeUploadSessionOnce(ctx context.Context, gdb *gorm.DB, appID, uid uint64, workID, kind, sessionID string) (*AssetResult, error) {
	kind, ok := workKindOf(kind)
	if !ok {
		return nil, workInvalid("资产类型不合法")
	}
	var w dm.Work
	if err := gdb.WithContext(ctx).Where("id = ? AND app_id = ? AND user_id = ?", workID, appID, uid).First(&w).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrWorkNotFound
		}
		return nil, err
	}
	var session dm.WorkUploadSession
	sessionFound := true
	if err := gdb.WithContext(ctx).
		Where("id = ? AND app_id = ? AND user_id = ? AND work_id = ? AND kind = ?", sessionID, appID, uid, workID, kind).
		First(&session).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		sessionFound = false
	}
	allowStatus := w.Status == dm.WorkStatusDraft || w.Status == dm.WorkStatusRejected

	if !sessionFound {
		// 幂等兜底：首次 complete 已成功并清理会话，客户端重试（含已 submit 变 pending）。
		if w.Status != dm.WorkStatusDraft && w.Status != dm.WorkStatusPending && w.Status != dm.WorkStatusRejected {
			return nil, ErrWorkState
		}
		result, found, err := existingWorkAssetResult(ctx, gdb, workID, kind, "", 0, false)
		if err != nil {
			return nil, err
		}
		if found {
			return result, nil
		}
		return nil, workInvalid("上传会话不存在或已过期")
	}

	var chunks []dm.WorkUploadChunk
	if err := gdb.WithContext(ctx).Where("session_id = ?", session.ID).Order("chunk_index ASC").Find(&chunks).Error; err != nil {
		return nil, err
	}
	expired := time.Now().UTC().After(session.ExpiresAt)
	totalChunks := uploadChunkCount(session.SizeBytes, session.ChunkSize)

	// 清理残留（chunks 行已清但 session 行还在）或已过期但资产已完成的幂等恢复。
	if len(chunks) == 0 {
		result, found, err := existingWorkAssetResult(ctx, gdb, workID, kind, strings.ToLower(session.SHA256), session.SizeBytes, true)
		if err != nil {
			return nil, err
		}
		if found && (allowStatus || expired || w.Status == dm.WorkStatusPending) {
			withWorkCleanup(ctx, func(bg context.Context) { cleanupWorkUploadSession(bg, gdb, session.ID) })
			return result, nil
		}
		if expired {
			return nil, workInvalid("上传会话已过期，请重新上传")
		}
		if !allowStatus {
			return nil, ErrWorkState
		}
		return nil, workInvalid("分片尚未上传完成")
	}
	if expired {
		return nil, workInvalid("上传会话已过期，请重新上传")
	}
	if !allowStatus {
		return nil, ErrWorkState
	}
	if len(chunks) != totalChunks {
		return nil, workInvalid("分片尚未上传完成")
	}
	for i, chunk := range chunks {
		if chunk.Index != i || chunk.SizeBytes != uploadChunkBytes(session.SizeBytes, session.ChunkSize, i) {
			return nil, workInvalid("分片不完整，请重新上传")
		}
	}

	// 先校验魔数/元信息（与 PutAsset 同一实现），失败不触碰会话与分片。
	headLen := chunks[0].SizeBytes
	if headLen > 512 {
		headLen = 512
	}
	head, err := readChunkHead(ctx, chunkRef(session.ID, chunks[0]), headLen)
	if err != nil {
		return nil, err
	}
	ext, contentType, err := ValidateWorkAssetMeta(kind, session.Ext, session.SizeBytes, head, "")
	if err != nil {
		return nil, err
	}

	if len(chunks) >= 2 {
		parts := make([]storage.ComposePart, 0, len(chunks))
		for _, chunk := range chunks {
			parts = append(parts, storage.ComposePart{Ref: chunkRef(session.ID, chunk), Size: chunk.SizeBytes})
		}
		assetID := ulid.New()
		destKey := workAssetKey(workID, kind, assetID, ext)
		ref, composeErr := storage.ComposeActive(ctx, destKey, contentType, parts)
		switch {
		case composeErr == nil:
			result, err := finishComposedAsset(ctx, gdb, workID, kind, assetID, session, ref, contentType)
			if err != nil {
				return nil, err
			}
			withWorkCleanup(ctx, func(bg context.Context) { cleanupWorkUploadSession(bg, gdb, session.ID) })
			return result, nil
		case errors.Is(composeErr, storage.ErrComposeUnsupported), errors.Is(composeErr, storage.ErrComposeMismatch):
			logger.L().Info("作品分片合并回退旧路径",
				zap.String("work_id", workID), zap.String("kind", kind), zap.String("session_id", session.ID),
				zap.String("reason", composeErr.Error()))
		default:
			return nil, composeErr
		}
	}
	return completeUploadSessionLegacy(ctx, gdb, appID, uid, workID, kind, &session, chunks)
}

func readChunkHead(ctx context.Context, ref storage.Ref, length int64) ([]byte, error) {
	if length <= 0 {
		return nil, workInvalid("文件为空")
	}
	if rc, err := storage.OpenRangeRef(ctx, ref, 0, length); err == nil {
		defer rc.Close()
		return io.ReadAll(io.LimitReader(rc, length))
	} else if !errors.Is(err, storage.ErrRangeUnsupported) {
		return nil, err
	}
	rc, _, err := storage.OpenRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, length))
}

func finishComposedAsset(ctx context.Context, gdb *gorm.DB, workID, kind, assetID string, session dm.WorkUploadSession, ref storage.Ref, contentType string) (*AssetResult, error) {
	expectedSHA := strings.ToLower(session.SHA256)
	verifyErr := verifyComposedObject(ctx, ref, expectedSHA, session.SizeBytes)
	if verifyErr != nil {
		withWorkCleanup(ctx, func(bg context.Context) { deleteRef(bg, gdb, ref, "works_compose_verify_failed") })
		if errors.Is(verifyErr, errWorkDigestMismatch) {
			return nil, workInvalid("完整文件摘要校验失败，请重试")
		}
		return nil, verifyErr
	}
	result, idempotent, err := persistWorkAsset(ctx, gdb, workID, kind, assetID, ref, session.Filename, session.SizeBytes, contentType, expectedSHA)
	if err != nil {
		withWorkCleanup(ctx, func(bg context.Context) { deleteRef(bg, gdb, ref, "works_compose_persist_failed") })
		return nil, err
	}
	if idempotent {
		withWorkCleanup(ctx, func(bg context.Context) { deleteRef(bg, gdb, ref, "works_compose_idempotent") })
	}
	return result, nil
}

func verifyComposedObject(ctx context.Context, ref storage.Ref, expectedSHA string, expectedSize int64) error {
	rc, size, err := storage.OpenRef(ctx, ref)
	if err != nil {
		return err
	}
	defer rc.Close()
	if size > 0 && size != expectedSize {
		return errWorkDigestMismatch
	}
	hasher := sha256.New()
	written, copyErr := io.Copy(hasher, io.LimitReader(rc, expectedSize+1))
	if copyErr != nil {
		return copyErr
	}
	if written != expectedSize {
		return errWorkDigestMismatch
	}
	if hex.EncodeToString(hasher.Sum(nil)) != expectedSHA {
		return errWorkDigestMismatch
	}
	return nil
}

// completeUploadSessionLegacy 保留旧合并路径（单分片 / 不支持服务端合并的后端回退）。
func completeUploadSessionLegacy(ctx context.Context, gdb *gorm.DB, appID, uid uint64, workID, kind string, session *dm.WorkUploadSession, chunks []dm.WorkUploadChunk) (*AssetResult, error) {
	_ = kind
	tmp, err := os.CreateTemp("", "ld-work-upload-*.bin")
	if err != nil {
		return nil, errs.Internal
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}()
	hasher := sha256.New()
	for _, chunk := range chunks {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		ref := chunkRef(session.ID, chunk)
		rc, size, err := storage.OpenRef(ctx, ref)
		if err != nil {
			return nil, err
		}
		written, copyErr := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(rc, chunk.SizeBytes+1))
		_ = rc.Close()
		if copyErr != nil {
			return nil, copyErr
		}
		if written != chunk.SizeBytes || (size > 0 && size != chunk.SizeBytes) {
			return nil, workInvalid("分片内容与记录不一致，请重新上传")
		}
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actual, session.SHA256) {
		return nil, workInvalid("完整文件摘要校验失败，请重新上传")
	}
	f, err := os.Open(tmpName)
	if err != nil {
		return nil, errs.Internal
	}
	result, putErr := PutAsset(ctx, gdb, appID, uid, workID, session.Kind, session.Ext, f, session.SizeBytes, session.Filename, "")
	_ = f.Close()
	if putErr != nil {
		return nil, putErr
	}
	if !strings.EqualFold(result.SHA256, session.SHA256) {
		return nil, workInvalid("完整性校验失败，请重新上传")
	}
	withWorkCleanup(ctx, func(bg context.Context) { cleanupWorkUploadSession(bg, gdb, session.ID) })
	return result, nil
}
