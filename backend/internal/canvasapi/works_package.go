package canvasapi

import (
	"archive/zip"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

// 本文件实现「从画布工作区发布作品」：打包 → 建草稿 → 写入项目资产。
//
// 工作区真相是路径索引 + 内容寻址 blob（workspace_paths / blobs），打包直接流式读 blob。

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

// 排除规则与桌面 `works-package.ts` 逐条对齐：`.agent` 是助手本地会话，不随作品公开；
// `auth*.json` / `*.session` 是凭证与会话文件，绝不能进公开包。
var (
	packageExcludedDirs     = map[string]bool{".git": true, "node_modules": true, "logs": true, "tmp": true, ".cache": true, ".works-upload": true, ".agent": true}
	packageExcludedFiles    = map[string]bool{"Thumbs.db": true, ".DS_Store": true}
	packageExcludedSuffixes = []string{".log", ".bak", ".orig", ".rej", ".tmp"}
)

func packageExcludedFile(name string) bool {
	if packageExcludedFiles[name] {
		return true
	}
	if strings.HasPrefix(name, "auth") && strings.HasSuffix(name, ".json") {
		return true
	}
	if strings.Contains(name, ".session") {
		return true
	}
	for _, suffix := range packageExcludedSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// packageExcludedRel 按路径各段判断。
func packageExcludedRel(rel string) bool {
	segments := strings.Split(rel, "/")
	for i, seg := range segments {
		if i < len(segments)-1 && packageExcludedDirs[seg] {
			return true
		}
	}
	return packageExcludedFile(segments[len(segments)-1])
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

	// 作品只属于默认应用（唯一注册 works 用户面的应用模块），不接受客户端指定 slug。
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
	// 打包前刷新 project.json 投影（确保包含最新名称/设置）。
	if err := syncProjectJson(p, ownerID); err != nil {
		fail(c, err)
		return
	}

	pkg, err := packageWorkspaceZip(ctx, p.ID)
	if err != nil {
		failPackage(c, err)
		return
	}
	defer pkg.cleanup()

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
		failPackage(c, err)
		return
	}

	src, err := os.Open(pkg.path)
	if err != nil {
		_ = worksvc.DeleteMine(ctx, db.DB, app.ID, uid, draft.ID)
		failPackage(c, err)
		return
	}
	defer src.Close()
	if _, err := worksvc.PutAsset(ctx, db.DB, app.ID, uid, draft.ID, dm.WorkAssetProject,
		"zip", src, pkg.sizeBytes, pkg.projectName+".zip", "application/zip"); err != nil {
		// 草稿已建但项目资产写失败：删掉草稿，避免留下永远提交不了的空壳。
		_ = worksvc.DeleteMine(ctx, db.DB, app.ID, uid, draft.ID)
		failPackage(c, err)
		return
	}

	// 封面与演示视频：任一失败都删草稿（提交审核要求三件资产齐全）。
	for _, asset := range []struct {
		kind string
		rel  string
	}{
		{dm.WorkAssetCover, in.CoverPath},
		{dm.WorkAssetVideo, in.VideoPath},
	} {
		if err := putWorkspaceAsset(ctx, app.ID, uid, p.ID, draft.ID, asset.kind, asset.rel); err != nil {
			_ = worksvc.DeleteMine(ctx, db.DB, app.ID, uid, draft.ID)
			failPackage(c, err)
			return
		}
	}

	response.OK(c, gin.H{
		"workId":           draft.ID,
		"projectName":      pkg.projectName,
		"schemaVersion":    pkg.schemaVersion,
		"projectSizeBytes": pkg.sizeBytes,
		"projectFileCount": pkg.fileCount,
	})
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

// packageWorkspaceZip 把工作区路径索引里的文件流式打成 zip，并算出 sha256。
func packageWorkspaceZip(ctx context.Context, pid string) (*packagedZip, error) {
	items, err := blobService().ListPaths(ctx, pid, "", 5000)
	if err != nil {
		return nil, err
	}
	projectName, schemaVersion, err := readPackagedProjectMeta(ctx, items)
	if err != nil {
		return nil, err
	}
	entries := make([]blobs.PathView, 0, len(items))
	for _, item := range items {
		if item.Kind == "directory" || packageExcludedRel(item.Path) {
			continue
		}
		entries = append(entries, item)
	}
	if len(entries) > worksvc.MaxProjectFiles {
		return nil, errs.InvalidParam.WithMessage(fmt.Sprintf("项目文件数超过上限（%d）", worksvc.MaxProjectFiles))
	}

	tmp, err := os.CreateTemp("", "canvas-works-*.zip")
	if err != nil {
		return nil, err
	}
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}

	hasher := sha256.New()
	zw := zip.NewWriter(io.MultiWriter(tmp, hasher))
	// 媒体多为已压缩格式：用最快压缩级别，避免 512MB 上限下把 CPU 打满。
	zw.RegisterCompressor(zip.Deflate, func(w io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(w, flate.BestSpeed)
	})

	var total int64
	for _, entry := range entries {
		w, headerErr := zw.CreateHeader(&zip.FileHeader{Name: entry.Path, Method: zip.Deflate, Modified: time.Now()})
		if headerErr != nil {
			_ = zw.Close()
			cleanup()
			return nil, headerErr
		}
		if entry.BlobID != "" {
			_, rc, _, openErr := blobService().Open(ctx, entry.BlobID)
			if openErr != nil {
				_ = zw.Close()
				cleanup()
				return nil, openErr
			}
			n, copyErr := io.Copy(w, rc)
			_ = rc.Close()
			total += n
			if copyErr != nil {
				_ = zw.Close()
				cleanup()
				return nil, copyErr
			}
		}
		if total > worksvc.MaxProjectBytes {
			_ = zw.Close()
			cleanup()
			return nil, errs.FileTooLarge.WithMessage("项目包超过大小上限")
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
	return &packagedZip{
		path:          tmp.Name(),
		sizeBytes:     info.Size(),
		sha256:        hex.EncodeToString(hasher.Sum(nil)),
		projectName:   projectName,
		schemaVersion: schemaVersion,
		fileCount:     len(entries),
	}, nil
}

// readPackagedProjectMeta 读 project.json 里的作品元信息（与桌面打包同一判据）。
func readPackagedProjectMeta(ctx context.Context, items []blobs.PathView) (string, int, error) {
	for _, item := range items {
		if item.Path != "project.json" {
			continue
		}
		if item.BlobID == "" {
			return "", 0, errs.InvalidParam.WithMessage("project.json 不是合法 JSON")
		}
		_, rc, _, err := blobService().Open(ctx, item.BlobID)
		if err != nil {
			return "", 0, err
		}
		raw, readErr := io.ReadAll(io.LimitReader(rc, 4<<20))
		_ = rc.Close()
		if readErr != nil {
			return "", 0, readErr
		}
		return parsePackagedProjectMeta(raw)
	}
	return "", 0, errs.InvalidParam.WithMessage("项目缺少 project.json")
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
