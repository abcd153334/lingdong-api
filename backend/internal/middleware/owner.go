package middleware

import (
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
)

// ownerCache 缓存「谁是 owner」，避免每次写操作都查一次用户表。
//
// 30 秒的过期时间是刻意的：owner 极少变更，但**变更后必须尽快生效** ——
// 缓存太久会出现"已经转让了，前任还能更新"的窗口。
var ownerCache struct {
	mu  sync.Mutex
	id  uint64
	at  time.Time
	ttl time.Duration
}

func init() { ownerCache.ttl = 30 * time.Second }

// currentOwnerID 返回 owner 的用户 ID（0 = 没有 owner，视为任何人都不许更新）。
//
// 兜底规则：若库里一个 owner 都没有（迁移没跑/被手工删掉），退化为"最早的管理员"，
// 而不是"所有人放行"。默认拒绝是这条闸门的正确失败方向。
func currentOwnerID() uint64 {
	ownerCache.mu.Lock()
	defer ownerCache.mu.Unlock()
	if !ownerCache.at.IsZero() && time.Since(ownerCache.at) < ownerCache.ttl {
		return ownerCache.id
	}
	var u model.User
	err := db.DB.Select("id").Where("is_owner AND deleted_at IS NULL").Order("id").Limit(1).First(&u).Error
	if err != nil {
		var fallback model.User
		if e := db.DB.Select("id").Where("role = 0 AND deleted_at IS NULL").Order("id").Limit(1).First(&fallback).Error; e == nil {
			u = fallback
		} else {
			u = model.User{}
		}
	}
	ownerCache.id, ownerCache.at = u.ID, time.Now()
	return ownerCache.id
}

// InvalidateOwnerCache 在转让 owner 之后调用，让下一次请求立刻看到新值。
func InvalidateOwnerCache() {
	ownerCache.mu.Lock()
	ownerCache.at = time.Time{}
	ownerCache.mu.Unlock()
}

// OwnerOnly 只放行站点所有者。
//
// 用在"在宿主机上执行代码"这类端点（一键更新的 prepare/apply/discard 等）：
// 它们的能力等价于拿到服务器 shell，不能与"改用户分组"同档。
//
// 失败方向必须是拒绝：拿不到 owner 时 currentOwnerID 返回 0，
// 而 user_id 不可能是 0，于是所有人都被挡住 —— 宁可更新不可用，
// 也不要在身份不明时让任何人替换生产代码。
func OwnerOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		uid := c.GetUint64("user_id")
		if uid == 0 || uid != currentOwnerID() {
			response.FailDefMsg(c, errs.Forbidden, "只有站点所有者可以执行更新操作")
			c.Abort()
			return
		}
		c.Next()
	}
}
