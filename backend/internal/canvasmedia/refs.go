package canvasmedia

import (
	"context"
	"errors"
	"io"
	"strings"

	"gorm.io/gorm"

	"lingdong-api/internal/collab/blobs"
	"lingdong-api/internal/model"
)

// ErrRefTooLarge 表示参考素材超过单文件上限（与产物上限一致）。
var ErrRefTooLarge = errors.New("canvasmedia: 参考素材超过 512MB")

// ReadWorkspaceRef 读取画布工作区里的媒体素材（路径索引 → 不可变 blob）。
//
// 文本/JSON 不走这里：它们只在路径索引里，不参与上游参考。
func ReadWorkspaceRef(ctx context.Context, db *gorm.DB, userID uint64, projectID, rel string, maxBytes int64) ([]byte, string, error) {
	rel = strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
	if rel == "" {
		return nil, "", errors.New("canvasmedia: 参考素材路径为空")
	}
	var row model.WorkspacePath
	if err := db.WithContext(ctx).
		Where("project_id = ? AND path = ?", projectID, rel).
		First(&row).Error; err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(row.BlobID) == "" {
		return nil, "", errors.New("canvasmedia: 参考素材内容为空")
	}
	blob, body, size, err := blobs.NewService(db).Open(ctx, row.BlobID)
	if err != nil {
		return nil, "", err
	}
	defer body.Close()
	if maxBytes <= 0 {
		maxBytes = MaxArtifactBytes
	}
	if size > maxBytes {
		return nil, "", ErrRefTooLarge
	}
	raw, err := io.ReadAll(io.LimitReader(body, maxBytes))
	if err != nil {
		return nil, "", err
	}
	mime := blob.Mime
	if mime == "" {
		mime = "application/octet-stream"
	}
	return raw, mime, nil
}
