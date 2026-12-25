package canvasapi

import (
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/collab/acl"
	"lingdong-api/internal/collab/events"
	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// 封面路径单一真相：工作区路径索引里的 `thumbs/project-cover.<ext>`。
// `canvas_projects.cover_blob_id` 为兼容保留字段（只写不读），不参与 blob 存活判断；封面展示按路径索引取图。
const coverPathPrefix = "thumbs/project-cover"

const maxCoverSourceBytes = 50 * 1024 * 1024

var coverImageExts = map[string]struct{}{
	".png":  {},
	".jpg":  {},
	".jpeg": {},
	".webp": {},
	".gif":  {},
}

// coverPathOf 从路径索引派生项目封面路径；没有则返回空串。
func coverPathOf(projectID string) string {
	var row model.WorkspacePath
	err := db.DB.Select("path").
		Where("project_id = ? AND path LIKE ?", projectID, coverPathPrefix+"%").
		Order("CASE WHEN path LIKE 'thumbs/project-cover.%' THEN 0 ELSE 1 END, updated_at DESC").
		First(&row).Error
	if err != nil {
		return ""
	}
	return row.Path
}

// coverPathsOf 批量派生（列表页一次查询，避免 N+1）。
func coverPathsOf(projectIDs []string) map[string]string {
	out := make(map[string]string, len(projectIDs))
	if len(projectIDs) == 0 {
		return out
	}
	var rows []model.WorkspacePath
	if err := db.DB.Select("project_id, path, updated_at").
		Where("project_id IN ? AND path LIKE ?", projectIDs, coverPathPrefix+"%").
		Order("updated_at DESC").
		Find(&rows).Error; err != nil {
		return out
	}
	for _, row := range rows {
		if _, ok := out[row.ProjectID]; !ok {
			out[row.ProjectID] = row.Path
		}
	}
	// 固定名 `thumbs/project-cover.<ext>` 优先于历史裁剪产物 `thumbs/project-cover_*`。
	for _, row := range rows {
		if strings.HasPrefix(row.Path, coverPathPrefix+".") {
			out[row.ProjectID] = row.Path
		}
	}
	return out
}

type setCoverReq struct {
	Path string `json:"path"`
}

// setProjectCover POST /api/canvas/projects/:pid/cover
//
// 把画布工作区图片登记为项目封面：
// 源文件必须已在路径索引里带 blob（内容寻址，无需复制字节），
// 写入 `thumbs/project-cover.<ext>` 索引并同步 `cover_blob_id`。
func setProjectCover(c *gin.Context) {
	uid := c.GetUint64("user_id")
	p, err := loadProject(uid, c.Param("pid"), acl.CapEdit)
	if err != nil {
		failErr(c, err)
		return
	}
	var req setCoverReq
	if !jsonBody(c, &req) {
		return
	}
	rel, normErr := normalizeRel(req.Path)
	if normErr != nil || !strings.HasPrefix(rel, "assets/") {
		response.FailDef(c, errs.CanvasPathInvalid)
		return
	}

	// 源图必须是已入库的 blob：生成结果由任务内核写入路径索引，未入库说明还没落盘完成。
	items, listErr := blobService().ListPaths(c.Request.Context(), p.ID, rel, 1)
	if listErr != nil {
		failErr(c, listErr)
		return
	}
	if len(items) == 0 || items[0].Path != rel || items[0].BlobID == "" {
		response.FailDefMsg(c, errs.CanvasTaskNotFound, "图片尚未入库，请稍后重试")
		return
	}
	src := items[0]
	if src.Size > maxCoverSourceBytes {
		response.FailDef(c, errs.CanvasFileTooLarge)
		return
	}
	ext := strings.ToLower(filepath.Ext(rel))
	if _, ok := coverImageExts[ext]; !ok {
		response.FailDef(c, errs.CanvasFileTypeUnsupported)
		return
	}
	if !strings.HasPrefix(strings.ToLower(src.Mime), "image/") {
		response.FailDef(c, errs.CanvasFileTypeUnsupported)
		return
	}
	if ext == ".jpeg" {
		ext = ".jpg"
	}

	targetRel := coverPathPrefix + ext
	svc := blobService()
	// 先删旧封面索引（固定名会在 PutPath 里覆盖并递增版本）。
	if olds, err := svc.ListPaths(c.Request.Context(), p.ID, coverPathPrefix, 100); err == nil {
		for _, old := range olds {
			if old.Path == targetRel {
				continue
			}
			if delErr := svc.DeletePath(c.Request.Context(), p.ID, old.Path); delErr != nil {
				failErr(c, delErr)
				return
			}
		}
	}
	view, putErr := svc.PutPathSkipQuota(c.Request.Context(), p.ID, targetRel, "file", src.BlobID, uid, 0)
	if putErr != nil {
		failErr(c, putErr)
		return
	}
	if err := db.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&projectRow{}).Where("id = ?", p.ID).
			Update("cover_blob_id", src.BlobID).Error; err != nil {
			return err
		}
		if _, err := bumpRevision(tx, p.ID); err != nil {
			return err
		}
		_, err := events.Enqueue(tx, p.ID, "", events.EventProjectionChanged, map[string]any{
			"event": "cover_updated", "coverPath": targetRel, "coverBlobId": src.BlobID,
		})
		return err
	}); err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{
		"coverPath":   targetRel,
		"coverBlobId": view.BlobID,
		"aspectRatio": "3:4",
	})
}
