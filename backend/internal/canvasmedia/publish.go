package canvasmedia

import (
	"bytes"
	"context"
	"strings"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/upload"
)

// PublishRef 把参考素材发布成平台公网直链（与桌面 `MediaPublisher.publishBuffer` 同通道）。
//
// 为什么不用 data URL：桌面云端链路是「临时上传 → 公网 URL → 上游抓取」，
// 换一种形态会让上游行为、体积上限、过期语义全部变化。
//
// base 由调用方从请求推导（`siteBase`）；keyID 用会话密钥，配额/日限与会话一致。
func PublishRef(ctx context.Context, userID, keyID uint64, base, filename string, data []byte) (string, error) {
	_, url, err := PublishRefRecord(ctx, userID, keyID, base, filename, data)
	return url, err
}

// PublishRefRecord 与 PublishRef 同源，额外返回上传记录，供调用方在地址不可达时回收孤儿记录。
func PublishRefRecord(ctx context.Context, userID, keyID uint64, base, filename string, data []byte) (*model.Upload, string, error) {
	if len(data) == 0 {
		return nil, "", upload.ErrNotFound
	}
	rec, err := upload.Create(ctx, upload.CreateInput{
		UserID:   userID,
		KeyID:    keyID,
		Filename: filename,
		Size:     int64(len(data)),
		Reader:   bytes.NewReader(data),
	})
	if err != nil {
		return nil, "", err
	}
	item := upload.View(rec, "", strings.TrimRight(base, "/"))
	return rec, item.URL, nil
}
