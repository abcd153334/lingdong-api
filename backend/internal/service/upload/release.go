package upload

import (
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"lingdong-api/internal/model"
)

// 长期文件回收入口：在调用方事务内登记待清理的长期文件（删除失败由 worker 重试）。

// pendingDeleteMaxRunes 与 worker 侧列宽一致（255）。
const pendingDeleteMaxRunes = 240

// RegisterPendingDelete 登记单个长期文件待清理（日报/聊天附件失败补偿与素材删除共用）。
func RegisterPendingDelete(tx *gorm.DB, userID uint64, id string) error {
	return RegisterPendingDeletes(tx, userID, []string{id})
}

// RegisterPendingDeletes 在事务内登记待清理的长期文件。
//
// ON CONFLICT DO NOTHING：同一文件可能被多条路径引用，重复登记不应报错。
func RegisterPendingDeletes(tx *gorm.DB, userID uint64, ids []string) error {
	uniq := uniqNonEmpty(ids)
	if len(uniq) == 0 {
		return nil
	}
	rows := make([]model.CanvasMediaPendingDelete, 0, len(uniq))
	now := time.Now()
	for _, id := range uniq {
		rows = append(rows, model.CanvasMediaPendingDelete{
			LongTermFileID: id,
			UserID:         userID,
			CreatedAt:      now,
		})
	}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error
}

// uniqNonEmpty 去重并丢弃空串，保持首次出现顺序。
func uniqNonEmpty(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
