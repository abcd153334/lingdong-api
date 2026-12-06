package controller

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/upload"
)

// AdminUserStorage 处理 GET /api/admin/users/{id}/storage：用户长期存储用量（只读）。
//
// 与用户端 GET /api/user/storage/usage 共用 upload.LongTermUsageOf，禁止再写一套
// SUM/COUNT；否则「用户看到的已用」与「管理台看到的已用」迟早对不上。
func AdminUserStorage(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	usage, err := upload.LongTermUsageOf(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, upload.ErrNotFound) {
			response.FailDef(c, errs.NotFound)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{
		"user_id":         id,
		"enabled":         usage.Enabled,
		"group":           usage.Group,
		"quota_mb":        usage.QuotaMB,
		"retention_days":  usage.RetentionDays,
		"used_bytes":      usage.UsedBytes,
		"remaining_bytes": usage.RemainingBytes,
		"file_count":      usage.FileCount,
	})
}
