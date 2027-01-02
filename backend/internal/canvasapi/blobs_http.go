package canvasapi

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/httpx"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/safecontent"
	"lingdong-api/internal/service/storage"
	"lingdong-api/internal/service/storageusage"
	"lingdong-api/internal/service/upload"
)

func blobService() *blobs.Service { return blobs.NewService(db.DB) }

type blobView struct {
	Sha256    string `json:"sha256"`
	Size      int64  `json:"size"`
	Mime      string `json:"mime"`
	URL       string `json:"url"`
	PendingID string `json:"pendingId,omitempty"`
}

func blobURL(projectID, sha string) string {
	return "/api/canvas/projects/" + projectID + "/blobs/" + sha
}

// uploadProjectBlob POST /api/canvas/projects/:pid/blobs
//
// 请求体为原始文件字节，Content-Type 为 MIME；按 sha256 内容寻址幂等存储。
func uploadProjectBlob(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapEdit)
	if !ok {
		return
	}
	size := c.Request.ContentLength
	if size <= 0 {
		response.FailDef(c, errs.InvalidParam.WithMessage("缺少 Content-Length 或文件为空"))
		return
	}
	if size > blobs.MaxBlobBytes {
		response.FailDef(c, errs.InvalidParam.WithMessage("文件超过单文件上限"))
		return
	}
	ownerID, err := acl.OwnerUserID(db.DB, acc.Project.ID)
	if err != nil {
		failErr(c, err)
		return
	}
	// 写对象前先做权威准入并写入待绑定预留：并发上传共享同一 pending 账本，
	// 防止“对象已写但路径未绑定”期间绕过配额。
	ctx := c.Request.Context()
	reservationID, err := blobService().ReserveProjectUpload(ctx, acc.Project.ID, ownerID, size)
	if err != nil {
		failErr(c, err)
		return
	}
	keepPending := false
	defer func() {
		if keepPending || reservationID == "" {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = storageusage.ReleaseUploadPending(cleanupCtx, db.DB, reservationID)
	}()
	mime := strings.TrimSpace(strings.Split(c.GetHeader("Content-Type"), ";")[0])
	if len(mime) > 128 {
		mime = "application/octet-stream"
	}
	blob, err := blobService().Put(ctx, ownerID, io.LimitReader(c.Request.Body, blobs.MaxBlobBytes+1), size, mime, "canvas_upload")
	if err != nil {
		failErr(c, err)
		return
	}
	if err := storageusage.AttachUploadPendingBlob(ctx, db.DB, reservationID, blob.Sha256, blob.Size); err != nil {
		// 已写对象但落账失败：保留 pending 继续占额度，避免出现无账对象。
		keepPending = true
		failErr(c, err)
		return
	}
	if err := blobService().LinkProjectBlob(ctx, acc.Project.ID, blob.Sha256); err != nil {
		// 归属/项目异常时同样保留 pending，由项目删除级联或 Blob GC 清理。
		keepPending = true
		failErr(c, err)
		return
	}
	keepPending = true
	response.OK(c, blobView{
		Sha256: blob.Sha256, Size: blob.Size, Mime: blob.Mime,
		URL: blobURL(acc.Project.ID, blob.Sha256), PendingID: reservationID,
	})
}

// getProjectBlob GET /api/canvas/projects/:pid/blobs/:sha
func getProjectBlob(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	owned, err := blobService().ProjectHasBlob(c.Request.Context(), acc.Project.ID, c.Param("sha"))
	if err != nil {
		failErr(c, err)
		return
	}
	if !owned {
		response.FailDef(c, errs.NotFound)
		return
	}
	blob, rc, size, err := blobService().Open(c.Request.Context(), c.Param("sha"))
	if err != nil {
		failErr(c, err)
		return
	}
	defer rc.Close()
	safeType, inline := safecontent.ContentType(blob.Mime)
	c.Header("Content-Type", safeType)
	c.Header("X-Content-Type-Options", "nosniff")
	if inline && c.Query("download") != "1" {
		c.Header("Content-Disposition", "inline")
	} else {
		c.Header("Content-Disposition", "attachment")
	}
	c.Header("Content-Length", strconv.FormatInt(size, 10))
	c.Header("ETag", `"`+blob.Sha256+`"`)
	c.Header("Cache-Control", "private, max-age=31536000, immutable")
	c.Status(200)
	_, _ = io.Copy(c.Writer, rc)
}

// getProjectBlobByPath GET /projects/:pid/blobs/by-path?path=
//
// 工作区路径 → blob 的只读出口：路径索引是唯一映射，
// 内容按 sha 不可变；支持 Range（视频拖动）与版本 ETag（同路径覆盖后立即失效）。
func getProjectBlobByPath(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	rel, err := blobs.NormalizeProjectPath(c.Query("path"))
	if err != nil {
		failErr(c, err)
		return
	}
	// 前缀查询的第一条即精确路径本身（path ASC，短串在前）；不是则说明文件不存在。
	items, err := blobService().ListPaths(c.Request.Context(), acc.Project.ID, rel, 1)
	if err != nil {
		failErr(c, err)
		return
	}
	if len(items) == 0 || items[0].Path != rel {
		response.FailDef(c, errs.NotFound)
		return
	}
	item := items[0]
	rawVariant := c.Query("variant")
	variant, variantPresent, variantValid := upload.ParsePreviewVariant(rawVariant)
	if !variantValid {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if variantPresent && c.Query("download") != "1" && item.BlobID != "" && item.Size <= 32<<20 &&
		strings.HasPrefix(strings.ToLower(item.Mime), "image/") && !strings.Contains(strings.ToLower(item.Mime), "svg") {
		servePathContentVariant(c, item.BlobID, item.Mime, item.Size, item.Version, variant)
		return
	}
	// ETag = 内容摘要 + 路径版本：内容不可变（可按 sha 命中缓存），同路径覆盖后版本递增立即失效。
	etag := `"` + item.BlobID + `:` + strconv.FormatInt(item.Version, 10) + `"`
	setContentHeaders := func(safeType string, inline bool) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Accept-Ranges", "bytes")
		c.Header("ETag", etag)
		c.Header("Cache-Control", "private, max-age=0, must-revalidate")
		c.Header("Content-Type", safeType)
		if c.Query("download") == "1" {
			name := path.Base(rel)
			if name == "" || name == "." || name == "/" {
				name = "download"
			}
			if cd := mime.FormatMediaType("attachment", map[string]string{"filename": name}); cd != "" {
				c.Header("Content-Disposition", cd)
			} else {
				c.Header("Content-Disposition", "attachment")
			}
		} else if inline {
			c.Header("Content-Disposition", "inline")
		} else {
			c.Header("Content-Disposition", "attachment")
		}
	}
	if match := c.GetHeader("If-None-Match"); httpx.ETagMatch(match, etag) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("ETag", etag)
		c.Header("Cache-Control", "private, max-age=0, must-revalidate")
		c.Status(http.StatusNotModified)
		return
	}

	contentType := item.Mime
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	safeType, inline := safecontent.ContentType(contentType)
	ctx := c.Request.Context()
	start, length, ranged := parseRange(c.GetHeader("Range"))
	// 越界 Range 必须在写入内容头之前判定：FailDef 无法覆盖已设置的 Content-Type。
	if ranged && item.Size > 0 && start >= item.Size && c.Request.Method != http.MethodHead {
		c.Header("Cache-Control", "no-store")
		c.Header("Content-Range", "bytes */"+strconv.FormatInt(item.Size, 10))
		response.FailDef(c, errs.RangeNotSatisfiable)
		return
	}

	// 空文件：路径索引存在但没有 blob（存储层不接受 0 字节对象），直接回 0 字节。
	if item.BlobID == "" {
		setContentHeaders(safeType, inline)
		c.Header("Content-Length", "0")
		c.Status(http.StatusOK)
		return
	}

	if ranged && start < item.Size {
		_, rc, rangeErr := blobService().OpenRange(ctx, item.BlobID, start, length)
		if rangeErr == nil {
			defer rc.Close()
			if length <= 0 || start+length > item.Size {
				length = item.Size - start
			}
			setContentHeaders(safeType, inline)
			c.Header("Content-Range", contentRange(start, length, item.Size))
			c.Header("Content-Length", strconv.FormatInt(length, 10))
			c.Status(http.StatusPartialContent)
			if c.Request.Method == http.MethodHead {
				return
			}
			_, _ = io.Copy(c.Writer, rc)
			return
		}
		// 只有「后端不支持区间」才退回整文件；对象缺失/鉴权/网络失败必须如实映射，
		// 否则会把 404/503 吞掉并在后续读取里重复请求存储。
		if !errors.Is(rangeErr, storage.ErrRangeUnsupported) {
			failErr(c, rangeErr)
			return
		}
	}
	_, rc, _, openErr := blobService().Open(ctx, item.BlobID)
	if openErr != nil {
		failErr(c, openErr)
		return
	}
	defer rc.Close()
	setContentHeaders(safeType, inline)
	if item.Size > 0 {
		c.Header("Content-Length", strconv.FormatInt(item.Size, 10))
	}
	c.Status(http.StatusOK)
	if c.Request.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(c.Writer, rc)
}

// servePathContentVariant 按路径内容的预览变体：缓存保持 private/must-revalidate + 版本 ETag；
// 304 在打开对象前判定；源过大/解码失败/不放大时 passthrough 原字节但仍带协商头。
func servePathContentVariant(c *gin.Context, blobID, sourceMIME string, size, version int64, variant string) {
	etag := upload.PreviewETag(blobID+":"+strconv.FormatInt(version, 10), variant)
	if match := c.GetHeader("If-None-Match"); httpx.ETagMatch(match, etag) {
		upload.WritePreviewHeaders(c.Writer.Header(), variant)
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("ETag", etag)
		c.Header("Cache-Control", "private, max-age=0, must-revalidate")
		c.Status(http.StatusNotModified)
		return
	}
	_, rc, _, openErr := blobService().Open(c.Request.Context(), blobID)
	if openErr != nil {
		failErr(c, openErr)
		return
	}
	defer rc.Close()
	raw, readErr := io.ReadAll(io.LimitReader(rc, 32<<20))
	if readErr != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	out, outMIME, passthrough, _ := upload.RenderPreviewVariant(raw, sourceMIME, variant)
	upload.WritePreviewHeaders(c.Writer.Header(), variant)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("ETag", etag)
	c.Header("Cache-Control", "private, max-age=0, must-revalidate")
	c.Header("Content-Disposition", "inline")
	if passthrough || len(out) == 0 {
		c.Header("Content-Type", sourceMIME)
		c.Header("Accept-Ranges", "bytes")
		c.Header("Content-Length", strconv.Itoa(len(raw)))
		c.Status(http.StatusOK)
		if c.Request.Method != http.MethodHead {
			_, _ = c.Writer.Write(raw)
		}
		return
	}
	c.Header("Content-Type", outMIME)
	c.Header("Content-Length", strconv.Itoa(len(out)))
	c.Status(http.StatusOK)
	if c.Request.Method != http.MethodHead {
		_, _ = c.Writer.Write(out)
	}
	_ = size
}

type putPathReq struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	BlobID string `json:"blobId"`
	// ExpectedVersion > 0 时做乐观并发校验（v1 文本 CAS 语义）。
	ExpectedVersion int64 `json:"expectedVersion"`
}

// putProjectPath PUT /api/canvas/projects/:pid/paths
func putProjectPath(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapEdit)
	if !ok {
		return
	}
	var req putPathReq
	if !jsonBody(c, &req) {
		return
	}
	if blobs.IsReservedDocumentPath(req.Path) {
		response.FailDef(c, errs.Forbidden.WithMessage("该路径为系统保留路径，不能直接写入"))
		return
	}
	view, err := blobService().PutPath(c.Request.Context(), acc.Project.ID, req.Path, req.Kind, req.BlobID, acc.Member.UserID, req.ExpectedVersion)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, view)
}

// deleteProjectPath DELETE /api/canvas/projects/:pid/paths
func deleteProjectPath(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapEdit)
	if !ok {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if !jsonBody(c, &req) {
		return
	}
	if blobs.IsReservedDocumentPath(req.Path) {
		response.FailDef(c, errs.Forbidden.WithMessage("该路径为系统保留路径，不能直接删除"))
		return
	}
	if err := blobService().DeletePath(c.Request.Context(), acc.Project.ID, req.Path); err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true})
}

// listProjectPaths GET /api/canvas/projects/:pid/paths
func listProjectPaths(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	limit := 200
	if raw := c.Query("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 5000 {
			limit = n
		}
	}
	items, err := blobService().ListPaths(c.Request.Context(), acc.Project.ID, c.Query("prefix"), limit)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"paths": items})
}

// listProjectOutputs GET /api/canvas/projects/:pid/outputs
func listProjectOutputs(c *gin.Context) {
	acc, ok := projectAccess(c, c.Param("pid"), acl.CapRead)
	if !ok {
		return
	}
	items, err := blobService().ListOutputs(c.Request.Context(), acc.Project.ID)
	if err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"outputs": items})
}
