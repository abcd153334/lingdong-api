package service

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	dm "lingdong-api/apps/default/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/storage"
)

const (
	// WorkUploadChunkSize 是分片大小；会话创建时随响应下发，客户端按此切分。
	WorkUploadChunkSize  int64 = 8 << 20
	workUploadSessionTTL       = 24 * time.Hour
	workUploadMaxChunks        = 4096
)

type WorkUploadSessionView struct {
	SessionID string `json:"sessionId"`
	ChunkSize int64  `json:"chunkSize"`
	Uploaded  []int  `json:"uploaded"`
}

type CreateUploadSessionInput struct {
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	Ext      string `json:"ext"`
	Filename string `json:"filename"`
}

func loadWorkDraftForUpload(ctx context.Context, gdb *gorm.DB, appID, uid uint64, workID string) (*dm.Work, error) {
	var w dm.Work
	if err := gdb.WithContext(ctx).Where("id = ? AND app_id = ? AND user_id = ?", workID, appID, uid).
		First(&w).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrWorkNotFound
		}
		return nil, err
	}
	if w.Status != dm.WorkStatusDraft && w.Status != dm.WorkStatusRejected {
		return nil, ErrWorkState
	}
	return &w, nil
}

func uploadChunkBytes(size, chunkSize int64, index int) int64 {
	offset := int64(index) * chunkSize
	if offset >= size {
		return 0
	}
	remaining := size - offset
	if remaining > chunkSize {
		return chunkSize
	}
	return remaining
}

func uploadChunkCount(size, chunkSize int64) int {
	if size <= 0 || chunkSize <= 0 {
		return 0
	}
	n := int((size + chunkSize - 1) / chunkSize)
	return n
}

func chunkObjectKey(sessionID string, index int) string {
	return fmt.Sprintf("works-upload/%s/%d", sessionID, index)
}

// CreateUploadSession 校验草稿/类型/大小后创建分片上传会话，并惰性清理过期会话。
func CreateUploadSession(ctx context.Context, gdb *gorm.DB, appID, uid uint64, workID, kind string, in CreateUploadSessionInput) (*WorkUploadSessionView, error) {
	kind, ok := workKindOf(kind)
	if !ok {
		return nil, workInvalid("资产类型不合法")
	}
	if _, err := loadWorkDraftForUpload(ctx, gdb, appID, uid, workID); err != nil {
		return nil, err
	}
	ext := uploadcfg.NormalizeExt(in.Ext)
	if !allottedExt(kind, ext) {
		return nil, ErrWorkTypeUnsupported
	}
	limit := sizeLimit(kind)
	if in.Size <= 0 || in.Size > limit {
		return nil, ErrWorkTooLarge
	}
	sha := strings.ToLower(strings.TrimSpace(in.SHA256))
	if !sha256Pattern.MatchString(sha) {
		return nil, workInvalid("文件摘要不合法")
	}
	filename := strings.TrimSpace(in.Filename)
	if filename == "" {
		filename = "asset." + ext
	}
	if len([]rune(filename)) > 200 {
		filename = string([]rune(filename)[:200])
	}
	cleanupExpiredWorkUploadSessions(ctx, gdb, 20)

	now := time.Now().UTC()
	session := &dm.WorkUploadSession{
		ID:        ulid.New(),
		AppID:     appID,
		UserID:    uid,
		WorkID:    workID,
		Kind:      kind,
		Ext:       ext,
		Filename:  filename,
		SizeBytes: in.Size,
		SHA256:    sha,
		ChunkSize: WorkUploadChunkSize,
		CreatedAt: now,
		ExpiresAt: now.Add(workUploadSessionTTL),
	}
	if err := gdb.WithContext(ctx).Create(session).Error; err != nil {
		return nil, err
	}
	return &WorkUploadSessionView{SessionID: session.ID, ChunkSize: session.ChunkSize, Uploaded: []int{}}, nil
}

func loadUploadSession(ctx context.Context, gdb *gorm.DB, appID, uid uint64, workID, kind, sessionID string) (*dm.WorkUploadSession, error) {
	kind, ok := workKindOf(kind)
	if !ok {
		return nil, workInvalid("资产类型不合法")
	}
	if _, err := loadWorkDraftForUpload(ctx, gdb, appID, uid, workID); err != nil {
		return nil, err
	}
	var session dm.WorkUploadSession
	if err := gdb.WithContext(ctx).
		Where("id = ? AND app_id = ? AND user_id = ? AND work_id = ? AND kind = ?", sessionID, appID, uid, workID, kind).
		First(&session).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, workInvalid("上传会话不存在或已过期")
		}
		return nil, err
	}
	if time.Now().UTC().After(session.ExpiresAt) {
		return nil, workInvalid("上传会话已过期，请重新上传")
	}
	return &session, nil
}

func uploadedChunkIndices(ctx context.Context, gdb *gorm.DB, sessionID string) ([]int, error) {
	var rows []dm.WorkUploadChunk
	if err := gdb.WithContext(ctx).Where("session_id = ?", sessionID).Order("chunk_index ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]int, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.Index)
	}
	return out, nil
}

// GetUploadSession 返回已上传分片序号，供客户端断点续传。
func GetUploadSession(ctx context.Context, gdb *gorm.DB, appID, uid uint64, workID, kind, sessionID string) (*WorkUploadSessionView, error) {
	session, err := loadUploadSession(ctx, gdb, appID, uid, workID, kind, sessionID)
	if err != nil {
		return nil, err
	}
	uploaded, err := uploadedChunkIndices(ctx, gdb, session.ID)
	if err != nil {
		return nil, err
	}
	return &WorkUploadSessionView{SessionID: session.ID, ChunkSize: session.ChunkSize, Uploaded: uploaded}, nil
}

type WorkUploadChunkView struct {
	Index     int    `json:"index"`
	SizeBytes int64  `json:"size"`
	SHA256    string `json:"sha256"`
}

// PutUploadChunk 幂等写入一个分片：校验会话归属/过期/序号/精确长度后写对象并 upsert 分片行。
func PutUploadChunk(ctx context.Context, gdb *gorm.DB, appID, uid uint64, workID, kind, sessionID string, index int, body io.Reader) (*WorkUploadChunkView, error) {
	session, err := loadUploadSession(ctx, gdb, appID, uid, workID, kind, sessionID)
	if err != nil {
		return nil, err
	}
	total := uploadChunkCount(session.SizeBytes, session.ChunkSize)
	if total > workUploadMaxChunks || index < 0 || index >= total {
		return nil, workInvalid("分片序号超出范围")
	}
	expected := uploadChunkBytes(session.SizeBytes, session.ChunkSize, index)
	br := bufio.NewReaderSize(body, 64*1024)
	raw, readErr := io.ReadAll(io.LimitReader(br, expected+1))
	if readErr != nil {
		return nil, workInvalid("分片读取失败")
	}
	if int64(len(raw)) != expected {
		return nil, workInvalid("分片长度与声明不一致")
	}
	sum := sha256.Sum256(raw)
	sha := hex.EncodeToString(sum[:])
	ref, err := storage.PutActive(ctx, chunkObjectKey(session.ID, index), bytes.NewReader(raw), int64(len(raw)), "application/octet-stream")
	if err != nil {
		if errors.Is(err, storage.ErrNotConfigured) {
			return nil, err
		}
		return nil, err
	}
	row := dm.WorkUploadChunk{
		SessionID:      session.ID,
		Index:          index,
		SizeBytes:      int64(len(raw)),
		SHA256:         sha,
		StorageBackend: ref.Backend,
		StorageBucket:  ref.Bucket,
		CreatedAt:      time.Now().UTC(),
	}
	if err := gdb.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "session_id"}, {Name: "chunk_index"}},
		DoUpdates: clause.AssignmentColumns([]string{"size_bytes", "sha256", "storage_backend", "storage_bucket", "created_at"}),
	}).Create(&row).Error; err != nil {
		return nil, err
	}
	return &WorkUploadChunkView{Index: index, SizeBytes: int64(len(raw)), SHA256: sha}, nil
}

// CompleteUploadSession 合并分片、校验整包 sha256 后复用 PutAsset 落最终资产并清理会话。
func CompleteUploadSession(ctx context.Context, gdb *gorm.DB, appID, uid uint64, workID, kind, sessionID string) (*AssetResult, error) {
	session, err := loadUploadSession(ctx, gdb, appID, uid, workID, kind, sessionID)
	if err != nil {
		return nil, err
	}
	totalChunks := uploadChunkCount(session.SizeBytes, session.ChunkSize)
	var chunks []dm.WorkUploadChunk
	if err := gdb.WithContext(ctx).Where("session_id = ?", session.ID).Order("chunk_index ASC").Find(&chunks).Error; err != nil {
		return nil, err
	}
	if len(chunks) != totalChunks {
		return nil, workInvalid("分片尚未上传完成")
	}
	for i, chunk := range chunks {
		if chunk.Index != i || chunk.SizeBytes != uploadChunkBytes(session.SizeBytes, session.ChunkSize, i) {
			return nil, workInvalid("分片不完整，请重新上传")
		}
	}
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
		ref := storage.Ref{Backend: chunk.StorageBackend, Bucket: chunk.StorageBucket, Key: chunkObjectKey(session.ID, chunk.Index)}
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
	if actual != strings.ToLower(session.SHA256) {
		cleanupWorkUploadSession(ctx, gdb, session.ID)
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
		cleanupWorkUploadSession(ctx, gdb, session.ID)
		return nil, workInvalid("完整性校验失败，请重新上传")
	}
	cleanupWorkUploadSession(ctx, gdb, session.ID)
	return result, nil
}

// cleanupWorkUploadSession 删除会话、分片行与分片对象（对象删除失败仅留日志）。
func cleanupWorkUploadSession(ctx context.Context, gdb *gorm.DB, sessionID string) {
	var chunks []dm.WorkUploadChunk
	if err := gdb.WithContext(ctx).Where("session_id = ?", sessionID).Find(&chunks).Error; err != nil {
		return
	}
	if err := gdb.WithContext(ctx).Where("session_id = ?", sessionID).Delete(&dm.WorkUploadChunk{}).Error; err != nil {
		logger.L().Warn("清理上传分片记录失败", zap.String("session_id", sessionID), zap.Error(err))
		return
	}
	if err := gdb.WithContext(ctx).Where("id = ?", sessionID).Delete(&dm.WorkUploadSession{}).Error; err != nil {
		logger.L().Warn("清理上传会话失败", zap.String("session_id", sessionID), zap.Error(err))
	}
	for _, chunk := range chunks {
		ref := storage.Ref{Backend: chunk.StorageBackend, Bucket: chunk.StorageBucket, Key: chunkObjectKey(sessionID, chunk.Index)}
		if _, err := storage.DeleteRefVerified(ctx, ref); err != nil {
			logger.L().Warn("清理上传分片对象失败", zap.String("session_id", sessionID), zap.Error(err))
		}
	}
}

// CleanupWorkUploadSessions 删除某作品的全部上传会话（作品草稿/被驳回作品删除时调用）。
func CleanupWorkUploadSessions(ctx context.Context, gdb *gorm.DB, workID string) {
	var sessions []dm.WorkUploadSession
	if err := gdb.WithContext(ctx).Where("work_id = ?", workID).Find(&sessions).Error; err != nil {
		return
	}
	for _, session := range sessions {
		cleanupWorkUploadSession(ctx, gdb, session.ID)
	}
}

// CleanupExpiredWorkUploadSessions 是过期发布分片会话的周期清理入口（worker 调用）。
func CleanupExpiredWorkUploadSessions(ctx context.Context, gdb *gorm.DB, limit int) {
	cleanupExpiredWorkUploadSessions(ctx, gdb, limit)
}

// cleanupExpiredWorkUploadSessions 惰性清理过期会话（每张表清理有界批次，避免无界扫描）。
func cleanupExpiredWorkUploadSessions(ctx context.Context, gdb *gorm.DB, limit int) {
	if limit <= 0 {
		limit = 10
	}
	var sessions []dm.WorkUploadSession
	if err := gdb.WithContext(ctx).Where("expires_at < ?", time.Now().UTC()).Limit(limit).Find(&sessions).Error; err != nil {
		return
	}
	for _, session := range sessions {
		cleanupWorkUploadSession(ctx, gdb, session.ID)
	}
}
