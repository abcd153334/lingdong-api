package upload

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/groupcfg"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/storageusage"
)

// 长期存储域错误（由 controller 映射到 errs 文件域错误码）。
var (
	// ErrLongTermStorageDisabled 表示该用户当前分组没有分配长期存储。
	ErrLongTermStorageDisabled = errors.New("该分组未分配长期存储")
	// ErrLongTermQuotaExceeded 表示写入后超过分组容量上限。
	ErrLongTermQuotaExceeded = errors.New("长期存储容量已满")
	// ErrLongTermInUse 表示长期文件仍被素材库/对话附件引用，不允许直接删除。
	ErrLongTermInUse = errors.New("该文件正被业务使用，请从来源删除")
)

// LongTermInUseError 携带引用来源名称（素材库/对话附件），用于返回明确提示。
type LongTermInUseError struct {
	Source string
}

func (e *LongTermInUseError) Error() string {
	if e.Source == "" {
		return ErrLongTermInUse.Error()
	}
	return fmt.Sprintf("该文件正被%s使用，请从来源删除", e.Source)
}

// Is 让 errors.Is(err, ErrLongTermInUse) 成立。
func (e *LongTermInUseError) Is(target error) bool { return target == ErrLongTermInUse }

// mapStorageUsageErr 把存储账本错误映射为上传域既有错误类型（保留原始数字供动态文案）。
func mapStorageUsageErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, storageusage.ErrStorageDisabled) {
		return fmt.Errorf("%w: %w", ErrLongTermStorageDisabled, err)
	}
	if errors.Is(err, storageusage.ErrQuotaExceeded) {
		return fmt.Errorf("%w: %w", ErrLongTermQuotaExceeded, err)
	}
	return err
}

// normalizeLongTermOrigin 只接受已知来源，未知/空值一律归到 openapi。
func normalizeLongTermOrigin(origin string) string {
	switch origin {
	case model.LongTermOriginMediaLibrary, model.LongTermOriginChatAttachment, model.LongTermOriginOpenAPI:
		return origin
	default:
		return model.LongTermOriginOpenAPI
	}
}

// longTermConcurrencyPrefix 是长期存储并发闸的 Redis 键前缀。
//
// 与临时上传（ld:up:cc:）分开：两套接口的并发额度互不挤占，
// 但上限仍复用 uploads.concurrency，避免再引入一个需要解释的新配置。
const longTermConcurrencyPrefix = "ld:lt:cc:"

// LongTermItem 是 longterm_files 的对外视图。
// 永久保存的文件（素材库/对话附件）不返回过期字段（ExpiresAt/RemainingSeconds 省略）。
type LongTermItem struct {
	ID               string     `json:"id"`
	Filename         string     `json:"filename"`
	SafeName         string     `json:"safe_name"`
	SizeBytes        int64      `json:"size_bytes"`
	ContentType      string     `json:"content_type"`
	URL              string     `json:"url"`
	KeyID            uint64     `json:"key_id"`
	KeyName          string     `json:"key_name,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	RemainingSeconds int64      `json:"remaining_seconds,omitempty"`
}

// LongTermDirect 是 `/sf/` 直链取回所需的记录与内容流。
type LongTermDirect struct {
	File  *model.LongTermFile
	Body  io.ReadCloser
	Size  int64
	Total int64
}

// CreateLongTerm 执行长期存储上传。
//
// 与临时上传的关系：
//   - 复用上传的类型/魔数/单文件上限/压缩/并发/请求体门（uploadcfg）；
//   - 不复用 uploads.retention_hours、uploads.user_total_mb、uploads.daily_limit_per_key；
//   - 不检查 uploads.enabled：长期存储是分组分配制，关闭方式是把 storage_mb 设为 0。
func CreateLongTerm(ctx context.Context, in CreateInput) (*model.LongTermFile, error) {
	s := uploadcfg.Current()
	ext := uploadcfg.NormalizeExt(filepath.Ext(in.Filename))
	if _, ok := s.TypeOf(ext); !ok {
		return nil, ErrTypeUnsupported
	}
	if in.Size <= 0 {
		return nil, ErrEmpty
	}
	if in.Size > s.LimitBytes(ext) {
		return nil, ErrTooLarge
	}

	release, ok := acquireConcurrencyScoped(longTermConcurrencyPrefix, s.Concurrency, in.UserID)
	if !ok {
		return nil, ErrConcurrency
	}
	defer release()

	group, err := longTermUserGroup(ctx, in.UserID)
	if err != nil {
		return nil, err
	}
	if _, ok := groupcfg.StoragePolicy(group); !ok {
		return nil, ErrLongTermStorageDisabled
	}

	// 嗅探文件头：先判类型合法性，再流式写入存储。
	head := make([]byte, 512)
	n, err := io.ReadFull(in.Reader, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, ErrEmpty
	}
	if n == 0 {
		return nil, ErrEmpty
	}
	if !typeGate(s, ext, head[:n]) {
		return nil, ErrTypeUnsupported
	}

	// 复用临时上传的压缩决策：压缩后才是最终写入字节、后缀与 MIME。
	body, size, outExt, mime, perr := prepareBody(ctx, s, ext, head[:n], in.Reader, in.Size)
	if perr != nil {
		return nil, perr
	}

	name := in.Filename
	if outExt != ext {
		name = withExt(in.Filename, outExt)
	}
	safeName := SafeName(name)
	id := ulid.New()
	// token 是不对外暴露的随机段：云桶公开读，若对象 key 能由 API 返回的 id/safe_name
	// 推导出来，任何拿到元信息的人都能绕过 /sf/ 的过期校验直读云对象。
	token := ulid.New()
	key := longTermStorageKey(in.UserID, id, token, safeName)

	// 非权威预检：用压缩后的实际大小尽早拒绝，避免白写对象。权威校验在事务内。
	if err := storageusage.PreflightUpload(ctx, in.UserID, size); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, mapStorageUsageErr(err)
	}

	// 版本控制桶下删除只产生删除标记：写进去就永远删不掉。写入前拦住。
	if err := ensureDeletableBucket(ctx); err != nil {
		return nil, err
	}

	ref, err := storage.PutActive(ctx, key, body, size, mime)
	if err != nil {
		if errors.Is(err, storage.ErrNotConfigured) {
			return nil, ErrStorageNotConfigured
		}
		return nil, ErrStorageUnavailable
	}

	now := time.Now().UTC()
	rec := &model.LongTermFile{
		ID: id, UserID: in.UserID, KeyID: in.KeyID,
		Filename: truncateRunes(name, 255), SafeName: safeName,
		SizeBytes: size, ContentType: mime, Origin: normalizeLongTermOrigin(in.Origin),
		StorageBackend: ref.Backend, StorageBucket: ref.Bucket, StorageKey: ref.Key,
		CreatedAt: now,
	}

	txErr := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 事务内做权威配额校验：advisory 锁串行化同用户并发写入，并覆盖项目可计费占用。
		// 分组可能在压缩期间被管理员改掉：以事务内读到的策略为准。
		p, err := storageusage.EnsureLongTermUploadTx(tx, in.UserID, size)
		if err != nil {
			return mapStorageUsageErr(err)
		}
		// 永久来源（素材库/对话附件）写哨兵时间；开放接口文件按分组有效期到期。
		rec.ExpiresAt = model.LongTermExpiresAt(rec.Origin, now, p.RetentionDays)
		if err := tx.Create(rec).Error; err != nil {
			return err
		}
		return storageusage.EnqueueUsageChanged(tx, in.UserID)
	})
	if txErr != nil {
		if _, derr := storage.DeleteRefVerified(ctx, ref); derr != nil {
			logStoreOrphan(ref, derr)
		}
		if errors.Is(txErr, ErrLongTermStorageDisabled) || errors.Is(txErr, ErrLongTermQuotaExceeded) {
			return nil, txErr
		}
		if errors.Is(txErr, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, txErr
	}
	return rec, nil
}

// ListLongTerm 返回未过期长期文件与总数；base 为直链站点前缀。
func ListLongTerm(ctx context.Context, f ListFilter, base string) ([]LongTermItem, int64, error) {
	q := db.DB.WithContext(ctx).Model(&model.LongTermFile{}).
		Where("user_id = ? AND expires_at > ?", f.UserID, time.Now())
	if f.KeyID > 0 {
		q = q.Where("key_id = ?", f.KeyID)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	orderBy := f.OrderBy
	if orderBy == "" {
		orderBy = "created_at DESC, id DESC"
	}
	var rows []model.LongTermFile
	if err := q.Order(orderBy).Offset(f.Offset).Limit(f.Limit).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	ids := make([]uint64, 0, len(rows))
	for i := range rows {
		if rows[i].KeyID > 0 {
			ids = append(ids, rows[i].KeyID)
		}
	}
	names := keyNamesOfIDs(ctx, ids)
	items := make([]LongTermItem, 0, len(rows))
	for i := range rows {
		items = append(items, LongTermView(&rows[i], names[rows[i].KeyID], base))
	}
	return items, total, nil
}

// GetLongTerm 按归属取单个长期文件元信息；过期即不存在。
func GetLongTerm(ctx context.Context, id string, scope Scope, base string) (LongTermItem, error) {
	var rec model.LongTermFile
	if err := db.DB.WithContext(ctx).Where("id = ?", id).First(&rec).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return LongTermItem{}, ErrNotFound
		}
		return LongTermItem{}, err
	}
	if rec.UserID != scope.UserID || (scope.KeyID != nil && rec.KeyID != *scope.KeyID) {
		return LongTermItem{}, ErrNotFound
	}
	if !rec.ExpiresAt.After(time.Now()) {
		return LongTermItem{}, ErrNotFound
	}
	keyName := ""
	if rec.KeyID > 0 {
		keyName = keyNamesOfIDs(ctx, []uint64{rec.KeyID})[rec.KeyID]
	}
	return LongTermView(&rec, keyName, base), nil
}

// DeleteLongTerm 删除长期文件：先复核存储对象，再删记录。
func DeleteLongTerm(ctx context.Context, id string, scope Scope) error {
	return deleteLongTerm(ctx, id, scope, false)
}

// DeleteLongTermForce 与 DeleteLongTerm 同一流程，但**不因已到期而拒绝**。
//
// 到期只让读路径不可见；对象与行仍可能存在（清理任务未跑、被阻塞或删除失败）。
// 素材库硬删必须真删，否则用户看到「删除成功」而存储里仍有残留。
func DeleteLongTermForce(ctx context.Context, id string, scope Scope) error {
	return deleteLongTerm(ctx, id, scope, true)
}

func deleteLongTerm(ctx context.Context, id string, scope Scope, allowExpired bool) error {
	var rec model.LongTermFile
	if err := db.DB.WithContext(ctx).Where("id = ?", id).First(&rec).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		return err
	}
	if rec.UserID != scope.UserID || (scope.KeyID != nil && rec.KeyID != *scope.KeyID) {
		return ErrNotFound
	}
	if !allowExpired && !rec.ExpiresAt.After(time.Now()) {
		return ErrNotFound
	}
	// 删除守卫：非开放接口文件仍被素材库/对话附件引用时禁止直删，必须从来源删除。
	// 强制删除（素材/对话释放、待清理任务）由内部流程在删除 owner 行后调用，不走守卫。
	if !allowExpired {
		source, gerr := longTermReferencingSource(ctx, &rec)
		if gerr != nil {
			return gerr
		}
		if source != "" {
			return &LongTermInUseError{Source: source}
		}
	}
	if _, derr := storage.DeleteRefVerified(ctx, storage.Ref{
		Backend: rec.StorageBackend, Bucket: rec.StorageBucket, Key: rec.StorageKey,
	}); derr != nil {
		if storageDead(derr) {
			return ErrStorageGone
		}
		return ErrStorageUnavailable
	}
	return db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&model.LongTermFile{}, "id = ?", id).Error; err != nil {
			return err
		}
		return storageusage.EnqueueUsageChanged(tx, rec.UserID)
	})
}

// longTermReferencingSource 返回仍在引用该长期文件的业务来源名称（无引用/开放接口为空）。
func longTermReferencingSource(ctx context.Context, rec *model.LongTermFile) (string, error) {
	check := func(table string) (bool, error) {
		var exists bool
		err := db.DB.WithContext(ctx).Raw(
			`SELECT EXISTS(SELECT 1 FROM `+table+` WHERE longterm_file_id = ?)`, rec.ID).Scan(&exists).Error
		return exists, err
	}
	switch rec.Origin {
	case model.LongTermOriginOpenAPI:
		return "", nil
	case model.LongTermOriginMediaLibrary:
		ok, err := check("canvas_media_items")
		if err != nil || !ok {
			return "", err
		}
		return "素材库", nil
	case model.LongTermOriginChatAttachment:
		ok, err := check("llm_chat_attachments")
		if err != nil || !ok {
			return "", err
		}
		return "对话附件", nil
	default:
		// 历史/异常来源：两张 owner 表都确认一遍，避免被当作开放接口文件误删。
		if ok, err := check("canvas_media_items"); err != nil {
			return "", err
		} else if ok {
			return "素材库", nil
		}
		if ok, err := check("llm_chat_attachments"); err != nil {
			return "", err
		} else if ok {
			return "对话附件", nil
		}
		return "", nil
	}
}

// LongTermUsageOf 返回账号维度的统一存储用量（用户端与管理台共用同一口径）。
func LongTermUsageOf(ctx context.Context, userID uint64) (storageusage.UsageSnapshot, error) {
	out, err := storageusage.Snapshot(ctx, userID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return storageusage.UsageSnapshot{}, ErrNotFound
		}
		return storageusage.UsageSnapshot{}, err
	}
	return out, nil
}

// PurgeExpiredLongTerm 清理到期长期文件（对象 + 记录）。
func PurgeExpiredLongTerm(ctx context.Context, batch int) (storage.PurgeStats, error) {
	usable := storage.UsableBackends()
	return storage.PurgeExpired(ctx, batch, storage.PurgeOps{
		Kind: "longterm",
		Pick: func(ctx context.Context, limit int) ([]storage.PurgeRow, error) {
			var rows []model.LongTermFile
			err := db.DB.WithContext(ctx).
				Where("expires_at <= now()").
				Where("storage_backend IN ?", usable).
				Where("storage_backend = 'none' OR storage_bucket <> ''").
				Order("expires_at ASC, id ASC").Limit(limit).Find(&rows).Error
			if err != nil {
				return nil, err
			}
			out := make([]storage.PurgeRow, 0, len(rows))
			for i := range rows {
				out = append(out, storage.PurgeRow{
					ID:     rows[i].ID,
					Bytes:  rows[i].SizeBytes,
					UserID: rows[i].UserID,
					Ref: storage.Ref{
						Backend: rows[i].StorageBackend,
						Bucket:  rows[i].StorageBucket,
						Key:     rows[i].StorageKey,
					},
				})
			}
			return out, nil
		},
		DeleteRow: func(ctx context.Context, id string) (int64, error) {
			res := db.DB.WithContext(ctx).Delete(&model.LongTermFile{}, "id = ?", id)
			return res.RowsAffected, res.Error
		},
		AfterDelete: func(ctx context.Context, row storage.PurgeRow) {
			if row.UserID == 0 {
				return
			}
			if err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				return storageusage.EnqueueUsageChanged(tx, row.UserID)
			}); err != nil {
				logger.L().Warn("长期到期清理后入队用量事件失败",
					zap.Uint64("user_id", row.UserID), zap.Error(err))
			}
		},
		Blocked: func(ctx context.Context) (map[string]int64, error) {
			return countBlockedLongTerm(ctx, usable)
		},
	})
}

// OpenLongTermDirect 按 `/sf/` 直链打开内容；不存在/过期一律 ErrExpired。
func OpenLongTermDirect(ctx context.Context, id string, offset, length int64, ranged bool) (*LongTermDirect, error) {
	if offset < 0 {
		offset = 0
	}
	if id == "" || len(id) > 26 {
		return nil, ErrExpired
	}
	var rec model.LongTermFile
	if err := db.DB.WithContext(ctx).Where("id = ?", id).First(&rec).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrExpired
		}
		return nil, err
	}
	if !rec.ExpiresAt.After(time.Now()) {
		return nil, ErrExpired
	}
	ref := storage.Ref{Backend: rec.StorageBackend, Bucket: rec.StorageBucket, Key: rec.StorageKey}
	body, size, total, err := openRefContent(ctx, ref, rec.SizeBytes, offset, length, ranged)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrObjectNotFound):
			return nil, ErrExpired
		case storageDead(err):
			return nil, ErrStorageGone
		}
		return nil, ErrStorageUnavailable
	}
	return &LongTermDirect{File: &rec, Body: body, Size: size, Total: total}, nil
}

// LongTermView 把记录转为对外视图。
//
// URL 一律是平台 `/sf/{id}/{name}`，**不下发云存储公开地址**：
// 云桶是公开读、地址永久有效，直接下发会让“到期不可访问”只依赖清理任务，
// 清理延迟或失败时文件仍可被直接读取。统一走 `/sf/` 后，每次访问都先校验
// expires_at；云后端由平台代理读取，不再泄露永久对象地址。
//
// 永久保存的文件（哨兵 expires_at）不返回 expires_at / remaining_seconds，
// 不把哨兵值与 time.Until 的饱和结果暴露给调用方。
func LongTermView(rec *model.LongTermFile, keyName, base string) LongTermItem {
	item := LongTermItem{
		ID: rec.ID, Filename: rec.Filename, SafeName: rec.SafeName,
		SizeBytes: rec.SizeBytes, ContentType: rec.ContentType,
		URL:   BuildLongTermURL(base, rec.ID, rec.SafeName),
		KeyID: rec.KeyID, KeyName: keyName,
		CreatedAt: rec.CreatedAt,
	}
	if model.IsPermanentExpiresAt(rec.ExpiresAt) {
		return item
	}
	exp := rec.ExpiresAt
	item.ExpiresAt = &exp
	if rec.ExpiresAt.After(time.Now()) {
		item.RemainingSeconds = int64(time.Until(rec.ExpiresAt).Seconds())
	}
	return item
}

// BuildLongTermURL 拼接长期存储直链：{base}/sf/{id}/{safe_name}。
func BuildLongTermURL(base, id, safeName string) string {
	return strings.TrimRight(base, "/") + "/sf/" + id + "/" + safeName
}

// longTermStorageKey 生成对象 key：longterm/{token}/{uid}/{id}/{safe_name}。
//
// token 是不对外暴露的随机段，用于防止「云桶公开读 + API 暴露 id/safe_name」
// 时对象 key 被推导出来，绕过 /sf/ 的过期校验直读云对象。
func longTermStorageKey(userID uint64, id, token, safeName string) string {
	return objectKey("longterm/"+token, userID, id, safeName)
}

// 桶可删性探测的结果缓存：每次上传都 HeadBucket 太贵，5 分钟刷新一次即可。
var (
	bucketGuardMu        sync.Mutex
	bucketGuardCheckedAt time.Time
	bucketGuardVersioned bool
)

const bucketGuardTTL = 5 * time.Minute

// ensureDeletableBucket 在写对象前确认当前桶没有开启版本控制。
//
// 探测失败（网络/权限）**不阻断上传**：只有明确读到「版本控制」才拒绝，
// 否则一次抖动会让所有上传失败。
func ensureDeletableBucket(ctx context.Context) error {
	bucketGuardMu.Lock()
	defer bucketGuardMu.Unlock()
	if time.Since(bucketGuardCheckedAt) < bucketGuardTTL {
		if bucketGuardVersioned {
			return ErrStorageVersioned
		}
		return nil
	}
	bucketGuardCheckedAt = time.Now()
	bucketGuardVersioned = false
	ref, err := storage.ActiveRef()
	if err != nil || ref.Bucket == "" {
		return nil // 本地后端没有桶概念；未配置时交给既有错误路径
	}
	st, err := storage.ForRef(ref)
	if err != nil {
		return nil
	}
	state, err := st.CheckBucket(ctx)
	if err != nil {
		return nil
	}
	if state.Versioned {
		bucketGuardVersioned = true
		return ErrStorageVersioned
	}
	return nil
}

// longTermUserGroup 读取用户当前分组；用户不存在按 ErrNotFound 处理。
func longTermUserGroup(ctx context.Context, userID uint64) (string, error) {
	var u model.User
	if err := db.DB.WithContext(ctx).Select("id", `"group"`).First(&u, userID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", ErrNotFound
		}
		return "", err
	}
	return u.Group, nil
}

// countBlockedLongTerm 统计到期但没进候选集的行，按原因分档。
func countBlockedLongTerm(ctx context.Context, usable []string) (map[string]int64, error) {
	out := map[string]int64{}
	var n int64
	if err := db.DB.WithContext(ctx).Model(&model.LongTermFile{}).
		Where("expires_at <= now() AND storage_backend NOT IN ?", usable).
		Count(&n).Error; err != nil {
		return nil, err
	}
	if n > 0 {
		out["backend"] = n
	}
	n = 0
	if err := db.DB.WithContext(ctx).Model(&model.LongTermFile{}).
		Where("expires_at <= now() AND storage_backend IN ? AND storage_backend <> 'none' AND storage_bucket = ''", usable).
		Count(&n).Error; err != nil {
		return nil, err
	}
	if n > 0 {
		out["bucket"] = n
	}
	return out, nil
}
