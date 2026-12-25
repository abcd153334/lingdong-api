package canvasapi

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/canvasmedia"
	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// 本文件是执行节点的「文件与事件」通道：worker 读写工作区、回灌产物、推事件。
//
// 工作区真相是路径索引 + 内容寻址 blob（workspace_paths / blobs），不再有磁盘目录概念。

// canvasEventChannels 是允许执行节点上报的频道白名单。
//
// 与前端事件订阅键一致：worker 不能发明新频道（前端不认，等于静默丢事件）。
var canvasEventChannels = map[string]struct{}{
	"media": {}, "chat": {}, "ffmpeg": {}, "agent": {}, "previz": {}, "localModel": {},
}

type workerEvent struct {
	Channel string `json:"channel"`
	Data    any    `json:"data"`
}

// sessionSubtreePath 判断路径是否位于助手会话子树 `.agent/sessions/**`。
// 只有该子树允许执行节点在任务终态后继续倾泻已产生的会话增量。
func sessionSubtreePath(rel string) bool {
	lower := strings.ToLower(strings.TrimSpace(rel))
	return lower == ".agent/sessions" || strings.HasPrefix(lower, ".agent/sessions/")
}

// manifestFile 是工作区清单条目（路径索引投影）。
type manifestFile struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Hash    string `json:"hash,omitempty"`
	MediaID string `json:"mediaId,omitempty"`
}

// workerTree GET /worker/projects/:pid/tree?uid=&dir=
//
// 返回工作区清单（路径索引），供执行节点按需镜像到本地。
func workerTree(c *gin.Context) {
	p, ok := loadWorkerProject(c)
	if !ok {
		return
	}
	dir, err := normalizeRel(c.Query("dir"))
	if err != nil {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	// 会话子树是执行节点自有数据：任务取消后仍允许同一节点读取/写回/删除，避免半截会话丢失。
	if !workerJobScope(c, p, sessionSubtreePath(dir)) {
		return
	}
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	items, err := blobService().ListPaths(c.Request.Context(), p.ID, prefix, 5000)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	files := make([]manifestFile, 0, len(items))
	for _, item := range items {
		// hash 是 CAS 令牌，必须与 blobHashOf(WorkspacePath.BlobID) 同源：
		// BlobID 为空（空文件/尚未落内容）时为空串，不能伪造 sha256(空内容)，
		// 否则 worker 首次写入携带该串会与空 BlobID 永远冲突。
		hash := ""
		if item.BlobID != "" {
			if len(item.BlobID) >= 32 {
				hash = item.BlobID[:32]
			} else {
				hash = item.BlobID
			}
		}
		files = append(files, manifestFile{
			Path: item.Path, Size: item.Size, Hash: hash, MediaID: item.BlobID,
		})
	}
	response.OK(c, gin.H{"dir": dir, "files": files})
}

// workerReadFile GET /worker/projects/:pid/files?path=&uid=
func workerReadFile(c *gin.Context) {
	p, ok := loadWorkerProject(c)
	if !ok {
		return
	}
	rel, err := normalizeRel(c.Query("path"))
	if err != nil || rel == "" {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	if !workerJobScope(c, p, sessionSubtreePath(rel)) {
		return
	}
	var row model.WorkspacePath
	if err := db.DB.WithContext(c.Request.Context()).
		Where("project_id = ? AND path = ?", p.ID, rel).First(&row).Error; err != nil {
		response.FailDef(c, errs.NotFound)
		return
	}
	c.Header("Content-Type", "application/octet-stream")
	c.Header("X-Canvas-Blob-Id", row.BlobID)
	if row.BlobID == "" {
		c.Header("Content-Length", "0")
		c.Status(http.StatusOK)
		return
	}
	blob, body, size, openErr := blobService().Open(c.Request.Context(), row.BlobID)
	if openErr != nil {
		failErr(c, openErr)
		return
	}
	defer body.Close()
	c.Header("Content-Type", blob.Mime)
	c.Header("Content-Length", strconv.FormatInt(size, 10))
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, body)
}

// workerWriteFile PUT /worker/projects/:pid/files?path=&uid=
//
// 只写**文本类**（会话 JSONL、画布 JSON、日志）：二进制一律走 artifacts 入库。
func workerWriteFile(c *gin.Context) {
	p, ok := loadWorkerProject(c)
	if !ok {
		return
	}
	rel, err := normalizeRel(c.Query("path"))
	if err != nil || rel == "" {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	if !workerJobScope(c, p, sessionSubtreePath(rel)) {
		return
	}
	if !blobs.IsWorkerWritablePath(rel) {
		response.FailDef(c, errs.Forbidden.WithMessage("该路径为系统保留路径，不能由执行节点直接写入"))
		return
	}
	body, readErr := readLimited(c, 32<<20)
	if readErr != nil {
		response.FailDef(c, errs.RequestTooLarge)
		return
	}
	ctx := c.Request.Context()
	svc := blobService()
	ownerID, ownerErr := acl.OwnerUserID(db.DB, p.ID)
	if ownerErr != nil {
		failErr(c, ownerErr)
		return
	}
	ifMatch := strings.TrimSpace(c.Query("ifMatch"))
	blobID := ""
	if len(body) > 0 {
		blob, putErr := svc.Put(ctx, ownerID, bytes.NewReader(body), int64(len(body)), "", "canvas-worker")
		if putErr != nil {
			failErr(c, putErr)
			return
		}
		blobID = blob.Sha256
	}
	// ifMatch 校验与写入在 PutPathWithExpectedHash 事务内原子完成，避免检查/写入之间被并发覆盖。
	// .agent/** 内部运行时豁免配额；其它 worker 写入属在途任务产物，走 allow-over 不因配额中断。
	var view *blobs.PathView
	var pathErr error
	if blobs.IsInternalPath(rel) {
		view, pathErr = svc.PutPathWithExpectedHash(ctx, p.ID, rel, "file", blobID, ownerID, ifMatch)
	} else {
		view, pathErr = svc.PutPathAllowOverQuotaWithExpectedHash(ctx, p.ID, rel, "file", blobID, ownerID, ifMatch)
	}
	if pathErr != nil {
		if errors.Is(pathErr, errs.CanvasRevisionConflict) {
			current := ""
			var row model.WorkspacePath
			if findErr := db.DB.WithContext(ctx).Where("project_id = ? AND path = ?", p.ID, rel).First(&row).Error; findErr == nil && row.BlobID != "" {
				current = row.BlobID[:min(32, len(row.BlobID))]
			}
			response.FailDefData(c, errs.CanvasRevisionConflict, gin.H{"revision": current})
			return
		}
		failErr(c, pathErr)
		return
	}
	response.OK(c, gin.H{"ok": true, "size": len(body), "revision": view.Version})
}

// workerDeleteFile DELETE /worker/projects/:pid/files?path=&uid=
//
// 只允许删 `.agent/sessions/**`（会话文件），工作区其它文件由画布协作管理。
func workerDeleteFile(c *gin.Context) {
	p, ok := loadWorkerProject(c)
	if !ok {
		return
	}
	rel, err := normalizeRel(c.Query("path"))
	if err != nil || rel == "" || !strings.HasPrefix(strings.ToLower(rel), ".agent/sessions/") {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	if !workerJobScope(c, p, true) {
		return
	}
	if ifMatch := strings.TrimSpace(c.Query("ifMatch")); ifMatch != "" {
		if err := blobService().DeletePathWithExpectedHash(c.Request.Context(), p.ID, rel, ifMatch); err != nil {
			if errors.Is(err, errs.CanvasRevisionConflict) {
				response.FailDefData(c, errs.CanvasRevisionConflict, gin.H{"revision": ifMatch})
				return
			}
			failErr(c, err)
			return
		}
	} else if err := blobService().DeletePath(c.Request.Context(), p.ID, rel); err != nil {
		failErr(c, err)
		return
	}
	response.OK(c, gin.H{"ok": true, "revision": p.Revision})
}

// workerIngest POST /worker/projects/:pid/artifacts?path=&uid=
//
// multipart 上传产物字节（ffmpeg 导出、白模 GLB）：写入不可变 blob + 路径索引。
func workerIngest(c *gin.Context) {
	p, ok := loadWorkerProject(c)
	if !ok {
		return
	}
	if !workerJobScope(c, p, false) {
		return
	}
	rel, err := normalizeRel(c.Query("path"))
	if err != nil || rel == "" {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}
	if blobs.IsReservedDocumentPath(rel) {
		response.FailDef(c, errs.Forbidden.WithMessage("该路径为系统保留路径，不能由执行节点直接写入"))
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, canvasmedia.MaxArtifactBytes+(1<<20))
	file, header, formErr := c.Request.FormFile("file")
	if formErr != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(formErr, &tooLarge) {
			response.FailDef(c, errs.CanvasFileTooLarge)
			return
		}
		response.FailDefMsg(c, errs.InvalidParam, "缺少 file 字段")
		return
	}
	defer file.Close()
	if header.Size > canvasmedia.MaxArtifactBytes {
		response.FailDef(c, errs.CanvasFileTooLarge)
		return
	}
	mime := strings.TrimSpace(strings.Split(c.PostForm("mime"), ";")[0])
	ownerID, ownerErr := acl.OwnerUserID(db.DB, p.ID)
	if ownerErr != nil {
		failErr(c, ownerErr)
		return
	}
	result, blobID, storeErr := canvasmedia.StoreAtReader(
		c.Request.Context(), db.DB, ownerID, p.ID, rel, mime, header.Size, file,
	)
	if storeErr != nil {
		if errors.Is(storeErr, canvasmedia.ErrTooLarge) {
			response.FailDefMsg(c, errs.CanvasFileTooLarge, "文件超过该类型的存储上限（视频默认 200MB，文本默认 5MB，可在管理台调整）")
			return
		}
		// 统一错误映射：不透传内部错误原文作为用户可见 L1。
		failErr(c, storeErr)
		return
	}
	response.OK(c, gin.H{
		"path": result.Path, "mimeType": result.MimeType, "mediaType": result.MediaType, "blobId": blobID,
	})
}

// loadWorkerProject 按 `uid` 查询参数校验项目归属（worker 是可信方，但仍要防越权误用）。
//
// 基础能力用 CapRead：viewer 只读共享助手会话时也会经 worker internal 读工作区文件；
// 写操作的安全边界在调用创建时（任务/会话 RPC 已按策略授权），且 workerJobScope 还会校验
// 任务/调用归属与项目一致，不依赖 uid 的编辑角色。
func loadWorkerProject(c *gin.Context) (*model.CanvasProject, bool) {
	uid, err := strconv.ParseUint(strings.TrimSpace(c.Query("uid")), 10, 64)
	if err != nil || uid == 0 {
		response.FailDef(c, errs.InvalidParam)
		return nil, false
	}
	p, loadErr := loadProject(uid, c.Param("pid"), acl.CapRead)
	if loadErr != nil {
		failErr(c, loadErr)
		return nil, false
	}
	return p, true
}

// workerJobScope 校验作业归属（`workerId` 必填，归属二选一：`taskId` 或 `callId`）。
//
// 共享密钥只证明「是执行节点」，不证明「是这个任务的持有者」。调用方必须带归属：
//   - 任务链路：`taskId` → `canvas_tasks` 必须由该 worker 持有、running、且项目一致；
//   - 会话同步调用（session.list/get/rename…）：`callId` → `canvas_calls` 必须由该 worker
//     租约持有（pending + lease_owner 一致 + 租约未过期）、项目/用户一致。
//
// 否则任意 worker 都能借自己的密钥读别人的工作区。
func isTerminalTaskStatus(status string) bool {
	return status == model.CanvasTaskStatusSucceeded || status == model.CanvasTaskStatusFailed || status == model.CanvasTaskStatusCanceled
}

// workerJobScope 校验执行节点对任务/会话调用的归属。
//
// allowTerminalSession 只对 `.agent/sessions/**` 子树开放：任务被取消/已终态后，
// 执行节点仍需把已产生的会话增量写回，不能因任务状态先落终态而丢失半截对话；
// 其余文件、产物、事件仍严格要求任务 running，调用通道仍严格要求 pending 租约。
func workerJobScope(c *gin.Context, p *model.CanvasProject, allowTerminalSession bool) bool {
	workerID := strings.TrimSpace(c.Query("workerId"))
	taskID := strings.TrimSpace(c.Query("taskId"))
	callID := strings.TrimSpace(c.Query("callId"))
	if workerID == "" {
		response.FailDef(c, errs.InvalidParam.WithMessage("缺少 worker 归属参数"))
		return false
	}
	if taskID != "" {
		var task model.CanvasTask
		if err := db.DB.First(&task, "id = ?", taskID).Error; err != nil {
			response.FailDef(c, errs.CanvasTaskNotFound)
			return false
		}
		if task.WorkerID != workerID {
			response.FailDef(c, errs.Forbidden)
			return false
		}
		if task.ProjectID != p.ID {
			response.FailDef(c, errs.Forbidden)
			return false
		}
		if task.Status != model.CanvasTaskStatusRunning && !(allowTerminalSession && isTerminalTaskStatus(task.Status)) {
			response.FailDef(c, errs.Forbidden)
			return false
		}
		return true
	}
	if callID != "" {
		var call model.CanvasCall
		if err := db.DB.First(&call, "id = ?", callID).Error; err != nil {
			response.FailDef(c, errs.NotFound)
			return false
		}
		if call.Status != model.CanvasCallPending || call.LeaseOwner != workerID || call.ProjectID != p.ID {
			response.FailDef(c, errs.Forbidden)
			return false
		}
		if call.LeaseUntil == nil || !call.LeaseUntil.After(time.Now()) {
			response.FailDef(c, errs.Forbidden)
			return false
		}
		if uid, err := strconv.ParseUint(strings.TrimSpace(c.Query("uid")), 10, 64); err == nil && uid != 0 && call.UserID != uid {
			response.FailDef(c, errs.Forbidden)
			return false
		}
		return true
	}
	response.FailDef(c, errs.InvalidParam.WithMessage("缺少任务或会话调用归属参数"))
	return false
}
