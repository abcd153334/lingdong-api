package canvasapi

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/upload"
)

const (
	// mediaArchiveMaxItems 单次打包素材数量上限，防止超长 URL 与临时文件被滥用。
	mediaArchiveMaxItems = 100
	// mediaArchiveMaxBytes 单次打包原始字节总量上限。
	mediaArchiveMaxBytes = 2 << 30
)

type mediaArchiveRow struct {
	ID             string `gorm:"column:id"`
	Name           string `gorm:"column:name"`
	LongTermFileID string `gorm:"column:longterm_file_id"`
	SizeBytes      int64  `gorm:"column:size_bytes"`
}

// mediaLibraryArchive GET /media-library/archive?ids=id1,id2
//
// 批量下载的唯一出口：把所选素材在服务端打成 zip 后一次响应，
// 避免浏览器跨域批量触发多次自动下载被拦截（只成功最后一个）。
// 支持 Bearer 与媒体票据 mt（供浏览器原生 anchor 下载），只读当前用户可读素材（永久素材恒可读，仅历史已过期存量排除）。
func mediaLibraryArchive(c *gin.Context) {
	ids, ok := parseMediaArchiveIDs(c)
	if !ok {
		return
	}
	uid := c.GetUint64("user_id")
	ctx := c.Request.Context()

	var rows []mediaArchiveRow
	if err := db.DB.WithContext(ctx).
		Table("canvas_media_items AS i").
		Joins("JOIN longterm_files AS f ON f.id = i.longterm_file_id").
		Where("i.user_id = ? AND i.id IN ? AND f.expires_at > ?", uid, ids, time.Now().UTC()).
		Select("i.id AS id, i.name AS name, i.longterm_file_id AS longterm_file_id, f.size_bytes AS size_bytes").
		Find(&rows).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if len(rows) != len(ids) {
		// 素材缺失或已到期：与单文件 content 端点一致按不存在处理，避免泄露他人素材。
		response.FailDef(c, errs.NotFound)
		return
	}
	byID := make(map[string]mediaArchiveRow, len(rows))
	var totalBytes int64
	for _, row := range rows {
		byID[row.ID] = row
		totalBytes += row.SizeBytes
	}
	if totalBytes > mediaArchiveMaxBytes {
		response.FailDef(c, errs.FileTooLarge.WithMessage("批量打包文件超过大小上限"))
		return
	}

	pkg, err := buildMediaArchive(ctx, ids, byID)
	if err != nil {
		response.FailDef(c, uploadErrDef(err))
		return
	}
	defer pkg.cleanup()

	fileName := fmt.Sprintf("media-%s.zip", time.Now().Format("20060102-150405"))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "private, no-store")
	c.Header("Content-Type", "application/zip")
	if cd := mime.FormatMediaType("attachment", map[string]string{"filename": fileName}); cd != "" {
		c.Header("Content-Disposition", cd)
	} else {
		c.Header("Content-Disposition", "attachment")
	}
	c.Header("Content-Length", strconv.FormatInt(pkg.size, 10))
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, pkg.file)
}

type mediaArchivePackage struct {
	file *os.File
	path string
	size int64
}

func (p *mediaArchivePackage) cleanup() {
	if p == nil {
		return
	}
	if p.file != nil {
		_ = p.file.Close()
	}
	if p.path != "" {
		_ = os.Remove(p.path)
	}
}

// buildMediaArchive 按请求顺序把素材写入临时 zip（媒体文件不二次压缩，直接 Store）。
// 全部写入成功后才返回，调用方据此保证失败时尚未向客户端发送任何字节。
func buildMediaArchive(ctx context.Context, ids []string, byID map[string]mediaArchiveRow) (*mediaArchivePackage, error) {
	tmp, err := os.CreateTemp("", "media-archive-*.zip")
	if err != nil {
		return nil, err
	}
	pkg := &mediaArchivePackage{file: tmp, path: tmp.Name()}
	fail := func(cause error) (*mediaArchivePackage, error) {
		pkg.cleanup()
		return nil, cause
	}

	zw := zip.NewWriter(tmp)
	used := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		row := byID[id]
		d, openErr := upload.OpenLongTermDirect(ctx, row.LongTermFileID, 0, 0, false)
		if openErr != nil {
			_ = zw.Close()
			return fail(openErr)
		}
		w, createErr := zw.CreateHeader(&zip.FileHeader{
			Name:     archiveEntryName(row.Name, used),
			Method:   zip.Store,
			Modified: time.Now(),
		})
		if createErr != nil {
			_ = d.Body.Close()
			_ = zw.Close()
			return fail(createErr)
		}
		_, copyErr := io.Copy(w, d.Body)
		_ = d.Body.Close()
		if copyErr != nil {
			_ = zw.Close()
			logger.L().Warn("素材批量打包复制失败",
				zap.String("media_id", id), zap.String("longterm_file_id", row.LongTermFileID), zap.Error(copyErr))
			return fail(copyErr)
		}
	}
	if closeErr := zw.Close(); closeErr != nil {
		return fail(closeErr)
	}
	info, statErr := tmp.Stat()
	if statErr != nil {
		return fail(statErr)
	}
	pkg.size = info.Size()
	if _, seekErr := tmp.Seek(0, io.SeekStart); seekErr != nil {
		return fail(seekErr)
	}
	return pkg, nil
}

// parseMediaArchiveIDs 解析并去重 ids；非法/空/超上限返回 false 并已写响应。
func parseMediaArchiveIDs(c *gin.Context) ([]string, bool) {
	seen := make(map[string]struct{})
	ids := make([]string, 0)
	for _, raw := range c.QueryArray("ids") {
		for _, part := range strings.Split(raw, ",") {
			id := strings.TrimSpace(part)
			if id == "" {
				continue
			}
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 || len(ids) > mediaArchiveMaxItems {
		response.FailDef(c, errs.InvalidParam)
		return nil, false
	}
	return ids, true
}

// archiveEntryName 生成安全的 zip 条目名并对重名编号，防止路径穿越与覆盖。
func archiveEntryName(raw string, used map[string]struct{}) string {
	name := strings.TrimSpace(path.Base(strings.ReplaceAll(raw, "\\", "/")))
	if name == "" || name == "." || name == ".." || name == "/" {
		name = "file"
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for n := 1; ; n++ {
		candidate := name
		if n > 1 {
			candidate = fmt.Sprintf("%s (%d)%s", stem, n, ext)
		}
		if _, exists := used[candidate]; !exists {
			used[candidate] = struct{}{}
			return candidate
		}
	}
}
