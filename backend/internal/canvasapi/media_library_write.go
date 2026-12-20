package canvasapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
	"lingdong-api/internal/pkg/uploadcfg"
	"lingdong-api/internal/service/upload"
)

// mediaLibraryUpload POST /media-library（multipart）
//
// `file` 段的 filename 必须带后缀：类型白名单、单文件上限、魔数校验与并发闸全部由
// `upload.CreateLongTerm`（`uploadcfg`）唯一判定，这里不再写第二份。
// **不去重**：同一文件重复上传会再存一份对象。
func mediaLibraryUpload(c *gin.Context) {
	uid := c.GetUint64("user_id")
	ctx := c.Request.Context()
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, uploadcfg.RequestCapCached())
	fh, formErr := c.FormFile("file")
	if formErr != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(formErr, &tooLarge) {
			response.FailDef(c, errs.CanvasFileTooLarge)
			return
		}
		response.FailDef(c, errs.InvalidParam)
		return
	}

	// 入参校验必须在建对象之前做完：否则「参数不合法」也要先写一份对象再回滚。
	origin := strings.TrimSpace(c.PostForm("origin"))
	if origin == "" {
		origin = mediaOriginUpload
	}
	if !mediaOriginValid(origin) {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	name := strings.TrimSpace(c.PostForm("name"))
	if name == "" {
		name = fh.Filename
	}
	name, nameOK := normalizeMediaName(name)
	if !nameOK {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var groupID *string
	if raw := strings.TrimSpace(c.PostForm("group_id")); raw != "" {
		owned, err := mediaOwnedCount(ctx, &model.CanvasMediaGroup{}, uid, []string{raw})
		if err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
		if owned != 1 {
			// 他人分组与不存在的分组同样 400：不泄露他人分组是否存在。
			response.FailDef(c, errs.InvalidParam)
			return
		}
		groupID = &raw
	}

	f, openErr := fh.Open()
	if openErr != nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	defer f.Close()

	rec, createErr := upload.CreateLongTerm(ctx, upload.CreateInput{
		UserID:   uid,
		Filename: fh.Filename,
		Size:     fh.Size,
		Reader:   f,
	})
	if createErr != nil {
		if errors.Is(createErr, upload.ErrConcurrency) {
			c.Header("Retry-After", "1")
		}
		response.FailDef(c, uploadErrDef(createErr))
		return
	}

	now := time.Now().UTC()
	row := model.CanvasMediaItem{
		ID:             ulid.New(),
		UserID:         uid,
		GroupID:        groupID,
		Type:           mediaTypeOf(rec.Filename),
		Name:           name,
		LongTermFileID: rec.ID,
		Origin:         origin,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return tx.Create(&row).Error
	}); err != nil {
		// 素材行建不出来就不能留孤儿对象：立刻回滚长期文件；回滚失败登记待清理，由 worker 真删。
		if derr := upload.DeleteLongTermForce(ctx, rec.ID, upload.Scope{UserID: uid}); derr != nil &&
			!errors.Is(derr, upload.ErrNotFound) {
			logger.L().Error("素材库上传回滚长期文件失败（已登记待清理）",
				zap.String("longterm_file_id", rec.ID), zap.Error(derr))
			if perr := db.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).
				Create(&model.CanvasMediaPendingDelete{
					LongTermFileID: rec.ID, UserID: uid, CreatedAt: time.Now().UTC(),
				}).Error; perr != nil {
				logger.L().Error("素材库上传回滚登记待清理失败",
					zap.String("longterm_file_id", rec.ID), zap.Error(perr))
			}
		}
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, mediaItemWire{
		ID: row.ID, Type: row.Type, Mime: rec.ContentType, Name: row.Name,
		SizeBytes: rec.SizeBytes, GroupID: row.GroupID,
		CreatedAt: row.CreatedAt, ExpiresAt: rec.ExpiresAt,
	})
}

// mediaLibraryPatch PATCH /media-library/:id
//
// `group_id` 显式 `null` = 移出分组（必须与「不传」区分开，故用 RawMessage 判定）。
// 已到期/不存在 → 404。
func mediaLibraryPatch(c *gin.Context) {
	uid := c.GetUint64("user_id")
	ctx := c.Request.Context()
	var body struct {
		Name    *string         `json:"name"`
		GroupID json.RawMessage `json:"group_id"`
	}
	if !jsonBody(c, &body) {
		return
	}
	row, err := loadMediaItem(ctx, uid, c.Param("id"))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.FailDef(c, errs.NotFound)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}

	updates := map[string]any{}
	if body.Name != nil {
		name, ok := normalizeMediaName(*body.Name)
		if !ok {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		updates["name"] = name
	}
	if raw := bytes.TrimSpace(body.GroupID); len(raw) > 0 {
		if string(raw) == "null" {
			updates["group_id"] = nil
		} else {
			var groupID string
			if err := json.Unmarshal(raw, &groupID); err != nil || groupID == "" {
				response.FailDef(c, errs.InvalidParam)
				return
			}
			owned, err := mediaOwnedCount(ctx, &model.CanvasMediaGroup{}, uid, []string{groupID})
			if err != nil {
				response.FailDef(c, errs.Internal)
				return
			}
			if owned != 1 {
				response.FailDef(c, errs.InvalidParam)
				return
			}
			updates["group_id"] = groupID
		}
	}

	if len(updates) > 0 {
		if err := db.DB.WithContext(ctx).Model(&model.CanvasMediaItem{}).
			Where("id = ? AND user_id = ?", row.ID, uid).
			Updates(updates).Error; err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
	}

	updated, err := loadMediaItem(ctx, uid, row.ID)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, updated.toWire())
}

// mediaLibraryRemove POST /media-library/remove
//
// 批量**硬删**（无回收站）：删素材行 + 删对象 + 删 `longterm_files` 行。
// 逐条结果且顺序与入参一致；不存在按幂等成功处理。
func mediaLibraryRemove(c *gin.Context) {
	uid := c.GetUint64("user_id")
	var body struct {
		IDs []string `json:"ids"`
	}
	if !jsonBody(c, &body) {
		return
	}
	if len(body.IDs) > mediaMaxBatchIDs {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	ctx := c.Request.Context()
	/*
	 * 逐条并发（上限 6）：每条删除要打三次存储请求（CheckBucket + Delete + Head），
	 * 串行删 200 条就是 600 次往返；结果按入参下标回填，顺序与语义不变。
	 */
	results := make([]mediaOpResultWire, len(body.IDs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, mediaRemoveConcurrency)
	for index, id := range body.IDs {
		wg.Add(1)
		go func(index int, id string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[index] = mediaRemoveOne(ctx, uid, id)
		}(index, id)
	}
	wg.Wait()
	response.OK(c, mediaOpResultsWire{Results: results})
}

// mediaRemoveOne 删除单条素材。
//
// 「成功」的定义是**存储里已经什么都没有**：只有对象与长期文件行都确认删除，才删素材行并回 OK。
// 任何一步失败都保留素材行并回报错误码（用户可重试），同时把长期文件登记进
// `canvas_media_pending_deletes`，由 `CanvasMediaPendingDeleteJob` 反复真删直到收敛——
// 这条登记同时覆盖「对象已删、行删除失败」的半删态，避免出现任何任务都回收不到的残留。
func mediaRemoveOne(ctx context.Context, uid uint64, id string) mediaOpResultWire {
	res := mediaOpResultWire{ID: id, OK: true}
	var row model.CanvasMediaItem
	if err := db.DB.WithContext(ctx).Where("id = ? AND user_id = ?", id, uid).
		Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return res // 幂等：已不存在
		}
		logger.L().Warn("素材库删除读取记录失败", zap.String("item_id", id), zap.Error(err))
		res.OK, res.Error = false, errs.Internal.Code
		return res
	}

	// 先登记再删：登记与删除之间崩溃也不会丢掉清理线索。
	if err := registerPendingDelete(ctx, uid, row.LongTermFileID); err != nil {
		logger.L().Warn("素材库删除登记待清理失败", zap.String("item_id", id), zap.Error(err))
		res.OK, res.Error = false, errs.Internal.Code
		return res
	}

	// ErrNotFound = 长期文件行已不在（到期清理已删）：对象与行都没了，按成功继续。
	if err := upload.DeleteLongTermForce(ctx, row.LongTermFileID, upload.Scope{UserID: uid}); err != nil &&
		!errors.Is(err, upload.ErrNotFound) {
		logger.L().Warn("素材库删除长期文件失败（记录保留，已登记待清理）",
			zap.String("item_id", id), zap.String("longterm_file_id", row.LongTermFileID),
			zap.Error(err))
		res.OK, res.Error = false, uploadErrDef(err).Code
		return res
	}

	if err := finishMediaRemove(ctx, uid, row.ID, row.LongTermFileID); err != nil {
		logger.L().Warn("素材库删除收尾失败", zap.String("item_id", id), zap.Error(err))
		res.OK, res.Error = false, errs.Internal.Code
		return res
	}
	return res
}

// registerPendingDelete 登记待清理（幂等，重复登记不报错）。
func registerPendingDelete(ctx context.Context, uid uint64, longTermFileID string) error {
	return db.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).
		Create(&model.CanvasMediaPendingDelete{
			LongTermFileID: longTermFileID, UserID: uid, CreatedAt: time.Now().UTC(),
		}).Error
}

// finishMediaRemove 在存储确认删净后删素材行与待清理登记（同一事务）。
func finishMediaRemove(ctx context.Context, uid uint64, itemID, longTermFileID string) error {
	return db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if itemID != "" {
			if err := tx.Where("id = ? AND user_id = ?", itemID, uid).
				Delete(&model.CanvasMediaItem{}).Error; err != nil {
				return err
			}
		}
		return tx.Delete(&model.CanvasMediaPendingDelete{}, "longterm_file_id = ?", longTermFileID).Error
	})
}
