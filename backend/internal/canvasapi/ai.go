package canvasapi

import (
	"time"

	"github.com/gin-gonic/gin"

	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/errs"
	"lingdong-api/internal/pkg/response"
	"lingdong-api/internal/service/contract"
	"lingdong-api/internal/service/pricing"
)

// registerAIRoutes 挂载用户 AI 配置接口。
//
// 与 userdata.Register 一样，本函数会被 `/api/canvas`（Cookie+CSRF）与
// `/api/canvas-desktop`（Bearer 会话票）各调用一次，两条凭证面自动同契约。
//
// **自定义模型（BYOK）已整体清退**：厂商、密钥、自建模型、L2 声明式适配器、
// 接入助手全部移除。这里只保留云端契约与定价 —— 平台模型的唯一来源，双端都必须可用。
func registerAIRoutes(g *gin.RouterGroup) {
	g.GET("/ai/contract", getContract)
	g.GET("/ai/pricing", getPricing)
}

// getContract GET /ai/contract —— 云端模型契约视图（与桌面 contract.get 同形）。
func getContract(c *gin.Context) {
	snap, err := contract.Public(db.DB)
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, gin.H{
		"contract":  snap.Contract,
		"etag":      snap.Contract.ContractHash,
		"fetchedAt": time.Now().UnixMilli(),
		"stale":     false,
		"error":     "",
	})
}

// getPricing GET /ai/pricing —— 平台公开定价目录（与 /api/pricing 同源）。
func getPricing(c *gin.Context) {
	snap, err := pricing.Public("")
	if err != nil {
		response.FailDef(c, errs.Internal)
		return
	}
	response.OK(c, snap)
}
