package canvasapi

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdmime "mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	defaultapp "lingdong-api/apps/default"
	dm "lingdong-api/apps/default/model"
	worksvc "lingdong-api/apps/default/service"
	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/db"
	"lingdong-api/internal/gateway"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/uploadcfg"
	appsvc "lingdong-api/internal/service/app"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/storageusage"
)

const (
	workImportProjectMetaMax = 4 << 20
	workImportProjectNameMax = 120
	workImportRateName       = "works_import"
	workImportWorkers        = 4
	workImportBatchPathsMax  = 5000
)

// importWorkToCloud POST /api/canvas/works/:workId/import
//
// 把已通过审核的作品项目包导入为当前用户的云端画布项目。
// 去重唯一键为 (app_id, user_id, work_id)；并发导入同一作品由进程无关的
// PostgreSQL advisory lock（try-lock + 重试）串行化；请求中止即取消并清理半成品项目。
// 传入 Accept: text/event-stream 时以同请求 SSE 推送进度；否则保持旧 JSON 响应。
func importWorkToCloud(c *gin.Context) {
	uid := c.GetUint64("user_id")
	workID := strings.TrimSpace(c.Param("workId"))
	if uid == 0 || workID == "" || len(workID) > 26 {
		response.FailDef(c, errs.WorkNotFound)
		return
	}
	var sse *worksSSE
	if wantsWorksSSE(c) {
		sse = startWorksSSE(c)
		sse.progress("preparing", 0, 0, 0, 0, 0)
		defer sse.close()
	}
	projectID, err := importWorkPackageWithProgress(c.Request.Context(), uid, workID, sse)
	if err != nil {
		if c.Request.Context().Err() != nil {
			// 客户端断流/取消：流程已在检查点清理，无需再写响应。
			return
		}
		if sse != nil {
			sse.fail(workImportErrorDef(err))
			return
		}
		failWorkImport(c, err)
		return
	}
	if sse != nil {
		sse.done(map[string]any{"projectId": projectID})
		return
	}
	response.OK(c, gin.H{"projectId": projectID})
}

type workProjectMeta struct {
	Name          string         `json:"name"`
	Mode          string         `json:"mode"`
	SchemaVersion int            `json:"schema_version"`
	Settings      map[string]any `json:"settings"`
	AspectRatio   string         `json:"aspect_ratio"`
	StyleName     string         `json:"style_name"`
}

type workImportEntry struct {
	file *zip.File
	path string
	size int64
}

type workImportPlan struct {
	meta       workProjectMeta
	entries    []workImportEntry
	totalBytes int64
	layout     string
}

type workImportProgress struct {
	mu      sync.Mutex
	sse     *worksSSE
	lastAt  time.Time
	lastPct int
	lastPh  string
}

func (p *workImportProgress) emit(phase string, percent int, bytesDone, total int64, filesDone, totalFiles int) {
	if p == nil || p.sse == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	if percent < p.lastPct {
		percent = p.lastPct
	}
	now := time.Now()
	if phase == p.lastPh && percent < 100 && now.Sub(p.lastAt) < 150*time.Millisecond {
		return
	}
	p.lastAt = now
	p.lastPct = percent
	p.lastPh = phase
	// 锁内发送，保证并发 worker 的 SSE 帧顺序与 percent 单调一致。
	p.sse.progress(phase, percent, bytesDone, total, filesDone, totalFiles)
}

// importWorkPackage 兼容测试/同步调用入口。
func importWorkPackage(ctx context.Context, uid uint64, workID string) (string, error) {
	return importWorkPackageWithProgress(ctx, uid, workID, nil)
}

// importWorkPackageWithProgress 是云端导入的唯一实现：校验作品 → 下载并校验包 → 建项目 → 并发写 blob → 批量写路径 → 记录幂等映射。
func importWorkPackageWithProgress(ctx context.Context, uid uint64, workID string, sse *worksSSE) (string, error) {
	progress := &workImportProgress{sse: sse}
	progress.emit("preparing", 1, 0, 0, 0, 0)
	app, err := appsvc.AppBySlug(ctx, defaultapp.New().Slug())
	if err != nil {
		return "", err
	}
	// 只允许导入审核通过且项目包资产存在的作品；否则统一 work_not_found。
	work, asset, err := worksvc.DownloadProject(ctx, db.DB, app.ID, workID, false)
	if err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	unlock, err := lockWorkImport(ctx, uid, workID)
	if err != nil {
		return "", err
	}
	defer unlock()

	// 已成功导入过且项目仍存在：直接返回既有项目（先于下载与解压）。
	// 旧桌面包导入产生的坏项目（工作区路径带 canvas/ 前缀）删除映射后重新导入为新项目。
	existing, repairedOld, err := existingWorkImportProject(ctx, app.ID, uid, workID)
	if err != nil {
		return "", err
	}
	if existing != "" {
		// 旧版导入只写了工作区画布 JSON、未写协作文档：重新拉取时补写初始画布文档。
		if err := ensureImportedCanvasDoc(ctx, existing, uid); err != nil {
			return "", err
		}
		progress.emit("importing", 100, 0, 0, 0, 0)
		return existing, nil
	}

	progress.emit("verifying", 5, 0, 0, 0, 0)

	zr, cleanup, err := openWorkPackage(ctx, asset)
	if err != nil {
		return "", err
	}
	defer cleanup()

	plan, err := inspectWorkPackage(zr)
	if err != nil {
		return "", err
	}
	// 画布 JSON 与节点正文不写入工作区，而是编码为项目初始 Y.Doc 快照（云画布真相唯一）。
	canvasImport, err := prepareImportedCanvasDocs(plan.entries)
	if err != nil {
		return "", err
	}
	// 解析出实际待写入字节后再预检，避免传 0 跳过本次体积比较、写完整包才发现超限。
	if err := storageusage.PreflightProjectUpload(ctx, uid, canvasImport.totalBytes); err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	settings := plan.meta.Settings
	if settings == nil {
		settings = map[string]any{}
	}
	if _, ok := settings["aspectRatio"]; !ok && plan.meta.AspectRatio != "" {
		settings["aspectRatio"] = plan.meta.AspectRatio
	}
	if _, ok := settings["styleName"]; !ok && plan.meta.StyleName != "" {
		settings["styleName"] = plan.meta.StyleName
	}
	projectName := importProjectName(plan.meta.Name, work.ProjectName, work.Title)
	project, err := insertProjectWithOwner(uid, app.ID, projectName, settings)
	if err != nil {
		return "", err
	}

	committed := false
	defer func() {
		if committed {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, cleanupErr := removeProjectCascade(cleanupCtx, project.ID); cleanupErr != nil {
			logger.L().Warn("作品导入失败后清理项目失败",
				zap.String("project_id", project.ID),
				zap.String("work_id", workID),
				zap.Error(cleanupErr))
		}
	}()

	svc := blobService()
	entries := canvasImport.remaining
	totalFiles := len(entries)
	totalBytes := canvasImport.totalBytes
	progress.emit("importing", 10, 0, totalBytes, 0, totalFiles)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu        sync.Mutex
		writes    []blobs.BatchPathWrite
		firstErr  error
		processed atomic.Int64
		bytesDone atomic.Int64
	)
	setErr := func(err error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		mu.Unlock()
		cancel()
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	workerCount := workImportWorkers
	if totalFiles < workerCount {
		workerCount = totalFiles
	}
	if workerCount < 1 {
		workerCount = 1
	}
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				if runCtx.Err() != nil {
					return
				}
				entry := entries[index]
				blobID := ""
				var lastReported int64
				if entry.size > 0 {
					rc, openErr := entry.file.Open()
					if openErr != nil {
						setErr(workImportInvalid("项目包条目读取失败"))
						return
					}
					blob, putErr := svc.PutWithProgress(runCtx, uid, rc, entry.size, workImportMime(entry.path), "works_import", func(done, _ int64) {
						if done <= lastReported {
							return
						}
						delta := done - lastReported
						lastReported = done
						uploaded := bytesDone.Add(delta)
						percent := 10
						if totalBytes > 0 {
							percent = 10 + int(uploaded*80/maxInt64(totalBytes, 1))
							if percent > 90 {
								percent = 90
							}
						}
						progress.emit("importing", percent, uploaded, totalBytes, int(processed.Load()), totalFiles)
					})
					_ = rc.Close()
					if putErr != nil {
						setErr(putErr)
						return
					}
					blobID = blob.Sha256
					// 立即登记项目归属：导入中途失败时 removeProjectCascade 才能收集这些 blob 并回收。
					if linkErr := svc.LinkProjectBlob(runCtx, project.ID, blobID); linkErr != nil {
						setErr(linkErr)
						return
					}
				}
				if entry.size > lastReported {
					bytesDone.Add(entry.size - lastReported)
				}
				mu.Lock()
				writes = append(writes, blobs.BatchPathWrite{Path: entry.path, Kind: "file", BlobID: blobID})
				mu.Unlock()
				filesDone := int(processed.Add(1))
				done := bytesDone.Load()
				if done > totalBytes {
					done = totalBytes
				}
				percent := 10
				if totalBytes > 0 {
					percent = 10 + int(done*80/maxInt64(totalBytes, 1))
					if percent > 90 {
						percent = 90
					}
				}
				progress.emit("importing", percent, done, totalBytes, filesDone, totalFiles)
			}
		}()
	}
dispatch:
	for index := range entries {
		if runCtx.Err() != nil {
			break
		}
		select {
		case jobs <- index:
		case <-runCtx.Done():
			break dispatch
		}
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return "", firstErr
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	progress.emit("importing", 92, totalBytes, totalBytes, totalFiles, totalFiles)
	// blobs 批量写入单事务上限 5000；合法项目允许最多 worksvc.MaxProjectFiles 个文件，按批提交。
	// 任一批失败由 committed 清理整个半成品项目，不会留下部分路径。
	for start := 0; start < len(writes); start += workImportBatchPathsMax {
		end := start + workImportBatchPathsMax
		if end > len(writes) {
			end = len(writes)
		}
		if err := svc.PutPathsBatch(ctx, project.ID, writes[start:end], uid); err != nil {
			return "", err
		}
	}
	if err := seedImportedCanvasDoc(project.ID, canvasImport.docState); err != nil {
		return "", err
	}
	if err := recordWorkImport(ctx, app.ID, uid, workID, project.ID, !repairedOld); err != nil {
		return "", err
	}
	committed = true
	progress.emit("importing", 100, totalBytes, totalBytes, totalFiles, totalFiles)
	return project.ID, nil
}

// openWorkPackage 把作品项目包从对象存储写入临时文件后以 zip 只读打开；返回清理函数。
func openWorkPackage(ctx context.Context, asset *dm.WorkAsset) (*zip.ReadCloser, func(), error) {
	if asset == nil || asset.SizeBytes <= 0 || asset.SizeBytes > worksvc.MaxProjectBytes {
		return nil, nil, workImportInvalid("项目包大小不合法")
	}
	ref := storage.Ref{Backend: asset.StorageBackend, Bucket: asset.StorageBucket, Key: asset.StorageKey}
	rc, _, err := storage.OpenRef(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	defer rc.Close()

	tmp, err := os.CreateTemp("", "ld-work-import-*.zip")
	if err != nil {
		return nil, nil, errs.Internal
	}
	tmpName := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	written, copyErr := io.Copy(tmp, io.LimitReader(rc, worksvc.MaxProjectBytes+1))
	if copyErr != nil {
		cleanupTmp()
		return nil, nil, copyErr
	}
	if written <= 0 || written > worksvc.MaxProjectBytes {
		cleanupTmp()
		return nil, nil, workImportInvalid("项目包超过大小上限")
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return nil, nil, err
	}
	zr, err := zip.OpenReader(tmpName)
	if err != nil {
		_ = os.Remove(tmpName)
		return nil, nil, workImportInvalid("项目包不是合法 ZIP")
	}
	cleanup := func() {
		_ = zr.Close()
		_ = os.Remove(tmpName)
	}
	return zr, cleanup, nil
}

// inspectWorkPackage 一次校验条目数、解压总量、路径安全、布局（v2 / 旧平铺 / 旧桌面 canvas 前缀）与 project.json。
func inspectWorkPackage(zr *zip.ReadCloser) (*workImportPlan, error) {
	byName := make(map[string]*zip.File)
	names := make([]string, 0, len(zr.File))
	seen := make(map[string]struct{})
	var totalBytes int64
	entries := 0
	for _, file := range zr.File {
		rawName := strings.ReplaceAll(file.Name, "\\", "/")
		if file.FileInfo().IsDir() || strings.HasSuffix(rawName, "/") {
			continue
		}
		if !file.Mode().IsRegular() {
			return nil, workImportInvalid("项目包包含不支持的条目类型")
		}
		entries++
		if entries > worksvc.MaxProjectFiles {
			return nil, workImportInvalid(fmt.Sprintf("项目包文件数超过上限（%d）", worksvc.MaxProjectFiles))
		}
		if file.UncompressedSize64 > uint64(worksvc.MaxProjectBytes) {
			return nil, workImportInvalid("项目包解压后超过大小上限")
		}
		totalBytes += int64(file.UncompressedSize64)
		if totalBytes > worksvc.MaxProjectBytes {
			return nil, workImportInvalid("项目包解压后超过大小上限")
		}
		clean, err := normalizeRel(rawName)
		if err != nil || clean == "" || len(clean) > blobs.MaxPathLen {
			return nil, workImportInvalid("项目包包含不安全路径")
		}
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			return nil, workImportInvalid("项目包包含重复路径")
		}
		seen[key] = struct{}{}
		byName[clean] = file
		names = append(names, clean)
	}

	plan := &workImportPlan{layout: workPackageLayout(names)}
	switch plan.layout {
	case "v2":
		manifestFile := byName[workPackageManifestName]
		if manifestFile == nil {
			return nil, workImportInvalid("项目包缺少清单")
		}
		manifestRaw, err := readZipEntry(manifestFile, workImportProjectMetaMax)
		if err != nil {
			return nil, err
		}
		manifest, err := parseWorkPackageManifestBytes(manifestRaw)
		if err != nil {
			return nil, err
		}
		projectFile := byName[workPackageProjectName]
		if projectFile == nil {
			return nil, workImportInvalid("项目包缺少 project.json")
		}
		projectRaw, err := readZipEntry(projectFile, workImportProjectMetaMax)
		if err != nil {
			return nil, err
		}
		meta, err := parseWorkProjectMeta(projectRaw)
		if err != nil {
			return nil, err
		}
		plan.meta = meta
		used := make(map[string]bool, len(manifest.Files))
		var canvasBytes int64
		for _, item := range manifest.Files {
			file := byName[item.Path]
			workspaceRel, ok := workspacePathFromWorkPackage(item.Path)
			if file == nil || !ok || int64(file.UncompressedSize64) != item.Size {
				return nil, workImportInvalid("项目包内容与清单不一致")
			}
			used[item.Path] = true
			plan.entries = append(plan.entries, workImportEntry{file: file, path: workspaceRel, size: item.Size})
			canvasBytes += item.Size
		}
		for _, name := range names {
			if name == workPackageManifestName || name == workPackageProjectName || used[name] {
				continue
			}
			return nil, workImportInvalid("项目包包含清单外条目")
		}
		plan.totalBytes = canvasBytes
		return plan, nil
	case "flat", "prefixed":
		projectFile := byName[workPackageProjectName]
		if projectFile == nil {
			return nil, workImportInvalid("项目包缺少 project.json")
		}
		projectRaw, err := readZipEntry(projectFile, workImportProjectMetaMax)
		if err != nil {
			return nil, err
		}
		meta, err := parseWorkProjectMeta(projectRaw)
		if err != nil {
			return nil, err
		}
		plan.meta = meta
		workspaceSeen := make(map[string]struct{})
		for _, name := range names {
			if name == workPackageProjectName || name == workPackageManifestName {
				continue
			}
			parts := strings.Split(name, "/")
			if plan.layout == "prefixed" {
				if !strings.HasPrefix(name, workPackageCanvasPrefix) {
					if isProjectRootArtifactName(parts[0]) {
						continue
					}
					return nil, workImportInvalid("旧项目包包含未知根条目")
				}
				rel := strings.TrimPrefix(name, workPackageCanvasPrefix)
				if rel == "" || isExcludedWorkspaceRelPath(rel) {
					continue
				}
				clean, err := normalizeRel(rel)
				if err != nil || clean == "" || len(clean) > blobs.MaxPathLen {
					return nil, workImportInvalid("项目包包含不安全路径")
				}
				key := strings.ToLower(clean)
				if _, dup := workspaceSeen[key]; dup {
					return nil, workImportInvalid("项目包包含重复路径")
				}
				workspaceSeen[key] = struct{}{}
				file := byName[name]
				plan.entries = append(plan.entries, workImportEntry{file: file, path: clean, size: int64(file.UncompressedSize64)})
				plan.totalBytes += int64(file.UncompressedSize64)
				continue
			}
			// flat：旧服务端平铺候选；忽略项目根运行期垃圾目录，保留用户自建 canvas/ 等目录。
			if isProjectRootArtifactName(parts[0]) {
				continue
			}
			if isExcludedWorkspaceRelPath(name) {
				continue
			}
			clean, err := normalizeRel(name)
			if err != nil || clean == "" || len(clean) > blobs.MaxPathLen {
				return nil, workImportInvalid("项目包包含不安全路径")
			}
			key := strings.ToLower(clean)
			if _, dup := workspaceSeen[key]; dup {
				return nil, workImportInvalid("项目包包含重复路径")
			}
			workspaceSeen[key] = struct{}{}
			file := byName[name]
			plan.entries = append(plan.entries, workImportEntry{file: file, path: clean, size: int64(file.UncompressedSize64)})
			plan.totalBytes += int64(file.UncompressedSize64)
		}
		return plan, nil
	default:
		return nil, workImportInvalid("项目包布局无法识别")
	}
}

// parseWorkProjectMeta 解析导入包的 project.json（画布模式 + 设置随项目保留）。
func parseWorkProjectMeta(raw []byte) (workProjectMeta, error) {
	var meta workProjectMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return meta, workImportInvalid("project.json 不是合法 JSON")
	}
	if meta.Mode != "canvas" {
		return meta, workImportInvalid("只有画布项目可以导入")
	}
	if meta.Settings == nil {
		meta.Settings = map[string]any{}
	}
	return meta, nil
}

func readZipEntry(file *zip.File, limit int64) ([]byte, error) {
	rc, err := file.Open()
	if err != nil {
		return nil, workImportInvalid("项目包条目读取失败")
	}
	defer rc.Close()
	raw, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, workImportInvalid("项目包条目损坏")
	}
	if int64(len(raw)) > limit {
		return nil, workImportInvalid("project.json 超过大小上限")
	}
	return raw, nil
}

func importProjectName(names ...string) string {
	for _, value := range names {
		name := strings.TrimSpace(strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, value))
		if name == "" {
			continue
		}
		runes := []rune(name)
		if len(runes) > workImportProjectNameMax {
			name = string(runes[:workImportProjectNameMax])
		}
		return name
	}
	return "未命名画布"
}

func workImportInvalid(message string) error {
	return errs.InvalidParam.WithMessage("作品项目包无效：" + message)
}

var workImportMimeOverrides = map[string]string{
	"glb":  "model/gltf-binary",
	"gltf": "model/gltf+json",
	"ktx2": "image/ktx2",
	"hdr":  "image/vnd.radiance",
	"exr":  "image/x-exr",
}

func workImportMime(path string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	if ext == "" {
		return "application/octet-stream"
	}
	if mimeType, ok := workImportMimeOverrides[ext]; ok {
		return mimeType
	}
	if mimeType := uploadcfg.Current().MimeFor(ext); mimeType != "" {
		return mimeType
	}
	if mimeType := stdmime.TypeByExtension("." + ext); mimeType != "" {
		return mimeType
	}
	return "application/octet-stream"
}

// lockWorkImport 用会话级 try-advisory-lock 串行化同一用户同一作品的导入；
// 锁被占用时短暂退避（不长时间占用独占连接），拿不到返回可重试冲突。
func lockWorkImport(ctx context.Context, uid uint64, workID string) (func(), error) {
	sqlDB, err := db.DB.DB()
	if err != nil {
		return nil, err
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("canvas-work-import:%d:%s", uid, workID)
	acquired := false
	for attempt := 0; attempt < 20; attempt += 1 {
		if ctx.Err() != nil {
			_ = conn.Close()
			return nil, ctx.Err()
		}
		var ok bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&ok); err != nil {
			_ = conn.Close()
			return nil, err
		}
		if ok {
			acquired = true
			break
		}
		select {
		case <-ctx.Done():
			_ = conn.Close()
			return nil, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	if !acquired {
		_ = conn.Close()
		return nil, errs.CanvasProjectConflict.WithMessage("作品正在导入中，请稍后重试")
	}
	return func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key)
		_ = conn.Close()
	}, nil
}

// existingWorkImportProject 返回已有映射项目；命中旧桌面包产生的坏项目
// （工作区路径均带 canvas/ 前缀且根无画布 JSON）时删除映射并返回 repairedOld=true 走重导入。
func existingWorkImportProject(ctx context.Context, appID, uid uint64, workID string) (string, bool, error) {
	var row model.CanvasWorkImport
	err := db.DB.WithContext(ctx).
		Where("app_id = ? AND user_id = ? AND work_id = ?", appID, uid, workID).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var count int64
	if err := db.DB.WithContext(ctx).Model(&projectRow{}).Where("id = ?", row.ProjectID).Count(&count).Error; err != nil {
		return "", false, err
	}
	if count == 0 {
		// 映射指向已被并发删除的项目：清掉陈旧映射后重新导入。
		if err := db.DB.WithContext(ctx).
			Where("app_id = ? AND user_id = ? AND work_id = ?", appID, uid, workID).
			Delete(&model.CanvasWorkImport{}).Error; err != nil {
			return "", false, err
		}
		return "", false, nil
	}
	var prefixed int64
	if err := db.DB.WithContext(ctx).Model(&model.WorkspacePath{}).
		Where("project_id = ? AND path LIKE ?", row.ProjectID, workPackageCanvasPrefix+"%").
		Count(&prefixed).Error; err != nil {
		return "", false, err
	}
	if prefixed > 0 {
		var rootCanvas int64
		if err := db.DB.WithContext(ctx).Model(&model.WorkspacePath{}).
			Where("project_id = ? AND path LIKE ? AND path NOT LIKE ? AND path <> ?", row.ProjectID, "%.json", "%/%", workPackageProjectName).
			Count(&rootCanvas).Error; err != nil {
			return "", false, err
		}
		if rootCanvas == 0 {
			if err := db.DB.WithContext(ctx).
				Where("app_id = ? AND user_id = ? AND work_id = ?", appID, uid, workID).
				Delete(&model.CanvasWorkImport{}).Error; err != nil {
				return "", false, err
			}
			return "", true, nil
		}
	}
	return row.ProjectID, false, nil
}

func recordWorkImport(ctx context.Context, appID, uid uint64, workID, projectID string, incrementCount bool) error {
	return db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&model.CanvasWorkImport{
			AppID: appID, UserID: uid, WorkID: workID, ProjectID: projectID, CreatedAt: time.Now(),
		}).Error; err != nil {
			return err
		}
		if !incrementCount {
			return nil
		}
		return worksvc.IncrementCloneCountTx(tx, appID, workID)
	})
}

func workImportErrorDef(err error) errs.Def {
	if errors.Is(err, storageusage.ErrStorageDisabled) {
		return errs.StorageDisabled
	}
	if errors.Is(err, storageusage.ErrQuotaExceeded) {
		return errs.CanvasStorageQuota
	}
	if errors.Is(err, storage.ErrNotConfigured) {
		return errs.StorageNotConfigured
	}
	if errors.Is(err, storage.ErrObjectNotFound) {
		return errs.WorkNotFound
	}
	var def errs.Def
	if errors.As(err, &def) {
		return def
	}
	if mapped := worksvc.WorkErrDef(err); mapped != errs.Internal {
		return mapped
	}
	return errs.Internal
}

// failWorkImport 是导入端点的唯一错误映射：作品/存储域错误映射到统一信封，未映射错误留日志再 500。
func failWorkImport(c *gin.Context, err error) {
	if errors.Is(err, context.Canceled) {
		c.Abort()
		return
	}
	if errors.Is(err, storageusage.ErrStorageDisabled) || errors.Is(err, storageusage.ErrQuotaExceeded) {
		failErr(c, err)
		return
	}
	if errors.Is(err, storage.ErrNotConfigured) {
		response.FailDef(c, errs.StorageNotConfigured)
		return
	}
	if errors.Is(err, storage.ErrObjectNotFound) {
		response.FailDef(c, errs.WorkNotFound)
		return
	}
	if mapped := worksvc.WorkErrDef(err); mapped != errs.Internal {
		response.FailDef(c, mapped)
		return
	}
	var def errs.Def
	if errors.As(err, &def) {
		response.FailDef(c, def)
		return
	}
	logger.WithRequestID(gateway.RequestIDOf(c)).Error("作品导入云端失败",
		zap.String("path", c.Request.URL.Path),
		zap.Error(err))
	response.FailDef(c, errs.Internal)
}
