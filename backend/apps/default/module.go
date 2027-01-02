// Package defaultapp 是默认内置应用（应用后台、插件分发、分享作品）的应用包。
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
		// 运营配置的后端在核心应用路由（/api/admin/apps/:id/operations），
		// 这里只声明页签元数据，与 web/src/apps/default/index.tsx 保持一致。
		{Key: "operations", Label: "运营", Order: 30},
	}
}

func (appModule) RegisterPublic(rg *gin.RouterGroup) {
	rg.GET("/:slug/plugin-catalog", middleware.RateLimitPublic("apps.plugin_catalog"), controller.AppPluginCatalog)
	rg.HEAD("/:slug/plugin-catalog", middleware.RateLimitPublic("apps.plugin_catalog"), controller.AppPluginCatalog)
	rg.GET("/:slug/assets/:assetID", middleware.RateLimitPublic("apps.asset"), controller.AppAssetPublic)
	rg.HEAD("/:slug/assets/:assetID", middleware.RateLimitPublic("apps.asset"), controller.AppAssetPublic)

	// 作品分享的公开读（审核通过后才可见）。
	// 静态段 meta 必须先于 :wid 注册（gin 静态优先，但顺序写坏会静默 404）。
	rg.GET("/:slug/works/meta", middleware.RateLimitPublic("apps.works_meta"), controller.WorksMeta)
	rg.GET("/:slug/works", middleware.RateLimitPublic("apps.works_list"), controller.WorksList)
	rg.GET("/:slug/works/:wid", middleware.RateLimitPublic("apps.works_detail"), controller.WorksDetail)
	rg.GET("/:slug/works/:wid/assets/cover", middleware.RateLimitPublic("apps.works_asset_cover"), controller.WorksCoverAsset)
	rg.HEAD("/:slug/works/:wid/assets/cover", middleware.RateLimitPublic("apps.works_asset_cover"), controller.WorksCoverAsset)
	rg.GET("/:slug/works/:wid/assets/video", middleware.RateLimitPublic("apps.works_asset_video"), controller.WorksVideoAsset)
	rg.HEAD("/:slug/works/:wid/assets/video", middleware.RateLimitPublic("apps.works_asset_video"), controller.WorksVideoAsset)
	rg.GET("/:slug/works/:wid/download", middleware.RateLimitPublic("apps.works_download"), controller.WorksDownload)
	rg.HEAD("/:slug/works/:wid/download", middleware.RateLimitPublic("apps.works_download"), controller.WorksDownload)
}

// RegisterUserRead 注册「我的分享」：分组上已先挂 UserTokenOrCookieAuth（Bearer 优先，回落 Cookie 会话），
// ScopeGuard 才能读到 user_id。
func (appModule) RegisterUserRead(rg *gin.RouterGroup) {
	rg.GET("/:slug/works/mine", controller.WorksMine)
}

// RegisterUserWrite 注册分享写面：分组上已先挂 SessionTokenOrCookieAuth（Bearer 仅会话票，
// 或回落 Cookie 会话）+ CSRFForCookie（只校验 Cookie 面的写请求）。
func (appModule) RegisterUserWrite(rg *gin.RouterGroup) {
	rg.POST("/:slug/works", middleware.RateLimitN(30, "works_write"), controller.WorksCreate)
	rg.PUT("/:slug/works/:wid/assets/cover", middleware.RateLimitN(10, "works_upload"), controller.WorksPutCover)
	rg.PUT("/:slug/works/:wid/assets/video", middleware.RateLimitN(10, "works_upload"), controller.WorksPutVideo)
	rg.PUT("/:slug/works/:wid/assets/project", middleware.RateLimitN(10, "works_upload"), controller.WorksPutProject)
	rg.POST("/:slug/works/:wid/submit", middleware.RateLimitN(30, "works_write"), controller.WorksSubmit)
	rg.DELETE("/:slug/works/:wid", middleware.RateLimitN(30, "works_write"), controller.WorksDelete)
}

// RegisterUserUpload 注册分片上传会话路由：独立分组，不与 30 次/分钟的写接口共桶。
// 鉴权由分组中间件完成（SessionTokenOrCookieAuth + CSRFForCookie + ScopeGuard）。
func (appModule) RegisterUserUpload(rg *gin.RouterGroup) {
	// 分片上传会话（桌面大文件上传：单片失败/断线可在会话内续传）。
	rg.POST("/:slug/works/:wid/assets/:kind/upload-sessions", middleware.RateLimitN(60, "works_upload_session"), controller.WorksCreateUploadSession)
	rg.GET("/:slug/works/:wid/assets/:kind/upload-sessions/:sid", middleware.RateLimitN(240, "works_upload_session_get"), controller.WorksGetUploadSession)
	rg.PUT("/:slug/works/:wid/assets/:kind/upload-sessions/:sid/chunks/:index", middleware.RateLimitN(600, "works_upload_chunk"), controller.WorksPutUploadChunk)
	rg.POST("/:slug/works/:wid/assets/:kind/upload-sessions/:sid/complete", middleware.RateLimitN(60, "works_upload_complete"), controller.WorksCompleteUploadSession)
}

// RegisterCanvas 注册画布用户面的插件分发接口。
//
// 这是可选接口：router 对模块做类型断言后同时挂到 `/api/canvas` 与
// `/api/canvas-desktop`。插件包体属于应用内容，因此放在应用模块而不是核心 canvasapi。
func (appModule) RegisterCanvas(rg *gin.RouterGroup) {
	controller.RegisterCanvasPlugins(rg)
}

func (appModule) RegisterAdmin(rg *gin.RouterGroup) {
	rg.POST("/apps/:id/content-assets", controller.AdminContentAssetUpload)
	rg.GET("/apps/:id/content-packages", controller.AdminContentPluginList)
	rg.POST("/apps/:id/content-packages", controller.AdminContentPluginCreate)
	rg.POST("/apps/:id/content-packages/groups/:kind/:slug/versions", controller.AdminContentPluginCreateVersion)
	rg.PUT("/apps/:id/content-packages/groups/:kind/:slug", controller.AdminContentPluginUpdateGroup)
	rg.DELETE("/apps/:id/content-packages/groups/:kind/:slug", controller.AdminContentPluginDeleteGroup)
	rg.PATCH("/apps/:id/content-packages/versions/:pid/status", controller.AdminContentPluginVersionStatus)
	rg.DELETE("/apps/:id/content-packages/versions/:pid", controller.AdminContentPluginVersionDelete)

	// 工具 runner 诊断（仅管理员）：路径含 `/canvas-plugin-tools`，不碰已下线的 `/plugins` 前缀。
	rg.POST("/canvas-plugin-tools/:kind/:id/call", controller.AdminCanvasPluginToolCall)

	// 分享作品管理（应用管理弹窗的「分享作品」页签）。
	rg.GET("/apps/:id/works", controller.AdminWorkList)
	rg.GET("/apps/:id/works/:wid", controller.AdminWorkDetail)
	// 审核预览资产：公开面只放行 approved，审核要看 pending/rejected/offline，
	// 必须走管理端会话鉴权的独立读路径（<img>/<video> 自带 Cookie，GET 免 CSRF）。
	rg.GET("/apps/:id/works/:wid/assets/cover", controller.AdminWorkCoverAsset)
	rg.HEAD("/apps/:id/works/:wid/assets/cover", controller.AdminWorkCoverAsset)
	rg.GET("/apps/:id/works/:wid/assets/video", controller.AdminWorkVideoAsset)
	rg.HEAD("/apps/:id/works/:wid/assets/video", controller.AdminWorkVideoAsset)
	rg.PATCH("/apps/:id/works/:wid/status", controller.AdminWorkStatus)
	rg.DELETE("/apps/:id/works/:wid", controller.AdminWorkDelete)
}
