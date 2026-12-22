package router

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/appregistry"
	"lingdong-api/internal/canvasapi"
	"lingdong-api/internal/collab/protocol"
	"lingdong-api/internal/collab/realtime"
	"lingdong-api/internal/middleware"
)

// mountCanvas 注册画布 Web 端 API：
//
//	/api/canvas/**        用户端（Cookie 会话 + CSRF）
//	/api/admin/apps/:id/projects  管理台「云项目」
//
// Web 静态产物已独立部署（app.example.com），服务端不再内嵌 /canvas/ 静态页。
//
// 画布组**挂在 engine 上而不是 `/api` 组**：Gin 的子组会继承父组中间件，
// 挂在 `api` 下会连 `/api` 组的 60rpm（按 IP + 路由模板）一起继承——
// 画布一次编辑会产生大量小请求（读画布、读素材、自动保存、事件流），
// 60rpm 会让正常打开画布就大面积 429。这里给独立桶 3000 次/分钟（按用户计数）；
// 实时票据单独 300 次/分钟；生成类端点在 worker 侧另有并发闸。
func mountCanvas(r *gin.Engine, admin *gin.RouterGroup) {
	// 统一实时 WebSocket（单连接多通道）：鉴权靠一次性 ticket + Origin，不走 Cookie/CSRF。
	r.GET(protocol.RealtimePath, gin.WrapF(realtime.UpgradeHTTP))
	r.GET(protocol.RealtimeDesktopPath, gin.WrapF(realtime.UpgradeHTTP))

	canvas := r.Group("/api/canvas",
		middleware.Audit(),
		middleware.UserAuth(),
		middleware.CSRF(),
		middleware.RateLimitN(3000, "canvas"),
	)
	canvasapi.Register(canvas)
	// 实时票据单独计数：画布业务请求配额耗尽时不能连带阻断 WS 重连/补差。
	canvasTicket := r.Group("/api/canvas",
		middleware.Audit(),
		middleware.UserAuth(),
		middleware.CSRF(),
		middleware.RateLimitN(300, "canvas_ticket"),
	)
	canvasTicket.POST("/realtime/ticket", canvasapi.IssueRealtimeTicket)
	canvasapi.RegisterAdmin(admin)

	// 顶部 LLM 对话（Web）：用户级、非项目作用域；与画布 chat 共用内容块构建。
	chat := r.Group("/api/chat",
		middleware.Audit(),
		middleware.UserAuth(),
		middleware.CSRF(),
		middleware.RateLimitN(120, "chat"),
	)
	canvasapi.RegisterUserChat(chat)

	// 桌面通道：**同一套 handler，不同的凭证面**。
	//
	// 桌面主进程只有 Bearer 会话票（`lds_`），没有 Cookie；而 `/api/canvas` 挂的是
	// Cookie+CSRF。把鉴权改成「二选一」的混合中间件，等于把两条安全路径写进同一个
	// 函数（仓库里 `/api/portal/*` 与 `/api/user/*` 就是刻意分开的两个面，理由相同）。
	// 因此这里复用同一份 `Register`，只换前缀与鉴权链；CSRF 不适用（无 Cookie）。
	desktop := r.Group("/api/canvas-desktop",
		middleware.Audit(),
		middleware.UserTokenAuth(),
		middleware.RateLimitN(3000, "canvas_desktop"),
	)
	canvasapi.Register(desktop)
	desktopTicket := r.Group("/api/canvas-desktop",
		middleware.Audit(),
		middleware.UserTokenAuth(),
		middleware.RateLimitN(300, "canvas_desktop_ticket"),
	)
	desktopTicket.POST("/realtime/ticket", canvasapi.IssueRealtimeTicket)

	// 执行节点专用：OpenAI 兼容对话入口（run token 鉴权）。
	// 与用户面分开：令牌把 uid/pid/run/entry 钉死，越权面比 Cookie 更窄。
	llm := r.Group("/api/canvas-llm",
		middleware.Audit(),
		canvasapi.CanvasRunTokenAuth(),
		middleware.RateLimitN(600, "canvas_llm"),
	)
	canvasapi.RegisterLLMGateway(llm)

	// 执行节点内部通道：注册/领单/续租/收尾/停机。仅内网可达（部署不对外暴露）。
	internal := r.Group("/internal/canvas",
		middleware.Audit(),
		canvasapi.WorkerAuth(),
	)
	canvasapi.RegisterWorkerChannel(internal)

	// 应用模块可选挂载画布插件分发（默认应用提供 `RegisterCanvas`）。
	// 两个凭证面各注册一次：Web Cookie 面与桌面 Bearer 面共用同一份实现。
	for _, module := range appregistry.Modules() {
		register, ok := module.(interface {
			RegisterCanvas(*gin.RouterGroup)
		})
		if !ok {
			continue
		}
		register.RegisterCanvas(canvas)
		register.RegisterCanvas(desktop)
	}

}
