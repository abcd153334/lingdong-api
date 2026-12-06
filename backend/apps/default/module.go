// Package defaultapp 是默认内置应用（官网）的应用包。
//
// 目录名 default 必须与 apps.slug 一致；Go 包名不能用关键字 default，
// 因此包名写作 defaultapp，生成器用 import alias 引入。
package defaultapp

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/apps/default/controller"
	"lingdong-api/internal/appkit"
	"lingdong-api/internal/middleware"
)

type appModule struct{}

// New 返回默认应用模块实例。
func New() appkit.Module { return appModule{} }

func (appModule) Slug() string { return "default" }
func (appModule) Name() string { return "默认应用" }

func (appModule) AdminTabs() []appkit.AdminTab {
	return []appkit.AdminTab{
		{Key: "site", Label: "官网", Order: 20},
		// 运营配置的后端在核心应用路由（/api/admin/apps/:id/operations），
		// 这里只声明页签元数据，与 web/src/apps/default/index.tsx 保持一致。
		{Key: "operations", Label: "运营", Order: 30},
	}
}

func (appModule) RegisterPublic(rg *gin.RouterGroup) {
	rg.GET("/:slug/site", middleware.RateLimitPublic("apps.site"), controller.AppSitePublic)
	rg.HEAD("/:slug/site", middleware.RateLimitPublic("apps.site"), controller.AppSitePublic)
	rg.GET("/:slug/assets/:assetID", middleware.RateLimitPublic("apps.asset"), controller.AppAssetPublic)
	rg.HEAD("/:slug/assets/:assetID", middleware.RateLimitPublic("apps.asset"), controller.AppAssetPublic)
}

func (appModule) RegisterAdmin(rg *gin.RouterGroup) {
	rg.GET("/apps/:id/site", controller.AdminSiteGet)
	rg.PUT("/apps/:id/site", controller.AdminSiteSave)
	rg.POST("/apps/:id/site/assets", controller.AdminSiteAssetUpload)
}
