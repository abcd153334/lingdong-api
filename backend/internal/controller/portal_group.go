package controller

import (
	"errors"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"lingdong-api/internal/db"
	"lingdong-api/internal/model"
	"lingdong-api/internal/pkg/authcookie"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/grouptier"
)

// PortalGroupProgress 处理 GET /api/portal/group-progress。
//
// 只返回 grouptier.Progress 严格结构：当前分组、当前折扣、累计实付、
// 下一档与各档门槛。**不下发其它分组的折扣**（与 /api/pricing 裁剪同一口径）。
func PortalGroupProgress(c *gin.Context) {
	var u model.User
	if err := db.DB.First(&u, c.GetUint64("user_id")).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// 会话还在但用户已被删除：与 /portal/me 一样按会话失效处理。
			authcookie.Clear(c)
			response.FailDef(c, errs.SessionExpired)
			return
		}
		respondErr(c, err)
		return
	}
	p, err := grouptier.BuildProgress(c.Request.Context(), db.DB, &u)
	if err != nil {
		respondErr(c, err)
		return
	}
	response.OK(c, p)
}
