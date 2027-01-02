package canvasapi

import (
	"archive/zip"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	defaultapp "lingdong-api/apps/default"
	dm "lingdong-api/apps/default/model"
	worksvc "lingdong-api/apps/default/service"
	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/db"
	"lingdong-api/internal/gateway"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	appsvc "lingdong-api/internal/service/app"
)

// 本文件实现「从画布工作区发布作品」：分页读取工作区路径 → 打成 canonical v2 包
// （project.json + canvas/** + works-package.json）→ 建草稿 → 写入三件资产。
// 进度通过同请求 SSE 输出；非 SSE 客户端保持旧 JSON 响应。

// packageWorkInput 是请求体（与 works 草稿字段同名，线格式 snake_case）。
type packageWorkInput struct {
	Title          string `json:"title"`
	Description    string `json:"description"`
	CategoryID     string `json:"category_id"`
	LicenseVersion string `json:"license_version"`
	Agreed         bool   `json:"agreed"`
	// 封面与演示视频在工作区内的相对路径。
	CoverPath string `json:"cover_path"`
	VideoPath string `json:"video_path"`
}

// packagedZip 是打完的包；调用方负责在用完后调 cleanup。
type packagedZip struct {
	path          string
	sizeBytes     int64
	sha256        string
	projectName   string
	schemaVersion int
	fileCount     int
}

func (z *packagedZip) cleanup() {
	if z != nil && z.path != "" {
		_ = os.Remove(z.path)
	}
}

func workPackageErrorDef(err error) errs.Def {
	var def errs.Def
	if errors.As(err, &def) {
		return def
	}
	if mapped := worksvc.WorkErrDef(err); mapped != errs.Internal {
		return mapped
	}
	return errs.Internal
}

// packageWorkFromWorkspace POST /api/canvas/projects/:pid/works/package
func packageWorkFromWorkspace(c *gin.Context) {
	ctx := c.Request.Context()
	uid := c.GetUint64("user_id")
	p, err := loadProject(uid, c.Param("pid"), acl.CapEdit)
	if err != nil {
		failErr(c, err)
		return
	}
	var in packageWorkInput
	if !jsonBody(c, &in) {
		return
	}
	app, err := appsvc.AppBySlug(ctx, defaultapp.New().Slug())
	if err != nil {
		response.FailDef(c, errs.AppNotFound)
		return
	}
	ownerID, err := acl.OwnerUserID(db.DB, p.ID)
	if err != nil {
		failErr(c, err)
		return
	}

	var sse *worksSSE
	if wantsWorksSSE(c) {
		sse = startWorksSSE(c)
		sse.progress("preparing", 0, 0, 0, 0, 0)
		defer sse.close()
	}
	fail := func(err error) {
		if errors.Is(err, context.Canceled) {
			// 客户端断开/取消不是失败：不发送错误帧、不落 ERROR 日志。
			return
		}
		if sse != nil {
			def := workPackageErrorDef(err)
			if def == errs.Internal {
				logger.WithRequestID(gateway.RequestIDOf(c)).Error("作品打包失败", zap.String("path", c.Request.URL.Path), zap.Error(err))
			}
			sse.fail(def)
			return
		}
		failPackage(c, err)
	}
	emit := func(phase string, percent int, bytesDone, bytesTotal int64, filesDone, filesTotal int) {
		if sse != nil {
			sse.progress(phase, percent, bytesDone, bytesTotal, filesDone, filesTotal)
		}
	}

	// 预校验：文本元信息与封面/视频在打包前检查，避免传完整个项目包才报错。
	if err := worksvc.ValidateDraftMeta(worksvc.CreateDraftInput{
		Title: in.Title, Description: in.Description, CategoryID: in.CategoryID,
		LicenseVersion: in.LicenseVersion, Agreed: in.Agreed,
	}); err != nil {
		fail(err)
		return
	}
	for _, item := range []struct{ kind, rel string }{
		{dm.WorkAssetCover, in.CoverPath},
		{dm.WorkAssetVideo, in.VideoPath},
	} {
		if err := preflightWorkspaceAsset(ctx, p.ID, item.kind, item.rel); err != nil {
			fail(err)
			return
		}
	}

	// 打包前刷新 project.json 投影（确保包含最新名称/设置），并传递请求 ctx 以支持取消。
	if err := syncProjectJsonCtx(ctx, p, ownerID); err != nil {
		fail(err)
		return
	}
	emit("packaging", 2, 0, 0, 0, 0)

	pkg, err := packageWorkspaceZip(ctx, p.ID, func(percent int, bytesDone, bytesTotal int64, filesDone, filesTotal int) {
		emit("packaging", 2+percent*43/100, bytesDone, bytesTotal, filesDone, filesTotal)
	})
	if err != nil {
		fail(err)
		return
	}
	defer pkg.cleanup()
	if ctx.Err() != nil {
		return
	}

	draft, err := worksvc.CreateDraft(ctx, db.DB, app.ID, uid, worksvc.CreateDraftInput{
		Title:          in.Title,
		Description:    in.Description,
		CategoryID:     in.CategoryID,
		LicenseVersion: in.LicenseVersion,
		Agreed:         in.Agreed,
		ProjectName:    pkg.projectName,
		SchemaVersion:  pkg.schemaVersion,
		ProjectSHA256:  pkg.sha256,
	})
	if err != nil {
		fail(err)
		return
	}
	cleanupDraft := func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = worksvc.DeleteMine(cleanupCtx, db.DB, app.ID, uid, draft.ID)
	}

	emit("uploading", 46, 0, pkg.sizeBytes, 0, 3)
	src, err := os.Open(pkg.path)
	if err != nil {
		cleanupDraft()
		fail(err)
		return
	}
	progressSrc := &workPackageProgressReader{
		r:     src,
		total: pkg.sizeBytes,
		onChange: func(done int64) {
			emit("uploading", 46+int(done*34/maxInt64(1, pkg.sizeBytes)), done, pkg.sizeBytes, 0, 3)
		},
	}
	_, err = worksvc.PutAsset(ctx, db.DB, app.ID, uid, draft.ID, dm.WorkAssetProject,
		"zip", progressSrc, pkg.sizeBytes, pkg.projectName+".zip", "application/zip")
	_ = src.Close()
	if err != nil {
		cleanupDraft()
		fail(err)
		return
	}
	if ctx.Err() != nil {
		cleanupDraft()
		return
	}

	// 封面与演示视频：任一失败都删草稿（提交审核要求三件资产齐全）。
	for index, asset := range []struct {
		kind string
		rel  string
	}{
		{dm.WorkAssetCover, in.CoverPath},
		{dm.WorkAssetVideo, in.VideoPath},
	} {
		emit("uploading", 82+index*4, 0, 0, index+1, 3)
		if err := putWorkspaceAsset(ctx, app.ID, uid, p.ID, draft.ID, asset.kind, asset.rel); err != nil {
			cleanupDraft()
			fail(err)
			return
		}
	}
	if ctx.Err() != nil {
		cleanupDraft()
		return
	}
	emit("finalizing", 95, pkg.sizeBytes, pkg.sizeBytes, 3, 3)
	if sse != nil {
		sse.done(map[string]any{
			"workId":           draft.ID,
			"projectName":      pkg.projectName,
			"schemaVersion":    pkg.schemaVersion,
			"projectSizeBytes": pkg.sizeBytes,
			"projectFileCount": pkg.fileCount,
		})
		return
	}
	response.OK(c, gin.H{
		"workId":           draft.ID,
		"projectName":      pkg.projectName,
		"schemaVersion":    pkg.schemaVersion,
		"projectSizeBytes": pkg.sizeBytes,
		"projectFileCount": pkg.fileCount,
	})
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

type workPackageProgressReader struct {
	r        io.Reader
	total    int64
	done     int64
	lastEmit int64
	onChange func(done int64)
}

func (r *workPackageProgressReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.done += int64(n)
		if r.done-r.lastEmit >= 4<<20 || r.done >= r.total {
			r.lastEmit = r.done
			r.onChange(r.done)
		}
	}
	return n, err
}

// preflightWorkspaceAsset 在打包前校验工作区封面/演示视频：路径、归属、大小、扩展名与魔数。
// 校验规则复用 worksvc.ValidateWorkAssetMeta，避免与 PutAsset 两套口径。
func preflightWorkspaceAsset(ctx context.Context, pid, kind, rel string) error {
	clean, err := normalizeRel(rel)
	if err != nil || clean == "" {
		return errs.InvalidParam.WithMessage("封面与演示视频必须指定工作区内的相对路径")
	}
	var row model.WorkspacePath
	if err := db.DB.WithContext(ctx).Where("project_id = ? AND path = ?", pid, clean).First(&row).Error; err != nil {
		return errs.NotFound.WithMessage("工作区里找不到所选文件")
	}
	if row.BlobID == "" {
		return errs.NotFound.WithMessage("工作区里找不到所选文件")
	}
	blob, body, size, openErr := blobService().Open(ctx, row.BlobID)
	if openErr != nil {
		return openErr
	}
	defer body.Close()
	head := make([]byte, 512)
	n, readErr := io.ReadFull(body, head)
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		return readErr
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(clean)), ".")
	_, _, err = worksvc.ValidateWorkAssetMeta(kind, ext, size, head[:n], blob.Mime)
	return err
}

// putWorkspaceAsset 把工作区里的一个文件写成作品资产（封面 / 演示视频）。
func putWorkspaceAsset(ctx context.Context, appID, uid uint64, pid, workID, kind, rel string) error {
	clean, err := normalizeRel(rel)
	if err != nil || clean == "" {
		return errs.InvalidParam.WithMessage("封面与演示视频必须指定工作区内的相对路径")
	}
	var row model.WorkspacePath
	if err := db.DB.WithContext(ctx).Where("project_id = ? AND path = ?", pid, clean).First(&row).Error; err != nil {
		return errs.NotFound.WithMessage("工作区里找不到所选文件")
	}
	if row.BlobID == "" {
		return errs.NotFound.WithMessage("工作区里找不到所选文件")
	}
	blob, body, size, openErr := blobService().Open(ctx, row.BlobID)
	if openErr != nil {
		return openErr
	}
	defer body.Close()
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(clean)), ".")
	_, err = worksvc.PutAsset(ctx, db.DB, appID, uid, workID, kind, ext, body, size, filepath.Base(clean), blob.Mime)
	return err
}

// failPackage 映射打包链路错误：画布/文件域错误（含 errs.Def）→ works 域错误 → 500 兜底留日志。
func failPackage(c *gin.Context, err error) {
	if errors.Is(err, context.Canceled) {
		c.Abort()
		return
	}
	var def errs.Def
	if errors.As(err, &def) {
		response.FailDef(c, def)
		return
	}
	if mapped := worksvc.WorkErrDef(err); mapped != errs.Internal {
		response.FailDef(c, mapped)
		return
	}
	logger.L().Error("作品打包失败",
		zap.String("request_id", gateway.RequestIDOf(c)),
		zap.String("path", c.Request.URL.Path),
		zap.Error(err))
	response.FailDef(c, errs.Internal)
}

type workPackageItem struct {
	path   string
	blobID string
	// data 非 nil 表示由 Y.Doc 物化出的虚拟文件（画布 JSON / 节点正文），不读对象存储。
	data   []byte
	size   int64
	method string
}

// listWorkspaceForPackage 游标分页取全量工作区路径（不截断），过滤私有路径与 project.json。
func listWorkspaceForPackage(ctx context.Context, pid string) ([]workPackageItem, *blobs.PathView, error) {
	svc := blobService()
	var items []workPackageItem
	var projectItem *blobs.PathView
	after := ""
	for {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		page, err := svc.ListPathsAfter(ctx, pid, after, 1000)
		if err != nil {
			return nil, nil, err
		}
		for i := range page {
			row := page[i]
			after = row.Path
			if row.Kind == "directory" {
				continue
			}
			if row.Path == workPackageProjectName {
				copyRow := row
				projectItem = &copyRow
				continue
			}
			if isExcludedWorkspaceRelPath(row.Path) || isProjectRootArtifactName(strings.Split(row.Path, "/")[0]) {
				continue
			}
			clean, ok := normalizeWorkPackagePath(row.Path)
			if !ok {
				return nil, nil, workImportInvalid("工作区包含非法路径")
			}
			if clean != row.Path {
				return nil, nil, workImportInvalid("工作区路径未归一化")
			}
			items = append(items, workPackageItem{path: clean, blobID: row.BlobID, size: row.Size, method: workPackageCompressionMethod(clean)})
			if len(items) > worksvc.MaxProjectFiles {
				return nil, nil, errs.InvalidParam.WithMessage("项目文件数超过上限")
			}
		}
		if len(page) < 1000 {
			break
		}
	}
	if projectItem == nil {
		return nil, nil, errs.InvalidParam.WithMessage("项目缺少 project.json")
	}
	return items, projectItem, nil
}

// packageWorkspaceZip 把工作区路径打为 canonical v2 zip（固定时间/排序、媒体 STORE、清单先行）并算 sha256。
func packageWorkspaceZip(ctx context.Context, pid string, progress func(percent int, bytesDone, bytesTotal int64, filesDone, filesTotal int)) (*packagedZip, error) {
	items, projectItem, err := listWorkspaceForPackage(ctx, pid)
	if err != nil {
		return nil, err
	}
	// 云画布的内容真相在 Y.Doc：把画布与节点正文物化进包，覆盖/剔除工作区里过期的画布文件。
	virtual, hasCanvases, err := materializeProjectCanvasFiles(ctx, pid)
	if err != nil {
		return nil, err
	}
	items, err = mergePackagedWorkspaceItems(ctx, items, virtual, hasCanvases)
	if err != nil {
		return nil, err
	}
	if projectItem.BlobID == "" {
		return nil, errs.InvalidParam.WithMessage("project.json 不是合法 JSON")
	}
	_, projectRC, _, err := blobService().Open(ctx, projectItem.BlobID)
	if err != nil {
		return nil, err
	}
	projectBytes, readErr := io.ReadAll(io.LimitReader(projectRC, 4<<20))
	_ = projectRC.Close()
	if readErr != nil {
		return nil, readErr
	}
	projectName, schemaVersion, err := parsePackagedProjectMeta(projectBytes)
	if err != nil {
		return nil, err
	}

	manifest := workPackageManifest{
		FormatVersion: workPackageFormatVersion,
		FileCount:     len(items),
		Files:         make([]workPackageFileEntry, 0, len(items)),
	}
	var totalInput int64
	for _, item := range items {
		if _, ok := canonicalWorkPackagePath(item.path); !ok {
			return nil, workImportInvalid("工作区包含不可打包路径")
		}
		manifest.Files = append(manifest.Files, workPackageFileEntry{Path: workPackageCanvasPrefix + item.path, Size: item.size, Method: item.method})
		totalInput += item.size
	}
	manifest.TotalBytes = totalInput
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return nil, errs.Internal
	}

	tmp, err := os.CreateTemp("", "canvas-works-*.zip")
	if err != nil {
		return nil, errs.Internal
	}
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}
	hasher := sha256.New()
	zw := zip.NewWriter(io.MultiWriter(tmp, hasher))
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, flate.BestSpeed)
	})
	fixedTime := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	abort := func(e error) (*packagedZip, error) {
		_ = zw.Close()
		cleanup()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, e
	}
	writeBytes := func(name, method string, body []byte) error {
		w, err := createZipEntry(zw, name, method, fixedTime)
		if err != nil {
			return err
		}
		_, err = w.Write(body)
		return err
	}
	if err := writeBytes(workPackageManifestName, "deflate", manifestBytes); err != nil {
		return abort(err)
	}
	if err := writeBytes(workPackageProjectName, "deflate", projectBytes); err != nil {
		return abort(err)
	}
	var doneBytes int64
	for index, item := range items {
		if ctx.Err() != nil {
			return abort(ctx.Err())
		}
		if item.data != nil {
			if err := writeBytes(workPackageCanvasPrefix+item.path, item.method, item.data); err != nil {
				return abort(err)
			}
			doneBytes += int64(len(item.data))
			if doneBytes > worksvc.MaxProjectBytes {
				return abort(errs.FileTooLarge.WithMessage("项目包超过大小上限"))
			}
			if progress != nil {
				progress(percentOf(doneBytes, totalInput), doneBytes, totalInput, index+1, len(items))
			}
			continue
		}
		if item.blobID == "" {
			if progress != nil {
				progress(percentOf(doneBytes, totalInput), doneBytes, totalInput, index+1, len(items))
			}
			continue
		}
		w, err := createZipEntry(zw, workPackageCanvasPrefix+item.path, item.method, fixedTime)
		if err != nil {
			return abort(err)
		}
		_, rc, _, openErr := blobService().Open(ctx, item.blobID)
		if openErr != nil {
			return abort(openErr)
		}
		n, copyErr := io.Copy(w, rc)
		_ = rc.Close()
		doneBytes += n
		if copyErr != nil {
			return abort(copyErr)
		}
		if doneBytes > worksvc.MaxProjectBytes {
			return abort(errs.FileTooLarge.WithMessage("项目包超过大小上限"))
		}
		if progress != nil {
			progress(percentOf(doneBytes, totalInput), doneBytes, totalInput, index+1, len(items))
		}
	}
	if err := zw.Close(); err != nil {
		cleanup()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return nil, err
	}
	info, err := tmp.Stat()
	if err != nil {
		cleanup()
		return nil, err
	}
	_ = tmp.Close()
	if info.Size() > worksvc.MaxProjectBytes {
		_ = os.Remove(tmp.Name())
		return nil, errs.FileTooLarge.WithMessage("项目包超过大小上限")
	}
	if progress != nil {
		progress(100, totalInput, totalInput, len(items), len(items))
	}
	return &packagedZip{
		path:          tmp.Name(),
		sizeBytes:     info.Size(),
		sha256:        hex.EncodeToString(hasher.Sum(nil)),
		projectName:   projectName,
		schemaVersion: schemaVersion,
		fileCount:     len(items),
	}, nil
}

func percentOf(done, total int64) int {
	if total <= 0 {
		return 100
	}
	return int(done * 100 / total)
}

func createZipEntry(zw *zip.Writer, name, method string, modified time.Time) (io.Writer, error) {
	header := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: modified}
	if method == "store" {
		header.Method = zip.Store
	}
	return zw.CreateHeader(header)
}

// parsePackagedProjectMeta 解析 project.json 里的作品元信息（纯函数）。
func parsePackagedProjectMeta(raw []byte) (string, int, error) {
	var parsed struct {
		Name          string `json:"name"`
		Mode          string `json:"mode"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", 0, errs.InvalidParam.WithMessage("project.json 不是合法 JSON")
	}
	if parsed.Mode != "canvas" {
		return "", 0, errs.InvalidParam.WithMessage("只有画布项目可以分享")
	}
	name := strings.TrimSpace(parsed.Name)
	if name == "" {
		name = "未命名项目"
	}
	if parsed.SchemaVersion <= 0 {
		parsed.SchemaVersion = canvasProjectSchemaVersion
	}
	return name, parsed.SchemaVersion, nil
}
