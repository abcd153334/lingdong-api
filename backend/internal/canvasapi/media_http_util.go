package canvasapi

import (
	"errors"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/storageusage"
	"lingdong-api/internal/service/upload"
)

// uploadErrDef 把上传错误映射为画布错误码。
func uploadErrDef(err error) errs.Def {
	switch {
	case errors.Is(err, upload.ErrLongTermQuotaExceeded):
		return errs.CanvasStorageQuota
	case errors.Is(err, upload.ErrLongTermStorageDisabled):
		return errs.StorageDisabled
	case errors.Is(err, upload.ErrLongTermInUse):
		return errs.StorageFileInUse
	case errors.Is(err, upload.ErrTypeUnsupported):
		return errs.CanvasFileTypeUnsupported
	case errors.Is(err, upload.ErrTooLarge):
		return errs.CanvasFileTooLarge
	case errors.Is(err, upload.ErrExpired), errors.Is(err, upload.ErrNotFound):
		return errs.CanvasAssetExpired
	case errors.Is(err, upload.ErrStorageUnavailable), errors.Is(err, upload.ErrStorageGone):
		return errs.StorageUnavailable
	case errors.Is(err, upload.ErrConcurrency):
		return errs.FileConcurrency // 429 + Retry-After
	case errors.Is(err, upload.ErrDailyLimit):
		return errs.FileDailyLimit
	case errors.Is(err, upload.ErrStorageFull):
		return errs.FileStorageFull
	case errors.Is(err, upload.ErrStorageNotConfigured):
		return errs.StorageNotConfigured
	case errors.Is(err, upload.ErrStorageVersioned):
		return errs.StorageNotConfigured
	case errors.Is(err, upload.ErrDisabled):
		return errs.FileDisabled
	case errors.Is(err, upload.ErrMissing):
		return errs.FileMissing
	case errors.Is(err, upload.ErrEmpty):
		return errs.FileEmpty
	default:
		return errs.Internal
	}
}

// failUploadErrCanvas 输出上传域错误：配额/来源占用用动态文案，其余沿用 Def。
func failUploadErrCanvas(c *gin.Context, err error) {
	def := uploadErrDef(err)
	switch {
	case errors.Is(err, upload.ErrLongTermQuotaExceeded):
		response.FailDefMsg(c, def, storageusage.FormatQuotaMessage(err, 0))
	case errors.Is(err, upload.ErrLongTermInUse):
		msg := def.Message
		if err != nil && err.Error() != "" {
			msg = err.Error()
		}
		response.FailDefMsg(c, def, msg)
	default:
		if err != nil && def.Code == errs.CodeInternal {
			logger.L().Error("素材库上传失败（未映射错误）", zap.Error(err))
		}
		response.FailDef(c, def)
	}
}

// assetETagMatches 解析 If-None-Match 列表（支持 W/ 弱校验与 *）。
func assetETagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		tag := strings.TrimSpace(part)
		if tag == "*" {
			return true
		}
		if strings.TrimPrefix(tag, "W/") == etag {
			return true
		}
	}
	return false
}

func contentRange(start, size, total int64) string {
	end := start + size - 1
	if size <= 0 || end >= total {
		end = total - 1
	}
	return "bytes " + strconv.FormatInt(start, 10) + "-" + strconv.FormatInt(end, 10) + "/" + strconv.FormatInt(total, 10)
}

// parseRange 解析单段 `bytes=start-end`；多段/非法一律按整文件返回。
func parseRange(raw string) (start, length int64, ok bool) {
	raw = strings.TrimSpace(raw)
	if len(raw) < 7 || !strings.EqualFold(raw[:6], "bytes=") {
		return 0, 0, false
	}
	spec := strings.TrimSpace(raw[6:])
	if spec == "" || strings.Contains(spec, ",") {
		return 0, 0, false
	}
	idx := strings.IndexByte(spec, '-')
	if idx < 0 {
		return 0, 0, false
	}
	startRaw := strings.TrimSpace(spec[:idx])
	endRaw := strings.TrimSpace(spec[idx+1:])
	if startRaw == "" {
		return 0, 0, false
	}
	s, err := strconv.ParseInt(startRaw, 10, 64)
	if err != nil || s < 0 {
		return 0, 0, false
	}
	if endRaw == "" {
		return s, 0, true
	}
	e, err := strconv.ParseInt(endRaw, 10, 64)
	if err != nil || e < s {
		return 0, 0, false
	}
	return s, e - s + 1, true
}
