package storageusage

import (
	"gorm.io/gorm"

	"lingdong-api/internal/collab/events"
)

// EnqueueUsageChanged 在事务内入队用户存储用量失效事件（已去重）。
//
// 客户端收到 storage 帧后只重取权威 GET 用量，不消费事件数值。
func EnqueueUsageChanged(tx *gorm.DB, userID uint64) error {
	return events.EnqueueStorageUsageChanged(tx, userID)
}
