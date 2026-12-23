package controller

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/pagination"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/sorting"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/upload"
)

// LongTermFileUpload 处理 POST /api/user/storage/files：长期存储上传。
func LongTermFileUpload(c *gin.Context) {
	uid := c.GetUint64("user_id")
	if uid == 0 {
		response.FailDef(c, errs.Unauthorized)
		return
	}
	// 与临时上传同一个请求体门；单文件上限由 uploadcfg 按后缀判定。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, uploadcfg.RequestCapCached())
	fh, err := c.FormFile("file")
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			response.FailDef(c, errs.FileTooLarge)
			return
		}
		response.FailDef(c, errs.FileMissing)
		return
	}
	f, err := fh.Open()
	if err != nil {
		response.FailDef(c, errs.FileMissing)
		return
	}
	defer f.Close()

	in := upload.CreateInput{UserID: uid, Filename: fh.Filename, Size: fh.Size, Reader: f}
	var keyName string
	if kid, _, hosted := keyScopeOf(c); hosted {
		in.KeyID = kid
		if v, ok := c.Get("api_key_record"); ok {
			if k, _ := v.(*model.APIKey); k != nil {
				keyName = k.Name
			}
		}
	}
	rec, err := upload.CreateLongTerm(c.Request.Context(), in)
	if err != nil {
		if errors.Is(err, upload.ErrConcurrency) {
			c.Header("Retry-After", "1")
		}
		response.FailDef(c, uploadFailDefOf(err))
		return
	}
	response.OK(c, upload.LongTermView(rec, keyName, siteBase(c)))
}

// LongTermFileList 处理 GET /api/user/storage/files：当前用户长期文件列表。
func LongTermFileList(c *gin.Context) {
	uid := c.GetUint64("user_id")
	p, err := pagination.Parse(c)
	if err != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	keyID, ok := optionalUintQuery(c, "key_id")
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	sortOrd, ok := sorting.Query(c, fileSortColumns)
	if !ok {
		return
	}
	// 托管密钥只能看到本 KEY 传的文件。
	if kid, _, hosted := keyScopeOf(c); hosted {
		keyID = kid
	}
	items, total, err := upload.ListLongTerm(c.Request.Context(), upload.ListFilter{
		UserID: uid, KeyID: keyID, Offset: p.Offset(), Limit: p.Limit(),
		OrderBy: sortOrd.ClauseOr("created_at DESC, id DESC"),
	}, siteBase(c))
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, pagination.New(items, total, p))
}

// LongTermFileGet 处理 GET /api/user/storage/files/:id：单个长期文件元信息。
func LongTermFileGet(c *gin.Context) {
	scope := upload.Scope{UserID: c.GetUint64("user_id")}
	if kid, _, hosted := keyScopeOf(c); hosted {
		scope.KeyID = &kid
	}
	item, err := upload.GetLongTerm(c.Request.Context(), strings.TrimSpace(c.Param("id")), scope, siteBase(c))
	if err != nil {
		response.FailDef(c, uploadFailDefOf(err))
		return
	}
	response.OK(c, item)
}

// LongTermFileDelete 处理 DELETE /api/user/storage/files/:id：删除对象并释放容量。
func LongTermFileDelete(c *gin.Context) {
	scope := upload.Scope{UserID: c.GetUint64("user_id")}
	if kid, _, hosted := keyScopeOf(c); hosted {
		scope.KeyID = &kid
	}
	if err := upload.DeleteLongTerm(c.Request.Context(), strings.TrimSpace(c.Param("id")), scope); err != nil {
		response.FailDef(c, uploadFailDefOf(err))
		return
	}
	c.Status(http.StatusNoContent)
}

// LongTermFileUsage 处理 GET /api/user/storage/usage：账号级长期存储配额与用量。
func LongTermFileUsage(c *gin.Context) {
	usage, err := upload.LongTermUsageOf(c.Request.Context(), c.GetUint64("user_id"))
	if err != nil {
		response.FailDef(c, uploadFailDefOf(err))
		return
	}
	response.OK(c, usage)
}

// LongTermFileDirect 处理 /sf/{id}/{safe_name} 直链（无鉴权，URL 本身即凭证）。
func LongTermFileDirect(c *gin.Context) {
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		response.FailDef(c, errs.FileExpired)
		return
	}
	if !allowBucket(c.ClientIP(), "sf", directRateLimitPerMin) {
		c.Header("Retry-After", "60")
		response.FailDef(c, errs.RateLimited)
		return
	}
	start, length, ranged := parseRangeHeader(c.GetHeader("Range"))
	id := directIDForPrefix(c.Request.URL.Path, "/sf/")
	// 一律由平台代理读取（含云后端）：每次访问都先校验 expires_at，
	// 不向客户端下发云存储的永久公开地址，避免清理延迟期间文件仍可直读。
	var d *upload.LongTermDirect
	var err error
	if ranged {
		d, err = upload.OpenLongTermDirect(c.Request.Context(), id, start, length, true)
	} else {
		d, err = upload.OpenLongTermDirect(c.Request.Context(), id, 0, 0, false)
	}
	if err != nil {
		response.FailDef(c, uploadFailDefOf(err))
		return
	}
	defer d.Body.Close()
	if ranged && d.Total > 0 && start >= d.Total {
		c.Header("Content-Range", "bytes */"+strconv.FormatInt(d.Total, 10))
		response.FailDef(c, errs.RangeNotSatisfiable)
		return
	}
	if d.File != nil {
		c.Set("download_filename", d.File.SafeName)
	}
	if c.Request.Method == http.MethodHead {
		c.Header("Accept-Ranges", "bytes")
		if d.File.ContentType != "" {
			c.Header("Content-Type", d.File.ContentType)
		}
		if d.Size > 0 {
			c.Header("Content-Length", strconv.FormatInt(d.Size, 10))
		}
		c.Header("X-Content-Type-Options", "nosniff")
		c.Status(http.StatusOK)
		return
	}
	writeArtifact(c, d.Body, d.Size, d.File.ContentType, start, d.Total, ranged)
}
