package controller

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/audit"
	"lingdong-api/internal/service/grouptier"
)

// AdminGroupRecompute 处理 POST /api/admin/group-tiers/recompute。
//
// 支付/退款链路里的自动套档是 best-effort（失败不回滚资金），这里提供唯一的
// 人工修复入口：逐用户按当前累计重新套档，手动锁定的用户跳过。
func AdminGroupRecompute(c *gin.Context) {
	s, err := grouptier.RecomputeAll(c.Request.Context(), db.DB)
	if err != nil {
		respondErr(c, err)
		return
	}
	audit.RecordOrWarn(db.DB, c.GetUint64("user_id"), audit.ActionConfigUpdate,
		"config", "group_tiers", s)
	response.OK(c, s)
}
