package canvasapi

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/collab/realtime"
	"lingdong-api/internal/middleware"
	"lingdong-api/internal/userdata"
	"lingdong-api/internal/worker"
)

// Register 把画布用户端接口挂到 `/api/canvas` 分组上。
//
// 调用方（router）必须已经挂好 `UserAuth()` 与 `CSRF()`：
// 画布的所有写操作都走 Cookie 会话，缺 CSRF 就是一条可被跨站触发的写入口。
func Register(g *gin.RouterGroup) {
	// 协作 outbox 分发器（幂等）：把通知/聊天/活动/任务事件推送到统一 WS。
	realtime.StartDefaultOutbox()
	// 统一任务内核派发/回收注入 worker：调度归 worker，执行归 canvasapi，避免包循环。
	worker.RegisterCanvasTaskHooks(KickCanvasTasks, ReapCanvasTasks)
	// ---- 项目 ----
	g.GET("/projects", listProjects)
	g.POST("/projects", createProject)
	g.GET("/projects/:pid", getProject)
	g.GET("/projects/:pid/model-policy", projectModelPolicy)
	g.PATCH("/projects/:pid", patchProject)
	g.POST("/projects/:pid/touch", touchProject)
	g.DELETE("/projects/:pid", deleteProject)
	g.POST("/projects/:pid/cover", setProjectCover)

	// ---- 团队协作（成员/角色/邀请/活动/成员生成策略）----
	g.GET("/projects/:pid/team", getTeamOverview)
	g.GET("/projects/:pid/team/members", listTeamMembers)
	g.PATCH("/projects/:pid/team/members/:uid", updateTeamMember)
	g.DELETE("/projects/:pid/team/members/:uid", removeTeamMember)
	g.POST("/projects/:pid/team/leave", leaveTeam)
	g.POST("/projects/:pid/team/transfer-owner", transferProjectOwner)
	g.PATCH("/projects/:pid/team/member-generation", updateMemberGeneration)
	g.GET("/projects/:pid/team/activity", listTeamActivity)
	g.POST("/projects/:pid/team/invitations/direct", middleware.RateLimitN(30, "canvas_invite_direct"), directInvite)
	g.POST("/projects/:pid/team/invitations/link", middleware.RateLimitN(30, "canvas_invite_link"), createLinkInvitation)
	g.GET("/projects/:pid/team/invitations", listInvitations)
	// 路径用独立前缀，避免与 direct/link 静态段同级出现 :id 通配段（gin 注册期 panic）。
	g.PATCH("/projects/:pid/team/invitation-entries/:id", updateInvitation)
	g.POST("/projects/:pid/team/invitation-entries/:id/revoke", revokeInvitation)
	g.POST("/projects/:pid/team/invitation-entries/:id/regenerate", regenerateInvitation)
	// 邀请链接公开流程（仍需登录；桌面 Bearer 面共用同一实现）。
	g.POST("/invitations/:token/preview", middleware.RateLimitN(60, "canvas_invite_preview"), previewInvitation)
	g.POST("/invitations/:token/accept", middleware.RateLimitN(30, "canvas_invite_accept"), acceptInvitation)

	// ---- 不可变 Blob / 路径索引 / 输出投影 ----
	g.POST("/projects/:pid/blobs", uploadProjectBlob)
	g.GET("/projects/:pid/blobs/:sha", getProjectBlob)
	g.PUT("/projects/:pid/paths", putProjectPath)
	g.DELETE("/projects/:pid/paths", deleteProjectPath)
	g.GET("/projects/:pid/paths", listProjectPaths)
	// 路径 → blob 内容出口（工作区二进制/<img>/<video> 统一走这里，支持 Range）。
	// 不能挂在 `/blobs/:sha` 同层：gin 不允许静态段与通配段同级。
	g.GET("/projects/:pid/paths/content", getProjectBlobByPath)
	g.GET("/projects/:pid/outputs", listProjectOutputs)

	// ---- 统一任务内核（canvas_tasks）----
	g.POST("/projects/:pid/nodes/:nodeId/generation-batches", createGenerationBatch)
	g.GET("/projects/:pid/tasks", listProjectTasks)
	g.GET("/projects/:pid/tasks/:id", getProjectTask)
	g.POST("/projects/:pid/tasks/:id/cancel", cancelProjectTask)
	// ---- 助手运行流（agent / previz 共用事件日志）----
	g.GET("/projects/:pid/runs/:runId/stream", runStreamGet)

	// ---- 实时连接票据（WS 升级端点注册在 router_canvas）----
	// ---- 协作文档只读快照（初始加载/离线缓存校准/导出）----
	g.GET("/projects/:pid/doc/snapshot", getProjectDocSnapshot)

	// ---- 通知 ----
	g.GET("/notifications", listNotifications)
	g.POST("/notifications/read-all", readAllNotifications)
	g.POST("/notifications/items/:id/read", readNotification)

	// ---- 项目聊天（与 LLM 对话 /projects/:pid/chat 完全分离）----
	g.GET("/projects/:pid/project-chat/messages", listChatMessages)
	g.POST("/projects/:pid/project-chat/messages", middleware.RateLimitN(120, "canvas_chat_send"), sendChatMessage)
	g.POST("/projects/:pid/project-chat/read", markChatRead)
	g.POST("/projects/:pid/project-chat/messages/:id/recall", recallChatMessage)
	g.DELETE("/projects/:pid/project-chat/messages/:id", deleteChatMessage)

	// ---- 运行时能力（UI 与服务端门禁共用）----
	g.GET("/host-capabilities", getHostCapabilities)

	// ---- 用户数据（设置域 + 插件状态，双端同步）----
	// 挂在同一 Register 上：`/api/canvas` 与 `/api/canvas-desktop` 自动各有一份，
	// 凭证面不同但契约完全一致。
	userdata.Register(g)
	// 画布助手长期记忆（每用户一份 Markdown，双端与 worker 共用同一存储）。
	registerAssistantMemoryRoutes(g)

	// ---- 用户 AI 配置（供应商/模型/路由/密钥/声明式适配器）----
	// 同样两面各一份；密钥只写、视图只回 hasApiKey。
	registerAIRoutes(g)

	// ---- 用户级素材库（双端）----
	// 同一层既有静态段（remove）也有通配段（:id）：gin v1.10.0 的 addChild 保证通配子节点
	// 留在末尾，两种注册顺序都不 panic（注册期测试见 media_library_test.go）。
	registerMediaLibrary(g)

	// ---- 生成类（依赖 worker；未部署时显式 503）----
	// LLM 对话：只走平台云端 relay；事件经 WS `user:{uid}:stream` 增量。
	g.POST("/projects/:pid/chat", chat)
	g.POST("/projects/:pid/chat/:requestId/cancel", cancelChat)
	g.POST("/projects/:pid/editor/transcriptions", editorTranscriptions)
	g.POST("/editor/transcriptions", editorTranscriptionsUser)
	// 云端结构化音频标注（桌面/Web 共用）：项目工作区路径提交、用户级任务查询与取消。
	g.POST("/projects/:pid/audio-captions", audioCaptionCreateProject)
	g.POST("/audio-captions", audioCaptionCreateUser)
	g.GET("/audio-captions/:taskId", audioCaptionGet)
	g.POST("/audio-captions/:taskId/cancel", audioCaptionCancel)
	g.POST("/projects/:pid/ffmpeg/execute", ffmpegExecute)
	g.GET("/projects/:pid/ffmpeg/:requestId", ffmpegStatus)
	g.POST("/projects/:pid/ffmpeg/:requestId/cancel", ffmpegCancel)

	// ---- 本地模型作业（服务端执行节点执行；桌面仍走本机）----
	// 提交走独立限流桶：权重推理是 CPU 重活，不能让它和画布的普通小请求抢同一个桶。
	localModels := g.Group("/projects/:pid/local-models")
	localModels.GET("", localModelStatus)
	localModels.POST("/jobs", middleware.RateLimitN(30, "canvas_local_models"), localModelJobSubmit)
	localModels.GET("/jobs/:requestId", localModelJobGet)
	localModels.POST("/jobs/:requestId/cancel", localModelJobCancel)

	// ---- 助手 ----
	agent := g.Group("/projects/:pid/agent")
	agent.POST("/conversations", agentConversationCreate)
	agent.GET("/conversations", agentConversationList)
	agent.GET("/conversations/:file", agentConversationGet)
	agent.GET("/conversations/:file/state", agentConversationState)
	agent.PATCH("/conversations/:file", agentConversationRename)
	agent.DELETE("/conversations/:file", agentConversationRemove)
	agent.POST("/run", agentRun)
	agent.POST("/stop", agentStop)
	agent.POST("/command", agentCommand)
	agent.POST("/queue", agentQueue)
	agent.POST("/steer", agentSteer)
	agent.POST("/edit-queued", agentEditQueued)
	agent.POST("/delete-queued", agentDeleteQueued)
	agent.POST("/answer", agentAnswer)
	agent.POST("/canvas-result", agentCanvasResult)
	agent.GET("/pending-calls", agentPendingCalls)
	agent.POST("/messages/delete", agentDeleteMessage)
	agent.POST("/branch", agentBranch)
	agent.GET("/skills", agentSkills)
	agent.POST("/mention", agentMention)

	// ---- 白模预演 ----
	// runId 一律走请求体：同一层不混用静态段与通配段（与 api-contract 记录一致）。
	previz := g.Group("/projects/:pid/previz")
	previz.POST("/run", previzRun)
	previz.POST("/stop", previzStop)
	previz.POST("/steer", previzSteer)
	previz.POST("/tool-result", previzToolResult)
	previz.POST("/answer", previzAnswer)
	previz.POST("/host-context", previzHostContext)
	previz.GET("/skills", previzSkills)
	previz.POST("/read-skill", previzReadSkill)
	previz.GET("/pending-calls", previzPendingCalls)
	// 与统一运行流接口同源别名（白模 v2 协议契约）。
	previz.GET("/runs/:runId", runStreamGet)

	// ---- 智能体 / 技能 / 插件 ----
	g.GET("/agent", listAgents)
	g.GET("/agent/:id", getAgent)
	g.PUT("/agent/:id", saveAgent)
	g.DELETE("/agent/:id", removeAgent)
	g.GET("/skills", listSkills)
	g.GET("/skills/:slug/files", listSkillFiles)
	g.GET("/skills/:slug/file", readSkillFile)

	// ---- 从工作区发布作品（服务端打包；封面/视频仍由客户端上传）----
	// 独立小桶：打包会读整个工作区并写临时 zip，不能吃画布组的 3000 次/分钟。
	g.POST("/projects/:pid/works/package", middleware.RateLimitN(10, "works_package"), packageWorkFromWorkspace)

	// ---- 灵感作品拉取到云端（下载项目包 → 解包写工作区/媒体；持久化 work→project 去重映射）----
	// 独立小桶：下载/解压/写 blob 都是重活，不能吃画布组的普通请求配额。
	g.POST("/works/:workId/import", middleware.RateLimitN(10, workImportRateName), importWorkToCloud)
}

// RegisterAdmin 把「云项目」管理接口挂到已鉴权的 `/api/admin` 分组上。
func RegisterAdmin(g *gin.RouterGroup) {
	g.GET("/apps/:id/projects", adminListProjects)
	g.GET("/apps/:id/projects/stats", adminProjectStats)
	g.GET("/apps/:id/projects/:pid", adminGetProject)
	g.PATCH("/apps/:id/projects/:pid/status", adminSetProjectStatus)
	g.DELETE("/apps/:id/projects/:pid", adminDeleteProject)
	// 本地模型权重：平台级资源，安装记录、启停、安装/上传/卸载只在管理面（并写审计）。
	g.GET("/apps/:id/local-models", adminLocalModels)
	g.PATCH("/apps/:id/local-models/:modelId", adminSetLocalModelEnabled)
	g.POST("/apps/:id/local-models/:modelId/install", adminInstallLocalModel)
	g.POST("/apps/:id/local-models/:modelId/upload", adminUploadLocalModel)
	g.DELETE("/apps/:id/local-models/:modelId", adminUninstallLocalModel)
}
