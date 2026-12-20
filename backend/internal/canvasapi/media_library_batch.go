package canvasapi

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/pkg/response"
)

// 素材批量元数据操作：移动分组（标签能力已整体移除）。
//
// 三条约定：
//   - 请求级校验（非法 op、缺 ids、缺目标键、目标不属于本人）一律 400，且不泄露他人 id 是否存在；
//   - 逐条按 (id, user_id) 判定归属：不属于本人或不存在只标记这一条，**不中断其他条目**，
//     结果顺序与入参一致（去重前）；
//   - 只动元数据：**不触碰长期存储、不校验到期**（列表/详情已按到期过滤）。
const mediaBatchOpMove = "move"

// mediaLibraryBatch POST /media-library/batch
func mediaLibraryBatch(c *gin.Context) {
	uid := c.GetUint64("user_id")
	ctx := c.Request.Context()
	var body struct {
		Op      string          `json:"op"`
		IDs     []string        `json:"ids"`
		GroupID json.RawMessage `json:"group_id"`
	}
	if !jsonBody(c, &body) {
		return
	}
	if body.IDs == nil || len(body.IDs) > mediaMaxBatchIDs {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if body.Op != mediaBatchOpMove {
		response.FailDef(c, errs.InvalidParam)
		return
	}

	var groupID *string
	// move 必须显式给 group_id：null = 移出分组，与「不传」严格区分（用 RawMessage 判定）。
	raw := bytes.TrimSpace(body.GroupID)
	if len(raw) == 0 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	if string(raw) != "null" {
		var id string
		if err := json.Unmarshal(raw, &id); err != nil || id == "" {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		owned, err := mediaOwnedCount(ctx, &model.CanvasMediaGroup{}, uid, []string{id})
		if err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
		if owned != 1 {
			// 他人分组与不存在的分组同样 400：不泄露他人 id 是否存在。
			response.FailDef(c, errs.InvalidParam)
			return
		}
		groupID = &id
	}

	// 一次取回本人拥有的素材 id（禁止逐条查）：批量只动元数据，不 join 长期存储、不校验到期。
	var ownedIDs []string
	if err := db.DB.WithContext(ctx).Model(&model.CanvasMediaItem{}).
		Where("user_id = ? AND id IN ?", uid, body.IDs).Pluck("id", &ownedIDs).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	owned := make(map[string]struct{}, len(ownedIDs))
	for _, id := range ownedIDs {
		owned[id] = struct{}{}
	}

	results := make([]mediaOpResultWire, 0, len(body.IDs))
	for _, id := range body.IDs {
		if _, ok := owned[id]; !ok {
			results = append(results, mediaOpResultWire{ID: id, OK: false, Error: errs.NotFound.Code})
			continue
		}
		results = append(results, mediaBatchOne(ctx, uid, id, groupID))
	}
	response.OK(c, mediaOpResultsWire{Results: results})
}

// mediaBatchOne 对单条素材执行批量操作；失败只影响这一条，不中断其余条目。
func mediaBatchOne(ctx context.Context, uid uint64, id string, groupID *string) mediaOpResultWire {
	res := mediaOpResultWire{ID: id, OK: true}
	now := time.Now().UTC()
	err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var group any
		if groupID != nil {
			group = *groupID
		}
		return tx.Model(&model.CanvasMediaItem{}).
			Where("id = ? AND user_id = ?", id, uid).
			Updates(map[string]any{"group_id": group, "updated_at": now}).Error
	})
	if err != nil {
		logger.L().Warn("素材库批量操作失败",
			zap.String("item_id", id), zap.String("op", mediaBatchOpMove), zap.Error(err))
		res.OK, res.Error = false, errs.Internal.Code
	}
	return res
}
