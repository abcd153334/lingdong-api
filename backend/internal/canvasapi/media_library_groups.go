package canvasapi

import (
	"context"
	"errors"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/pgerr"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/pkg/ulid"
)

// 素材分组（单层、可排序）：左栏的「自定义分组」。
//
// 三条约定：
//   - 全部读写按 user_id 收口，非本人一律 404（不泄露这个 id 是否存在）；
//   - 同用户重名 → 400：应用层先查、DB 唯一索引（23505）兜底，两条路都不得回 500；
//   - 删除分组只把素材的 group_id 置 NULL，**绝不删素材**；硬删，无墓碑。

// mediaGroupNameMaxRunes 与 `canvas_media_groups.name` 的 varchar(120) 一致。
const mediaGroupNameMaxRunes = 120

// mediaGroupWire 是分组的线形状（snake_case）。
//
// `count` 是该分组下**可读**素材数（永久素材恒计入，仅历史已过期存量排除）：一次查询带出，渲染层不再为每个分组各发一次列表请求。
type mediaGroupWire struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	SortOrder int    `json:"sort_order"`
	Count     int64  `json:"count"`
}

// mediaDeletedWire 是分组/标签删除的响应体。
type mediaDeletedWire struct {
	Deleted bool `json:"deleted"`
}

func mediaGroupWireOf(row model.CanvasMediaGroup) mediaGroupWire {
	return mediaGroupWire{ID: row.ID, Name: row.Name, SortOrder: row.SortOrder}
}

// mediaGroupCounts 一次查出各分组下的可读素材数（分组 id → 数量；永久素材恒计入，仅历史已过期存量排除）。
func mediaGroupCounts(ctx context.Context, uid uint64) (map[string]int64, error) {
	type countRow struct {
		GroupID *string `gorm:"column:group_id"`
		Cnt     int64   `gorm:"column:cnt"`
	}
	var rows []countRow
	if err := db.DB.WithContext(ctx).Table("canvas_media_items AS i").
		Joins("JOIN longterm_files f ON f.id = i.longterm_file_id").
		Where("i.user_id = ? AND f.expires_at > now()", uid).
		Select("i.group_id AS group_id, COUNT(*) AS cnt").
		Group("i.group_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, row := range rows {
		if row.GroupID == nil {
			continue // 未分组不在分组列表里，由列表接口的 total 承担
		}
		out[*row.GroupID] = row.Cnt
	}
	return out, nil
}

// mediaGroupList GET /media-library/groups
func mediaGroupList(c *gin.Context) {
	uid := c.GetUint64("user_id")
	ctx := c.Request.Context()
	var rows []model.CanvasMediaGroup
	if err := db.DB.WithContext(ctx).Where("user_id = ?", uid).
		Order("sort_order ASC, id ASC").Find(&rows).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	counts, err := mediaGroupCounts(ctx, uid)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	out := make([]mediaGroupWire, 0, len(rows))
	for _, row := range rows {
		wire := mediaGroupWireOf(row)
		wire.Count = counts[row.ID]
		out = append(out, wire)
	}
	response.OK(c, out)
}

// mediaGroupCreate POST /media-library/groups
//
// 新分组追加到末尾（`sort_order` = 当前用户最大值 + 1）。
func mediaGroupCreate(c *gin.Context) {
	uid := c.GetUint64("user_id")
	ctx := c.Request.Context()
	var body struct {
		Name string `json:"name"`
	}
	if !jsonBody(c, &body) {
		return
	}
	name, ok := normalizeMediaLabel(body.Name, mediaGroupNameMaxRunes)
	if !ok {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var dup int64
	if err := db.DB.WithContext(ctx).Model(&model.CanvasMediaGroup{}).
		Where("user_id = ? AND name = ?", uid, name).Count(&dup).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if dup > 0 {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var maxOrder int
	if err := db.DB.WithContext(ctx).Model(&model.CanvasMediaGroup{}).
		Where("user_id = ?", uid).Select("COALESCE(MAX(sort_order), 0)").Scan(&maxOrder).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	now := time.Now().UTC()
	row := model.CanvasMediaGroup{
		ID: ulid.New(), UserID: uid, Name: name, SortOrder: maxOrder + 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := db.DB.WithContext(ctx).Create(&row).Error; err != nil {
		// 并发下「先查再插」必然漏：唯一索引冲突必须映射成 400，不得 500。
		if pgerr.IsUnique(err) {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, mediaGroupWireOf(row))
}

// mediaGroupPatch PATCH /media-library/groups/:id
//
// `name?` / `sort_order?` 至少给一个（空 body = 400）；非本人 → 404；重名 → 400。
func mediaGroupPatch(c *gin.Context) {
	uid := c.GetUint64("user_id")
	ctx := c.Request.Context()
	var body struct {
		Name      *string `json:"name"`
		SortOrder *int    `json:"sort_order"`
	}
	if !jsonBody(c, &body) {
		return
	}
	if body.Name == nil && body.SortOrder == nil {
		response.FailDef(c, errs.InvalidParam)
		return
	}
	var row model.CanvasMediaGroup
	if err := db.DB.WithContext(ctx).Where("id = ? AND user_id = ?", c.Param("id"), uid).
		Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.FailDef(c, errs.NotFound)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}

	out := mediaGroupWireOf(row)
	updates := map[string]any{"updated_at": time.Now().UTC()}
	if body.Name != nil {
		name, ok := normalizeMediaLabel(*body.Name, mediaGroupNameMaxRunes)
		if !ok {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		var dup int64
		if err := db.DB.WithContext(ctx).Model(&model.CanvasMediaGroup{}).
			Where("user_id = ? AND name = ? AND id <> ?", uid, name, row.ID).Count(&dup).Error; err != nil {
			response.FailDef(c, errs.Internal)
			return
		}
		if dup > 0 {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		updates["name"] = name
		out.Name = name
	}
	if body.SortOrder != nil {
		updates["sort_order"] = *body.SortOrder
		out.SortOrder = *body.SortOrder
	}
	if err := db.DB.WithContext(ctx).Model(&model.CanvasMediaGroup{}).
		Where("id = ? AND user_id = ?", row.ID, uid).Updates(updates).Error; err != nil {
		if pgerr.IsUnique(err) {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, out)
}

// mediaGroupReorder POST /media-library/groups/reorder
//
// `ids` 必须**恰好**等于本人的全部分组集合（多 / 少 / 重复 / 含他人 id 一律 400）：
// 少传会让没被点到的分组保留旧序，多传会写到别人的行上。
// 在一个事务里按数组下标写 `sort_order`。
func mediaGroupReorder(c *gin.Context) {
	uid := c.GetUint64("user_id")
	ctx := c.Request.Context()
	var body struct {
		IDs []string `json:"ids"`
	}
	if !jsonBody(c, &body) {
		return
	}
	seen := make(map[string]struct{}, len(body.IDs))
	for _, id := range body.IDs {
		if _, dup := seen[id]; dup {
			response.FailDef(c, errs.InvalidParam)
			return
		}
		seen[id] = struct{}{}
	}
	owned, err := mediaOwnedCount(ctx, &model.CanvasMediaGroup{}, uid, body.IDs)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	var total int64
	if err := db.DB.WithContext(ctx).Model(&model.CanvasMediaGroup{}).
		Where("user_id = ?", uid).Count(&total).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	if owned != int64(len(body.IDs)) || owned != total {
		// 含他人/不存在的 id（owned 不足）与漏传（total 更大）同样 400：不泄露他人 id 是否存在。
		response.FailDef(c, errs.InvalidParam)
		return
	}

	now := time.Now().UTC()
	if err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for i, id := range body.IDs {
			if err := tx.Model(&model.CanvasMediaGroup{}).
				Where("id = ? AND user_id = ?", id, uid).
				Updates(map[string]any{"sort_order": i, "updated_at": now}).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		response.FailDef(c, errs.Internal)
		return
	}

	var rows []model.CanvasMediaGroup
	if err := db.DB.WithContext(ctx).Where("user_id = ?", uid).
		Order("sort_order ASC, id ASC").Find(&rows).Error; err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	out := make([]mediaGroupWire, 0, len(rows))
	for _, row := range rows {
		out = append(out, mediaGroupWireOf(row))
	}
	response.OK(c, out)
}

// mediaGroupDelete DELETE /media-library/groups/:id
//
// 事务里先把该分组下素材的 group_id 置 NULL（**不删素材**），再删分组行。
func mediaGroupDelete(c *gin.Context) {
	uid := c.GetUint64("user_id")
	ctx := c.Request.Context()
	var row model.CanvasMediaGroup
	if err := db.DB.WithContext(ctx).Where("id = ? AND user_id = ?", c.Param("id"), uid).
		Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			response.FailDef(c, errs.NotFound)
			return
		}
		response.FailDef(c, errs.Internal)
		return
	}
	now := time.Now().UTC()
	if err := db.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.CanvasMediaItem{}).
			Where("user_id = ? AND group_id = ?", uid, row.ID).
			Updates(map[string]any{"group_id": nil, "updated_at": now}).Error; err != nil {
			return err
		}
		return tx.Where("id = ? AND user_id = ?", row.ID, uid).
			Delete(&model.CanvasMediaGroup{}).Error
	}); err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, mediaDeletedWire{Deleted: true})
}
