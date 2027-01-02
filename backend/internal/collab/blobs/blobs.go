// Package blobs 是画布协作的不可变内容寻址对象与路径/输出投影服务。
//
// 原则：
//   - blob 以 sha256 为唯一键，写入幂等、内容不可变、无 ETag 补丁；
//   - 对象字节走既有 storage 适配层（OSS/COS/S3/本地），记录三元组定位；
//   - 工作区路径与节点输出是服务端派生的只读索引，不依赖客户端租约或磁盘目录。
package blobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/collab/events"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/storageusage"
)

const (
	MaxBlobBytes    = 512 * 1024 * 1024
	MaxPathLen      = 512
	MaxProjectPaths = 100000
)

type Service struct {
	DB *gorm.DB
}

func NewService(gdb *gorm.DB) *Service { return &Service{DB: gdb} }

// LinkProjectBlob 登记项目对 blob 的归属（幂等）；项目必须存在且 blob 不处于回墓碑。
func (s *Service) LinkProjectBlob(ctx context.Context, projectID, blobID string) error {
	if strings.TrimSpace(projectID) == "" || len(blobID) != 64 {
		return nil
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return s.linkProjectBlobCheckedTx(tx, projectID, blobID)
	})
}

// ReserveProjectUpload 为项目 blob 两步上传做权威配额准入并写入待绑定预留。
//
// 锁序与 putPath 一致：项目行（FOR KEY SHARE）→ 用户配额 advisory → 写 pending。
func (s *Service) ReserveProjectUpload(ctx context.Context, projectID string, ownerID uint64, size int64) (string, error) {
	var id string
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockProjectForRefTx(tx, projectID); err != nil {
			return err
		}
		pid, err := storageusage.AdmitProjectUploadTx(tx, ownerID, projectID, size)
		if err != nil {
			return err
		}
		id = pid
		return nil
	})
	if err != nil {
		return "", joinQuotaErr(err)
	}
	return id, nil
}

// ProjectHasBlob 判断 blob 是否归属该项目；项目读取权限的唯一裁决口径。
func (s *Service) ProjectHasBlob(ctx context.Context, projectID, blobID string) (bool, error) {
	if strings.TrimSpace(projectID) == "" || len(blobID) != 64 {
		return false, nil
	}
	var count int64
	if err := s.DB.WithContext(ctx).Model(&model.ProjectBlob{}).
		Where("project_id = ? AND blob_id = ?", projectID, blobID).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// linkProjectBlobTx 在事务内登记项目-blob 归属（ON CONFLICT DO NOTHING）。
// 调用方必须已确认项目与 blob 的存在性锁（linkProjectBlobCheckedTx 或 putPath/UpsertOutput）。
func linkProjectBlobTx(tx *gorm.DB, projectID, blobID string) error {
	if blobID == "" {
		return nil
	}
	row := model.ProjectBlob{ProjectID: projectID, BlobID: blobID, CreatedAt: time.Now()}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error
}

// lockProjectForRefTx 锁定项目行（FOR KEY SHARE）并确认存在。
//
// 与项目删除事务的 FOR UPDATE 互斥：删除提交后新引用不可能再长出来。
func lockProjectForRefTx(tx *gorm.DB, projectID string) error {
	var ids []string
	if err := tx.Raw(`SELECT id FROM canvas_projects WHERE id = ? FOR KEY SHARE`, projectID).
		Scan(&ids).Error; err != nil {
		return err
	}
	if len(ids) == 0 {
		return errs.NotFound.WithMessage("项目不存在")
	}
	return nil
}

// lockBlobForRefTx 锁定活跃 blob 行（FOR UPDATE）且拒绝墓碑。
//
// 为什么是 FOR UPDATE 而不是 FOR SHARE：引用建立后同一事务会
// `UPDATE blobs SET last_used_at`；多个并发上传同内容时，FOR SHARE 持有者
// 同时升级为行排他锁会互相死锁（PostgreSQL 40P01）。直接取排他锁与
// 项目删除 GC 的 FOR UPDATE 同序（项目行 → blob 行），并发安全。
//
// 空 blobID（目录路径）跳过；不存在或处于回收墓碑都视为无效引用。
func lockBlobForRefTx(tx *gorm.DB, blobID string) error {
	if blobID == "" {
		return nil
	}
	var ids []string
	if err := tx.Raw(`SELECT sha256 FROM blobs WHERE sha256 = ? AND deleting_at IS NULL FOR UPDATE`, blobID).
		Scan(&ids).Error; err != nil {
		return err
	}
	if len(ids) == 0 {
		return errs.InvalidParam.WithMessage("引用的 blob 不存在")
	}
	return nil
}

// linkProjectBlobCheckedTx 按统一锁序（项目行 → blob 行）校验并登记归属。
func (s *Service) linkProjectBlobCheckedTx(tx *gorm.DB, projectID, blobID string) error {
	if err := lockProjectForRefTx(tx, projectID); err != nil {
		return err
	}
	if err := lockBlobForRefTx(tx, blobID); err != nil {
		return err
	}
	if err := linkProjectBlobTx(tx, projectID, blobID); err != nil {
		return err
	}
	return touchBlobLastUsedTx(tx, blobID)
}

// quotaMode 控制路径/输出写入时的配额行为。
type quotaMode int

const (
	// quotaEnforce：默认，写后权威校验并可能回滚（客户端写入）。
	quotaEnforce quotaMode = iota
	// quotaAllowOver：在途任务产物豁免（已准入任务不因配额丢结果，写后用量可暂时超额）。
	quotaAllowOver
	// quotaSkip：服务端投影/内部路径，不参与配额与用量事件。
	quotaSkip
)

// projectOwnerTx 读取项目 owner（project_members 为唯一真相；项目已先锁）。
func projectOwnerTx(tx *gorm.DB, projectID string) (uint64, error) {
	var ids []uint64
	if err := tx.Raw(`SELECT user_id FROM project_members
		WHERE project_id = ? AND role = 'owner' LIMIT 1`, projectID).Scan(&ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	return ids[0], nil
}

// touchBlobLastUsedTx 在真实引用建立点刷新 blob 最近使用时间，修复「上传→引用落盘」的回收租约窗口。
func touchBlobLastUsedTx(tx *gorm.DB, blobID string) error {
	if blobID == "" {
		return nil
	}
	return tx.Exec(`UPDATE blobs SET last_used_at = now() WHERE sha256 = ? AND deleting_at IS NULL`, blobID).Error
}

// isQuotaExemptPath 判断路径是否不占用户文件配额（内部运行时 + 服务端物化投影）。
func isQuotaExemptPath(raw string) bool {
	if IsInternalPath(raw) {
		return true
	}
	return strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/")), "/"), "project.json")
}

// isBillableProjectPath 与存储账本 SQL 的路径判定保持一致（空路径/非法路径按可计费处理）。
func isBillableProjectPath(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return true
	}
	p := raw
	if clean, err := NormalizeProjectPath(raw); err == nil {
		p = clean
	}
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, ".agent/") || strings.HasPrefix(lower, ".preview/") || lower == "project.json" {
		return false
	}
	return true
}

// joinQuotaErr 把存储账本错误包装为画布可识别的错误（保留数值供动态文案使用）。
func joinQuotaErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, storageusage.ErrStorageDisabled) {
		return errors.Join(errs.StorageDisabled, err)
	}
	if errors.Is(err, storageusage.ErrQuotaExceeded) {
		return errors.Join(errs.CanvasStorageQuota, err)
	}
	return err
}

// Put 流式计算 sha256 并写入不可变 blob；同 hash 活跃且物理对象可读时才复用（幂等）。
//
// 物理对象与内容身份分离：活跃行先校验对象存在，缺失或后端不可用时写入新代对象
// （`blobs/<sha>/<ulid>`）并用 CAS 替换记录定位；命中墓碑或不存在时 UPSERT 复活/建行。
// 旧墓碑的清理只作用于旧 storage_key，不会阻塞同内容再次上传，也不会误删新代对象。
func (s *Service) Put(ctx context.Context, ownerID uint64, r io.Reader, size int64, mime, source string) (*model.Blob, error) {
	return s.PutWithProgress(ctx, ownerID, r, size, mime, source, nil)
}

// PutWithProgress 与 Put 同一条写入实现，额外在对象存储上传阶段回调已上传字节
// onProgress(done, total)（累计 0..size；快路径直接回报 size）。
func (s *Service) PutWithProgress(ctx context.Context, ownerID uint64, r io.Reader, size int64, mime, source string, onProgress func(done, total int64)) (*model.Blob, error) {
	if size <= 0 {
		return nil, errs.InvalidParam.WithMessage("文件内容为空")
	}
	if size > MaxBlobBytes {
		return nil, errs.InvalidParam.WithMessage("文件超过单文件上限")
	}
	tmp, err := os.CreateTemp("", "ld-blob-*")
	if err != nil {
		return nil, errs.Internal
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}()
	hasher := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(ctxCheckReader{ctx: ctx, r: r}, MaxBlobBytes+1))
	if err != nil {
		return nil, err
	}
	if written > MaxBlobBytes {
		return nil, errs.InvalidParam.WithMessage("文件超过单文件上限")
	}
	if written != size {
		return nil, errs.InvalidParam.WithMessage("文件长度与声明不一致")
	}
	sum := hex.EncodeToString(hasher.Sum(nil))
	return s.putSpooled(ctx, ownerID, tmp, size, sum, mime, source, onProgress)
}

// ctxCheckReader 在每次 Read 前检查取消，避免取消后仍把整个大文件复制进临时目录。
type ctxCheckReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxCheckReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// progressReadCloser 统计从存储层实际读出的字节并回调（上传阶段进度）。
type progressReadCloser struct {
	r          io.Reader
	total      int64
	done       int64
	onProgress func(done, total int64)
}

func (p *progressReadCloser) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.done += int64(n)
		done := p.done
		if done > p.total {
			done = p.total
		}
		if p.onProgress != nil {
			p.onProgress(done, p.total)
		}
	}
	return n, err
}

func (p *progressReadCloser) Close() error { return nil }

// PutFile 复用调用方已落盘并已计算 sha256 的临时文件写入不可变 blob。
//
// 与 Put 的区别：不复制临时文件、不重算 hash；临时文件生命周期仍由调用方负责。
func (s *Service) PutFile(ctx context.Context, ownerID uint64, tempPath string, size int64, sha, mime, source string) (*model.Blob, error) {
	if size <= 0 {
		return nil, errs.InvalidParam.WithMessage("文件内容为空")
	}
	if size > MaxBlobBytes {
		return nil, errs.InvalidParam.WithMessage("文件超过单文件上限")
	}
	sum := strings.ToLower(strings.TrimSpace(sha))
	if len(sum) != 64 || !isHex(sum) {
		return nil, errs.InvalidParam.WithMessage("文件摘要不合法")
	}
	f, err := os.Open(tempPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() != size {
		return nil, errs.InvalidParam.WithMessage("文件长度与声明不一致")
	}
	return s.putSpooled(ctx, ownerID, f, size, sum, mime, source, nil)
}

// putSpooled 是 Put/PutFile/PutWithProgress 的共同写入路径：读取已落盘文件、写对象存储并维护 blob 行。
func (s *Service) putSpooled(ctx context.Context, ownerID uint64, r io.ReadSeeker, size int64, sum, mime, source string, onProgress func(done, total int64)) (*model.Blob, error) {
	notifyFull := func() {
		if onProgress != nil {
			onProgress(size, size)
		}
	}
	// 快路径：已有活跃行且物理对象确实存在才复用；对象丢失/后端不可用时
	// 不能因为内容寻址命中就返回失效行，否则同内容重复上传永远 404。
	existing, err := s.findLiveBlob(ctx, sum)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		exists, herr := s.blobObjectExists(ctx, existing)
		if herr != nil {
			return nil, herr
		}
		if exists {
			now := time.Now()
			if err := s.touchBlobLastUsed(ctx, sum, now); err != nil {
				return nil, err
			}
			existing.LastUsedAt = now
			notifyFull()
			return existing, nil
		}
	}

	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, errs.Internal
	}
	key := blobGenerationKey(sum)
	var reader io.Reader = r
	if onProgress != nil {
		reader = &progressReadCloser{r: r, total: size, onProgress: onProgress}
	}
	ref, err := storage.PutActive(ctx, key, reader, size, mime)
	if err != nil {
		return nil, err
	}
	blobMime := mime
	if blobMime == "" {
		blobMime = "application/octet-stream"
	}
	now := time.Now()
	if existing != nil {
		// 只有确认旧对象缺失/后端失效后才会走到这里：用当前生效后端写出的新代对象
		// 原子替换旧定位；路径与归属都按 sha 引用，所有历史路径随此修复恢复可读。
		res := s.DB.WithContext(ctx).Model(&model.Blob{}).
			Where("sha256 = ? AND deleting_at IS NULL AND backend = ? AND bucket = ? AND storage_key = ?",
				sum, existing.Backend, existing.Bucket, existing.StorageKey).
			Updates(map[string]any{
				"size":         size,
				"mime":         blobMime,
				"backend":      ref.Backend,
				"bucket":       ref.Bucket,
				"storage_key":  ref.Key,
				"owner_id":     ownerID,
				"source":       source,
				"last_used_at": now,
			})
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected == 1 {
			existing.Size, existing.Mime = size, blobMime
			existing.Backend, existing.Bucket, existing.StorageKey = ref.Backend, ref.Bucket, ref.Key
			existing.OwnerID, existing.Source, existing.LastUsedAt = ownerID, source, now
			notifyFull()
			return existing, nil
		}
		// 并发修复或行被回收：以当前活跃行为准；行已不存在则继续走下方 INSERT。
		current, err := s.findLiveBlob(ctx, sum)
		if err != nil {
			return nil, err
		}
		if current != nil {
			notifyFull()
			return current, nil
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		res := s.DB.WithContext(ctx).Exec(`
			INSERT INTO blobs (sha256, size, mime, backend, bucket, storage_key, owner_id, source, created_at, last_used_at, deleting_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
			ON CONFLICT (sha256) DO UPDATE SET
				size = EXCLUDED.size,
				mime = EXCLUDED.mime,
				backend = EXCLUDED.backend,
				bucket = EXCLUDED.bucket,
				storage_key = EXCLUDED.storage_key,
				owner_id = EXCLUDED.owner_id,
				source = EXCLUDED.source,
				last_used_at = EXCLUDED.last_used_at,
				deleting_at = NULL
			WHERE blobs.deleting_at IS NOT NULL`,
			sum, size, blobMime, ref.Backend, ref.Bucket, ref.Key, ownerID, source, now, now)
		if res.Error != nil {
			return nil, res.Error
		}
		var got model.Blob
		if err := s.DB.WithContext(ctx).Where("sha256 = ? AND deleting_at IS NULL", sum).First(&got).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) && res.RowsAffected == 0 && attempt == 0 {
				// 冲突行在查回前被清理：同一对象 key 重新 UPSERT 一次。
				continue
			}
			return nil, err
		}
		if res.RowsAffected == 0 && got.StorageKey != ref.Key {
			// 并发 Put 先写入并占据了活跃行；本次新代对象未被采用，留待桶扫描按宽限期回收。
			notifyFull()
			return &got, nil
		}
		notifyFull()
		return &got, nil
	}
	return nil, errs.StorageUnavailable.WithMessage("文件正在写入，请稍后重试")
}

// blobGenerationKey 生成一代物理对象 key：`blobs/<sha>/<26位 ULID>`。
//
// 代际后缀保证同一内容被回收/复活多次时互不覆盖：墓碑清理只删快照里的旧 key，
// 新代对象永远使用新 key，因此不会出现「刚复活就被旧 purge 删掉」。
func blobGenerationKey(sha string) string {
	return "blobs/" + sha + "/" + ulid.New()
}

// findLiveBlob 读取未进墓碑的 blob 行；不存在或已进墓碑返回 nil。
func (s *Service) findLiveBlob(ctx context.Context, sha string) (*model.Blob, error) {
	var existing model.Blob
	err := s.DB.WithContext(ctx).Where("sha256 = ? AND deleting_at IS NULL", sha).First(&existing).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &existing, nil
}

// blobObjectExists 校验行记录的物理对象是否可读（只取元信息，不下载内容）。
// 对象丢失或后端不可用/配置缺失一律视为不可复用，交由 Put 写新代对象修复；
// 只有调用方上下文取消失败才向上抛出。
func (s *Service) blobObjectExists(ctx context.Context, blob *model.Blob) (bool, error) {
	_, err := storage.HeadRef(ctx, storage.Ref{
		Backend: blob.Backend,
		Bucket:  blob.Bucket,
		Key:     blob.StorageKey,
	})
	if err == nil {
		return true, nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false, err
	}
	return false, nil
}

func (s *Service) touchBlobLastUsed(ctx context.Context, sha string, now time.Time) error {
	return s.DB.WithContext(ctx).Model(&model.Blob{}).
		Where("sha256 = ? AND deleting_at IS NULL", sha).
		Update("last_used_at", now).Error
}

// Open 打开 blob 内容流。
func (s *Service) Open(ctx context.Context, sha string) (*model.Blob, io.ReadCloser, int64, error) {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if len(sha) != 64 || !isHex(sha) {
		return nil, nil, 0, errs.InvalidParam.WithMessage("blob 引用不合法")
	}
	var blob model.Blob
	if err := s.DB.WithContext(ctx).Where("sha256 = ? AND deleting_at IS NULL", sha).First(&blob).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, 0, errs.NotFound
		}
		return nil, nil, 0, err
	}
	rc, size, err := storage.OpenRef(ctx, storage.Ref{Backend: blob.Backend, Bucket: blob.Bucket, Key: blob.StorageKey})
	if err != nil {
		return nil, nil, 0, err
	}
	if size <= 0 {
		size = blob.Size
	}
	return &blob, rc, size, nil
}

// OpenRange 按区间打开 blob（视频拖动/断点续传）；后端不支持区间时返回 ErrRangeUnsupported。
func (s *Service) OpenRange(ctx context.Context, sha string, offset, length int64) (*model.Blob, io.ReadCloser, error) {
	sha = strings.ToLower(strings.TrimSpace(sha))
	if len(sha) != 64 || !isHex(sha) {
		return nil, nil, errs.InvalidParam.WithMessage("blob 引用不合法")
	}
	var blob model.Blob
	if err := s.DB.WithContext(ctx).Where("sha256 = ? AND deleting_at IS NULL", sha).First(&blob).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, errs.NotFound
		}
		return nil, nil, err
	}
	rc, err := storage.OpenRangeRef(ctx, storage.Ref{Backend: blob.Backend, Bucket: blob.Bucket, Key: blob.StorageKey}, offset, length)
	if err != nil {
		return nil, nil, err
	}
	return &blob, rc, nil
}

// bumpProjectRevisionTx 在事务内递增项目 revision 并刷新 updated_at。
//
// blobs 包不 import canvasapi（避免循环依赖），因此直接更新 canvas_projects 表；
// 口径与 canvasapi.bumpRevision 一致：路径/输出/封面任何写变更都递增 revision 并入队投影事件。
func bumpProjectRevisionTx(tx *gorm.DB, projectID string) error {
	return tx.Table("canvas_projects").Where("id = ?", projectID).
		Updates(map[string]any{
			"revision":   gorm.Expr("revision + 1"),
			"updated_at": time.Now(),
		}).Error
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// NormalizeProjectPath 校验并归一项目内工作区路径（相对、禁止 .. 与越界）。
func NormalizeProjectPath(raw string) (string, error) {
	p := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	p = strings.TrimPrefix(p, "/")
	if p == "" || len(p) > MaxPathLen {
		return "", errs.CanvasPathInvalid
	}
	if strings.ContainsRune(p, 0) {
		return "", errs.CanvasPathInvalid
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
		return "", errs.CanvasPathInvalid
	}
	if strings.HasPrefix(clean, "/") {
		return "", errs.CanvasPathInvalid
	}
	return clean, nil
}

func isContentMarkdownPath(lower string) bool {
	if !strings.HasPrefix(lower, "assets/") || !strings.HasSuffix(lower, "/content.md") {
		return false
	}
	rest := strings.TrimSuffix(strings.TrimPrefix(lower, "assets/"), "/content.md")
	return rest != "" && !strings.Contains(rest, "/")
}

// IsReservedDocumentPath 判断路径是否属于只能由专用通道（Y.Doc / 服务端投影器）写入的保留文档路径：
// project.json、.agent/**、.preview/**、画布 JSON（非 assets 等保留目录下的 *.json）、
// 文本节点正文 assets/<nodeId>/content.md。客户端 /paths 写入/删除必须拒绝。
func IsReservedDocumentPath(raw string) bool {
	p, err := NormalizeProjectPath(raw)
	if err != nil {
		return true
	}
	lower := strings.ToLower(p)
	if lower == "project.json" {
		return true
	}
	if strings.HasPrefix(lower, ".agent/") || strings.HasPrefix(lower, ".preview/") {
		return true
	}
	if isContentMarkdownPath(lower) {
		return true
	}
	if strings.HasSuffix(lower, ".json") && !strings.HasPrefix(lower, "assets/") {
		return true
	}
	return false
}

// IsWorkerWritablePath 判断执行节点内部文件通道是否允许写该路径：
// 允许 .agent/** 运行时文件与素材/产物路径（含 assets 下的会话/场景 JSON）；
// 禁止 project.json、画布 JSON、assets/<nodeId>/content.md。
func IsWorkerWritablePath(raw string) bool {
	p, err := NormalizeProjectPath(raw)
	if err != nil {
		return false
	}
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, ".agent/") {
		return true
	}
	if lower == "project.json" || strings.HasPrefix(lower, ".preview/") {
		return false
	}
	if isContentMarkdownPath(lower) {
		return false
	}
	if strings.HasSuffix(lower, ".json") && !strings.HasPrefix(lower, "assets/") {
		return false
	}
	return true
}

// PathView 是路径索引的对外视图。
type PathView struct {
	ProjectID string `json:"projectId"`
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	BlobID    string `json:"blobId"`
	Mime      string `json:"mime,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Version   int64  `json:"version"`
	UpdatedAt string `json:"updatedAt"`
}

// IsInternalPath 判断是否执行节点内部运行时路径：不参与项目 revision/通用投影事件广播。
func IsInternalPath(raw string) bool {
	p, err := NormalizeProjectPath(raw)
	if err != nil {
		return true
	}
	return strings.HasPrefix(strings.ToLower(p), ".agent/") || strings.HasPrefix(strings.ToLower(p), ".preview/")
}

// PathCategoryOf 返回路径事件分类，供前端按主题路由（agent-session/asset/canvas/cover/file）。
func PathCategoryOf(raw string) string {
	p, err := NormalizeProjectPath(raw)
	if err != nil {
		return "file"
	}
	lower := strings.ToLower(p)
	switch {
	case strings.HasPrefix(lower, ".agent/"):
		return "agent-session"
	case strings.HasPrefix(lower, ".preview/"):
		return "internal"
	case lower == "project.json":
		return "project"
	case strings.HasPrefix(lower, "assets/"):
		return "asset"
	case strings.HasSuffix(lower, ".json"):
		return "canvas"
	default:
		return "file"
	}
}

func blobHashOf(blobID string) string {
	if len(blobID) > 32 {
		return blobID[:32]
	}
	return blobID
}

// putPath 是 PutPath / PutPathWithExpectedHash 的统一实现。
// expectedVersion > 0 按版本 CAS；expectedVersion < 0 要求路径不存在（原子创建）；expectedHash 非空按 blob 前 32 位 CAS（worker ifMatch）。
func (s *Service) putPath(ctx context.Context, projectID, rawPath, kind, blobID string, actorID uint64, expectedVersion int64, expectedHash string, mode quotaMode) (*PathView, error) {
	p, err := NormalizeProjectPath(rawPath)
	if err != nil {
		return nil, err
	}
	if kind == "" {
		kind = "file"
	}
	if blobID != "" && (len(blobID) != 64 || !isHex(blobID)) {
		return nil, errs.InvalidParam.WithMessage("引用的 blob 不合法")
	}
	now := time.Now()
	row := model.WorkspacePath{
		ProjectID: projectID, Path: p, Kind: kind, BlobID: blobID,
		Version: 1, UpdatedBy: actorID, UpdatedAt: now,
	}
	internal := IsInternalPath(p)
	quotaExempt := isQuotaExemptPath(p)
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 统一锁序：项目行（FOR KEY SHARE）→ 用户配额 advisory 锁 → blob 行（FOR UPDATE）。
		if err := lockProjectForRefTx(tx, projectID); err != nil {
			return err
		}
		ownerID := uint64(0)
		if !quotaExempt && mode == quotaEnforce {
			if oid, oerr := projectOwnerTx(tx, projectID); oerr != nil {
				return oerr
			} else {
				ownerID = oid
			}
			if ownerID > 0 {
				if err := storageusage.AdvisoryLockTx(tx, ownerID); err != nil {
					return err
				}
			}
		}
		if err := lockBlobForRefTx(tx, blobID); err != nil {
			return err
		}
		if err := linkProjectBlobTx(tx, projectID, blobID); err != nil {
			return err
		}
		// 真实引用建立点刷新最近使用时间（含同内容短路路径）。
		if err := touchBlobLastUsedTx(tx, blobID); err != nil {
			return err
		}
		// 绑定即把待绑定上传转为 live ref（内部/豁免路径同样清除，之后按豁免规则处理）。
		if err := storageusage.ClearUploadPendingTx(tx, projectID, []string{blobID}); err != nil {
			return err
		}
		var existing model.WorkspacePath
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("project_id = ? AND path = ?", projectID, p).First(&existing).Error
		if err == nil {
			if expectedVersion < 0 || (expectedVersion > 0 && existing.Version != expectedVersion) {
				return errs.CanvasRevisionConflict
			}
			if expectedHash != "" && blobHashOf(existing.BlobID) != expectedHash {
				return errs.CanvasRevisionConflict
			}
			// 无变化写短路：同 kind + 同 blob 不递增版本、不触发配额/事件。
			if existing.Kind == kind && existing.BlobID == blobID {
				row.Version = existing.Version
				row.UpdatedAt = existing.UpdatedAt
				return nil
			}
			nextVersion := existing.Version + 1
			if err := tx.Model(&model.WorkspacePath{}).
				Where("project_id = ? AND path = ?", projectID, p).
				Updates(map[string]any{
					"kind": kind, "blob_id": blobID, "version": nextVersion,
					"updated_by": actorID, "updated_at": now,
				}).Error; err != nil {
				return err
			}
			row.Version = nextVersion
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			if expectedVersion > 0 || expectedHash != "" {
				return errs.CanvasRevisionConflict
			}
			var count int64
			if err := tx.Model(&model.WorkspacePath{}).Where("project_id = ?", projectID).Count(&count).Error; err != nil {
				return err
			}
			if count >= MaxProjectPaths {
				return errs.CanvasProjectFileLimit
			}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		} else {
			return err
		}
		// 内部运行时路径（.agent/.preview）只更新路径索引，不递增项目 revision、不发通用投影事件；
		// 但不计用户 billable 不等于无限存储：每个项目内部态占用必须有硬上限。
		if internal {
			if mode != quotaSkip {
				if lerr := storageusage.LockProjectInternalTx(tx, projectID); lerr != nil {
					return lerr
				}
				usedInternal, ierr := storageusage.InternalProjectBytesTx(tx, projectID)
				if ierr != nil {
					return ierr
				}
				if usedInternal > storageusage.MaxProjectInternalBytes {
					return errs.CanvasStorageQuota.WithMessage("项目内部运行态存储超过上限")
				}
			}
			return nil
		}
		// 写后权威配额校验：在持有用户 advisory 锁时重算净额，自动覆盖同路径替换旧 blob 的释放。
		if !quotaExempt && mode == quotaEnforce && ownerID > 0 {
			if qerr := storageusage.EnsureWithinQuotaTx(tx, ownerID); qerr != nil {
				return joinQuotaErr(qerr)
			}
		}
		if err := bumpProjectRevisionTx(tx, projectID); err != nil {
			return err
		}
		if _, err := events.Enqueue(tx, projectID, "", events.EventProjectionChanged, map[string]any{
			"event": "path_updated", "path": p, "category": PathCategoryOf(p),
			"blobId": blobID, "version": row.Version,
		}); err != nil {
			return err
		}
		if !quotaExempt && mode != quotaSkip && ownerID > 0 {
			if err := storageusage.EnqueueUsageChanged(tx, ownerID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var blob model.Blob
	if blobID != "" && s.DB.WithContext(ctx).Select("size", "mime").
		Where("sha256 = ? AND deleting_at IS NULL", blobID).First(&blob).Error == nil {
		// 仅用于返回视图。
	}
	return &PathView{
		ProjectID: projectID, Path: p, Kind: kind, BlobID: blobID,
		Mime: blob.Mime, Size: blob.Size, Version: row.Version,
		UpdatedAt: row.UpdatedAt.UTC().Format(time.RFC3339),
	}, nil
}

// PutPath 写入/更新项目路径索引（服务端命令）。同路径替换内容递增 version，不依赖客户端缓存失效。
//
// expectedVersion > 0 时做乐观并发：与当前 version 不一致返回 CanvasRevisionConflict，
// 供文本类文件复用 v1 的 CAS 语义（画布 JSON/正文已由 Y.Doc 承担，不再走这里）。
func (s *Service) PutPath(ctx context.Context, projectID, rawPath, kind, blobID string, actorID uint64, expectedVersion int64) (*PathView, error) {
	return s.putPath(ctx, projectID, rawPath, kind, blobID, actorID, expectedVersion, "", quotaEnforce)
}

// PutPathWithExpectedHash 按 blob hash 做原子 CAS（worker 会话同步 ifMatch）。
func (s *Service) PutPathWithExpectedHash(ctx context.Context, projectID, rawPath, kind, blobID string, actorID uint64, expectedHash string) (*PathView, error) {
	return s.putPath(ctx, projectID, rawPath, kind, blobID, actorID, 0, strings.TrimSpace(expectedHash), quotaEnforce)
}

// PutPathAllowOverQuota 与 PutPath 同一实现，但跳过写后配额拒绝（仅用于在途任务产物入库）。
func (s *Service) PutPathAllowOverQuota(ctx context.Context, projectID, rawPath, kind, blobID string, actorID uint64, expectedVersion int64) (*PathView, error) {
	return s.putPath(ctx, projectID, rawPath, kind, blobID, actorID, expectedVersion, "", quotaAllowOver)
}

// PutPathAllowOverQuotaWithExpectedHash 是在途任务产物的 CAS 写入（allow-over 配额模式）。
func (s *Service) PutPathAllowOverQuotaWithExpectedHash(ctx context.Context, projectID, rawPath, kind, blobID string, actorID uint64, expectedHash string) (*PathView, error) {
	return s.putPath(ctx, projectID, rawPath, kind, blobID, actorID, 0, strings.TrimSpace(expectedHash), quotaAllowOver)
}

// PutPathSkipQuota 写入服务端投影类路径（project.json / thumbs 封面）：跳过配额与用量事件。
func (s *Service) PutPathSkipQuota(ctx context.Context, projectID, rawPath, kind, blobID string, actorID uint64, expectedVersion int64) (*PathView, error) {
	return s.putPath(ctx, projectID, rawPath, kind, blobID, actorID, expectedVersion, "", quotaSkip)
}

// DeletePath 删除路径索引（幂等）；真正删除时递增 revision 并入队投影事件。
// internalPath 为 true 时（.agent/.preview）只删除索引，不广播通用投影事件。
func (s *Service) DeletePath(ctx context.Context, projectID, rawPath string) error {
	return s.deletePath(ctx, projectID, rawPath, "")
}

// PruneExpiredAgentSessions 清理超过保留期的 .agent/sessions/** 路径索引（内部运行态回收）。
// 只按路径索引删除，不广播投影事件；对应 blob 由 Blob GC 在无引用后回收。
func (s *Service) PruneExpiredAgentSessions(ctx context.Context, before time.Time, limit int) (int, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	var rows []struct {
		ProjectID string `gorm:"column:project_id"`
		Path      string `gorm:"column:path"`
	}
	if err := s.DB.WithContext(ctx).
		Table("workspace_paths").
		Select("project_id, path").
		Where("lower(path) LIKE '.agent/sessions/%' AND updated_at < ?", before).
		Order("updated_at ASC").
		Limit(limit).
		Scan(&rows).Error; err != nil {
		return 0, err
	}
	deleted := 0
	for _, row := range rows {
		if err := s.deletePath(ctx, row.ProjectID, row.Path, ""); err != nil {
			if errors.Is(err, errs.CanvasRevisionConflict) {
				continue
			}
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}

// DeletePathWithExpectedHash 按 blob hash 做原子 CAS 删除（worker 会话删除 ifMatch）。
func (s *Service) DeletePathWithExpectedHash(ctx context.Context, projectID, rawPath, expectedHash string) error {
	return s.deletePath(ctx, projectID, rawPath, strings.TrimSpace(expectedHash))
}

func (s *Service) deletePath(ctx context.Context, projectID, rawPath, expectedHash string) error {
	p, err := NormalizeProjectPath(rawPath)
	if err != nil {
		return err
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if expectedHash != "" {
			var existing model.WorkspacePath
			err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("project_id = ? AND path = ?", projectID, p).First(&existing).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if blobHashOf(existing.BlobID) != expectedHash {
				return errs.CanvasRevisionConflict
			}
		}
		res := tx.Where("project_id = ? AND path = ?", projectID, p).Delete(&model.WorkspacePath{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		if IsInternalPath(p) {
			return nil
		}
		if err := bumpProjectRevisionTx(tx, projectID); err != nil {
			return err
		}
		if _, err := events.Enqueue(tx, projectID, "", events.EventProjectionChanged, map[string]any{
			"event": "path_deleted", "path": p, "category": PathCategoryOf(p),
		}); err != nil {
			return err
		}
		if !isQuotaExemptPath(p) {
			if ownerID, oerr := projectOwnerTx(tx, projectID); oerr == nil && ownerID > 0 {
				return storageusage.EnqueueUsageChanged(tx, ownerID)
			}
		}
		return nil
	})
}

// ListPaths 列出项目路径索引（可按前缀过滤）。
//
// 上限 5000：客户端目录列举需要一次拿到整层，
// 200 会静默截断素材目录。
func (s *Service) ListPaths(ctx context.Context, projectID, prefix string, limit int) ([]PathView, error) {
	if limit <= 0 || limit > 5000 {
		limit = 200
	}
	q := s.DB.WithContext(ctx).Where("project_id = ?", projectID)
	if prefix != "" {
		q = q.Where("path LIKE ?", prefix+"%")
	}
	var rows []model.WorkspacePath
	if err := q.Order("path ASC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]PathView, 0, len(rows))
	for _, r := range rows {
		v := PathView{
			ProjectID: r.ProjectID, Path: r.Path, Kind: r.Kind, BlobID: r.BlobID,
			Version: r.Version, UpdatedAt: r.UpdatedAt.UTC().Format(time.RFC3339),
		}
		if r.BlobID != "" {
			var b model.Blob
			if err := s.DB.WithContext(ctx).Select("size", "mime").
				Where("sha256 = ? AND deleting_at IS NULL", r.BlobID).First(&b).Error; err == nil {
				v.Mime, v.Size = b.Mime, b.Size
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// ListPathsAfter 游标分页列出项目路径索引（path > after，JOIN blob 取 size/mime）。
// 作品打包等需要全量遍历的场景必须用本方法逐页取完，不能用 ListPaths 的固定上限截断。
func (s *Service) ListPathsAfter(ctx context.Context, projectID, after string, limit int) ([]PathView, error) {
	if limit <= 0 || limit > 2000 {
		limit = 1000
	}
	type row struct {
		ProjectID string
		Path      string
		Kind      string
		BlobID    string
		Version   int64
		UpdatedAt time.Time
		Size      int64
		Mime      string
	}
	var rows []row
	q := s.DB.WithContext(ctx).Table("workspace_paths").
		Select("workspace_paths.project_id, workspace_paths.path, workspace_paths.kind, workspace_paths.blob_id, workspace_paths.version, workspace_paths.updated_at, COALESCE(blobs.size, 0) AS size, COALESCE(blobs.mime, '') AS mime").
		Joins("LEFT JOIN blobs ON blobs.sha256 = workspace_paths.blob_id AND blobs.deleting_at IS NULL").
		Where("workspace_paths.project_id = ?", projectID)
	if after != "" {
		q = q.Where("workspace_paths.path > ?", after)
	}
	if err := q.Order("workspace_paths.path ASC").Limit(limit).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]PathView, 0, len(rows))
	for _, r := range rows {
		out = append(out, PathView{
			ProjectID: r.ProjectID, Path: r.Path, Kind: r.Kind, BlobID: r.BlobID,
			Version: r.Version, UpdatedAt: r.UpdatedAt.UTC().Format(time.RFC3339),
			Size: r.Size, Mime: r.Mime,
		})
	}
	return out, nil
}

// BatchPathWrite 是批量写入路径索引的输入项。
type BatchPathWrite struct {
	Path   string
	Kind   string
	BlobID string
}

const maxBatchPathWrites = 5000

// PutPathsBatch 在新项目导入等场景一次性写入多条路径索引：
// 单事务、项目行锁一次、配额 advisory 锁/重算一次、blob 锁与关联各一次、revision 只递增一次。
// 保持与 PutPath 相同的不变式（路径规范化/上限、blob 关联、配额、投影事件），禁止外部循环 PutPath 替代。
func (s *Service) PutPathsBatch(ctx context.Context, projectID string, writes []BatchPathWrite, actorID uint64) error {
	if len(writes) == 0 {
		return nil
	}
	if len(writes) > maxBatchPathWrites {
		return errs.InvalidParam.WithMessage("批量路径写入数量超限")
	}
	type prepared struct {
		path        string
		kind        string
		blobID      string
		internal    bool
		quotaExempt bool
	}
	seen := make(map[string]bool, len(writes))
	rowsPrepared := make([]prepared, 0, len(writes))
	blobSet := make(map[string]struct{})
	hasBillable := false
	hasVisible := false
	hasInternal := false
	for _, w := range writes {
		p, err := NormalizeProjectPath(w.Path)
		if err != nil {
			return errs.InvalidParam.WithMessage("路径不合法")
		}
		if seen[p] {
			return errs.InvalidParam.WithMessage("路径重复")
		}
		seen[p] = true
		kind := w.Kind
		if kind == "" {
			kind = "file"
		}
		blobID := strings.TrimSpace(w.BlobID)
		if blobID != "" && (len(blobID) != 64 || !isHex(blobID)) {
			return errs.InvalidParam.WithMessage("引用的 blob 不合法")
		}
		if blobID != "" {
			blobSet[blobID] = struct{}{}
		}
		internal := IsInternalPath(p)
		if internal {
			hasInternal = true
		}
		quotaExempt := isQuotaExemptPath(p)
		if !internal {
			hasVisible = true
			if !quotaExempt {
				hasBillable = true
			}
		}
		rowsPrepared = append(rowsPrepared, prepared{path: p, kind: kind, blobID: blobID, internal: internal, quotaExempt: quotaExempt})
	}
	blobIDs := make([]string, 0, len(blobSet))
	for id := range blobSet {
		blobIDs = append(blobIDs, id)
	}
	sort.Strings(blobIDs)
	now := time.Now()

	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockProjectForRefTx(tx, projectID); err != nil {
			return err
		}
		ownerID := uint64(0)
		if hasBillable {
			oid, err := projectOwnerTx(tx, projectID)
			if err != nil {
				return err
			}
			ownerID = oid
			if ownerID > 0 {
				if err := storageusage.AdvisoryLockTx(tx, ownerID); err != nil {
					return err
				}
			}
		}
		for _, blobID := range blobIDs {
			if err := lockBlobForRefTx(tx, blobID); err != nil {
				return err
			}
			if err := linkProjectBlobTx(tx, projectID, blobID); err != nil {
				return err
			}
			if err := touchBlobLastUsedTx(tx, blobID); err != nil {
				return err
			}
		}
		var existing int64
		if err := tx.Model(&model.WorkspacePath{}).Where("project_id = ?", projectID).Count(&existing).Error; err != nil {
			return err
		}
		if existing+int64(len(rowsPrepared)) > MaxProjectPaths {
			return errs.CanvasProjectFileLimit
		}
		rows := make([]model.WorkspacePath, 0, len(rowsPrepared))
		for _, p := range rowsPrepared {
			rows = append(rows, model.WorkspacePath{
				ProjectID: projectID, Path: p.path, Kind: p.kind, BlobID: p.blobID,
				Version: 1, UpdatedBy: actorID, UpdatedAt: now,
			})
		}
		if err := tx.CreateInBatches(&rows, 200).Error; err != nil {
			return err
		}
		if err := storageusage.ClearUploadPendingTx(tx, projectID, blobIDs); err != nil {
			return err
		}
		if hasInternal {
			if err := storageusage.LockProjectInternalTx(tx, projectID); err != nil {
				return err
			}
			usedInternal, ierr := storageusage.InternalProjectBytesTx(tx, projectID)
			if ierr != nil {
				return ierr
			}
			if usedInternal > storageusage.MaxProjectInternalBytes {
				return errs.CanvasStorageQuota.WithMessage("项目内部运行态存储超过上限")
			}
		}
		if hasBillable && ownerID > 0 {
			if qerr := storageusage.EnsureWithinQuotaTx(tx, ownerID); qerr != nil {
				return joinQuotaErr(qerr)
			}
		}
		if hasVisible {
			if err := bumpProjectRevisionTx(tx, projectID); err != nil {
				return err
			}
			for _, p := range rowsPrepared {
				if p.internal {
					continue
				}
				if _, err := events.Enqueue(tx, projectID, "", events.EventProjectionChanged, map[string]any{
					"event": "path_updated", "path": p.path, "category": PathCategoryOf(p.path),
					"blobId": p.blobID, "version": 1,
				}); err != nil {
					return err
				}
			}
		}
		if hasBillable && ownerID > 0 {
			if err := storageusage.EnqueueUsageChanged(tx, ownerID); err != nil {
				return err
			}
		}
		return nil
	})
}

// OutputView 是节点输出投影视图。
type OutputView struct {
	ProjectID    string `json:"projectId"`
	NodeID       string `json:"nodeId"`
	Port         string `json:"port"`
	BlobID       string `json:"blobId"`
	Path         string `json:"path,omitempty"`
	Mime         string `json:"mime,omitempty"`
	SourceTaskID string `json:"sourceTaskId,omitempty"`
	Version      int64  `json:"version"`
	AppliedAt    string `json:"appliedAt"`
}

// UpsertOutput 由服务端投影器写入节点输出（客户端只读）。
func (s *Service) UpsertOutput(ctx context.Context, projectID, nodeID, port, path, blobID, mime, sourceTaskID string) (*OutputView, error) {
	return s.upsertOutput(ctx, projectID, nodeID, port, path, blobID, mime, sourceTaskID, quotaEnforce)
}

// UpsertOutputAllowOverQuota 是在途任务产物写入（allow-over 配额模式）。
func (s *Service) UpsertOutputAllowOverQuota(ctx context.Context, projectID, nodeID, port, path, blobID, mime, sourceTaskID string) (*OutputView, error) {
	return s.upsertOutput(ctx, projectID, nodeID, port, path, blobID, mime, sourceTaskID, quotaAllowOver)
}

func (s *Service) upsertOutput(ctx context.Context, projectID, nodeID, port, path, blobID, mime, sourceTaskID string, mode quotaMode) (*OutputView, error) {
	if strings.TrimSpace(nodeID) == "" || strings.TrimSpace(port) == "" || len(blobID) != 64 || !isHex(blobID) {
		return nil, errs.InvalidParam.WithMessage("输出投影参数不合法")
	}
	now := time.Now()
	var version int64 = 1
	billable := isBillableProjectPath(path)
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 统一锁序：项目行 → 用户配额 advisory 锁 → blob 行。
		if err := lockProjectForRefTx(tx, projectID); err != nil {
			return err
		}
		ownerID := uint64(0)
		if billable && mode == quotaEnforce {
			oid, oerr := projectOwnerTx(tx, projectID)
			if oerr != nil {
				return oerr
			}
			ownerID = oid
			if ownerID > 0 {
				if err := storageusage.AdvisoryLockTx(tx, ownerID); err != nil {
					return err
				}
			}
		}
		if err := lockBlobForRefTx(tx, blobID); err != nil {
			return err
		}
		if err := linkProjectBlobTx(tx, projectID, blobID); err != nil {
			return err
		}
		if err := touchBlobLastUsedTx(tx, blobID); err != nil {
			return err
		}
		var existing model.ProjectOutput
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("project_id = ? AND node_id = ? AND port = ?", projectID, nodeID, port).First(&existing).Error
		if err == nil {
			version = existing.Version + 1
			if err := tx.Model(&model.ProjectOutput{}).
				Where("project_id = ? AND node_id = ? AND port = ?", projectID, nodeID, port).
				Updates(map[string]any{
					"blob_id": blobID, "path": path, "mime": mime, "source_task_id": sourceTaskID,
					"version": version, "applied_at": now, "archived_at": nil,
				}).Error; err != nil {
				return err
			}
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			if err := tx.Create(&model.ProjectOutput{
				ProjectID: projectID, NodeID: nodeID, Port: port, BlobID: blobID,
				Mime: mime, SourceTaskID: sourceTaskID, Version: 1, AppliedAt: now, Path: path,
			}).Error; err != nil {
				return err
			}
		} else {
			return err
		}
		view := OutputView{
			ProjectID: projectID, NodeID: nodeID, Port: port, BlobID: blobID, Path: path,
			Mime: mime, SourceTaskID: sourceTaskID, Version: version,
			AppliedAt: now.UTC().Format(time.RFC3339),
		}
		if billable && mode == quotaEnforce && ownerID > 0 {
			if qerr := storageusage.EnsureWithinQuotaTx(tx, ownerID); qerr != nil {
				return joinQuotaErr(qerr)
			}
		}
		if err := bumpProjectRevisionTx(tx, projectID); err != nil {
			return err
		}
		if _, err := events.Enqueue(tx, projectID, sourceTaskID, events.EventProjectionChanged, map[string]any{
			"event": "output_updated", "output": view,
		}); err != nil {
			return err
		}
		if billable && mode != quotaSkip && ownerID > 0 {
			if err := storageusage.EnqueueUsageChanged(tx, ownerID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &OutputView{
		ProjectID: projectID, NodeID: nodeID, Port: port, BlobID: blobID, Path: path,
		Mime: mime, SourceTaskID: sourceTaskID, Version: version,
		AppliedAt: now.UTC().Format(time.RFC3339),
	}, nil
}

// ListOutputs 列出项目全部节点输出投影。
func (s *Service) ListOutputs(ctx context.Context, projectID string) ([]OutputView, error) {
	var rows []model.ProjectOutput
	if err := s.DB.WithContext(ctx).Where("project_id = ? AND archived_at IS NULL", projectID).
		Order("node_id ASC, port ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]OutputView, 0, len(rows))
	for _, r := range rows {
		out = append(out, OutputView{
			ProjectID: r.ProjectID, NodeID: r.NodeID, Port: r.Port, BlobID: r.BlobID, Path: r.Path,
			Mime: r.Mime, SourceTaskID: r.SourceTaskID, Version: r.Version,
			AppliedAt: r.AppliedAt.UTC().Format(time.RFC3339),
		})
	}
	return out, nil
}

// NewObjectID 生成对象标识（供导出/预览等需要独立命名的场景使用）。
func NewObjectID() string { return ulid.New() }
