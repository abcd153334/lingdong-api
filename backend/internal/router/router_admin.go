// Package router 注册 HTTP 路由分组（step-00 §6.1）。
package router

import (
	"github.com/gin-gonic/gin"

	"lingdong-api/internal/appregistry"
	"lingdong-api/internal/controller"
	"lingdong-api/internal/middleware"
	_ "lingdong-api/internal/relay/adapters" // 注册内置渠道适配器（openai 等）
)

func mountAdmin(api *gin.RouterGroup) *gin.RouterGroup {
	// 管理面端点（会话 Cookie + role=0 + CSRF 双提交）
	//
	// 同上：管理台的写操作比门户更危险（改价目、改渠道、退款、重置他人密码），
	// CSRF 只挂组上，不给单个端点「记得加/忘了加」的机会。
	admin := api.Group("/admin", middleware.AdminAuth(), middleware.CSRF())
	// 系统健康（Worker 运行态 + 插件执行位置）。原先挂在匿名 /api/health 上，
	// 属于内部拓扑，只能给管理员看。
	admin.GET("/system/health", controller.AdminHealth)
	// 版本与一键更新。check 是 POST：它会真的出站抓一次清单，
	// 放在 GET 上等于让"刷新页面"变成对第三方站点的周期性请求。
	admin.GET("/system/release", controller.AdminReleaseGet)
	admin.POST("/system/release/check", controller.AdminReleaseCheck)
	// 两段式：先 prepare（下载+校验，结束在 staged），再 apply（备份+切换+体检）。
	// /update 是 oneshot 兼容入口，v2.4.0 删除。
	admin.POST("/system/release/prepare", middleware.OwnerOnly(), controller.AdminReleasePrepare)
	admin.POST("/system/release/apply", middleware.OwnerOnly(), controller.AdminReleaseApply)
	admin.POST("/system/release/discard", middleware.OwnerOnly(), controller.AdminReleaseDiscard)
	admin.POST("/system/release/update", middleware.OwnerOnly(), controller.AdminReleaseUpdate)
	admin.GET("/system/release/update/current", controller.AdminReleaseCurrent)
	admin.POST("/system/release/update/cancel", middleware.OwnerOnly(), controller.AdminReleaseCancel)
	admin.GET("/users", controller.AdminListUsers)
	admin.POST("/users/:id/quota", controller.AdminAdjustQuota)
	admin.PATCH("/users/:id", controller.AdminUpdateUser)
	// 转让站点所有者（唯一闸门：一键更新等"能改动宿主机"的能力）。
	admin.POST("/users/:id/owner", middleware.OwnerOnly(), controller.AdminTransferOwner)
	// 管理员重置用户密码（救人通道：用户邮箱不可用时的唯一出路）。
	// 会踢掉该用户全部会话，所以挂在 CSRF 保护下并要求审计。
	admin.POST("/users/:id/password-reset", controller.AdminResetUserPassword)
	// 用户详情抽屉（S17）：余额流水与密钥列表（只读；密钥不回显明文）
	admin.GET("/users/:id/transactions", controller.AdminUserTransactions)
	admin.GET("/users/:id/keys", controller.AdminUserKeys)
	admin.GET("/users/:id/storage", controller.AdminUserStorage)
	// KEY 兜底启停（含托管密钥解锁）：status=2 的托管密钥唯一来源是管理员动作，
	// 这里是它的唯一恢复通道；写管理审计 + 用户侧 by_admin 安全事件。
	admin.PATCH("/keys/:id/status", controller.AdminKeyStatus)

	// 接入应用（对外 API 的归属主体）。没有删除端点：应用被密钥与订单引用，
	// 下线用 PATCH status=2（只拦新签发，已签发密钥仍可用）。
	admin.GET("/apps", controller.AdminAppList)
	// 应用选择器的轻量选项（只回 id/slug/name/status，不跑卡片那套聚合）。
	// 静态段与 /apps/:id/* 同级是受支持的（gin 把静态子节点插在通配符之前），
	// 但顺序写坏会让 /apps/:id/* 静默 404，故 router 包有真的发请求的回归用例。
	admin.GET("/apps/options", controller.AdminAppOptions)
	admin.POST("/apps", controller.AdminAppCreate)
	admin.PUT("/apps/:id", controller.AdminAppUpdate)
	admin.PATCH("/apps/:id/status", controller.AdminAppStatus)
	admin.GET("/apps/:id/keys", controller.AdminAppKeys)
	// 运营配置（当前为自定义本地模型策略）。与品牌/公告一样属于应用级后台，
	// 但写操作会改变终端用户的可用权限，因此单独端点与独立审计动作。
	admin.GET("/apps/:id/operations", controller.AdminAppOperationsGet)
	admin.PUT("/apps/:id/operations", controller.AdminAppOperationsUpdate)

	// 应用级后台：品牌 / 统计 / 公告 / 版本 / 维护。
	//
	// 与 PATCH /apps/:id/status 的分工：status 只拦新签发，maintenance 只拦存量
	// 流量（/v1 503）。两者不联动 —— 一次点击不该同时完成"断新接入"与"断在线流量"。
	//
	// 品牌与统计**分开**：品牌页签只需 1 条 SQL 就能回填表单，不该为它算一次
	// 7 日聚合；概览四格（消费/充值/密钥/用户）由列表接口随卡片下发，弹窗复用。
	admin.GET("/apps/:id/brand", controller.AdminAppBrandGet)
	admin.PUT("/apps/:id/brand", controller.AdminAppBrandUpdate)
	// 协议/关于正文：独立端点避免品牌全量保存携带大文本；key 白名单在服务层校验。
	admin.GET("/apps/:id/brand/docs/:key", controller.AdminAppBrandDocGet)
	admin.PUT("/apps/:id/brand/docs/:key", controller.AdminAppBrandDocUpdate)
	admin.DELETE("/apps/:id/brand/docs/:key", controller.AdminAppBrandDocReset)
	admin.GET("/apps/:id/stats", controller.AdminAppStats)
	admin.PATCH("/apps/:id/maintenance", controller.AdminAppMaintenance)

	admin.GET("/apps/:id/notices", controller.AdminAppNoticeList)
	admin.POST("/apps/:id/notices", controller.AdminAppNoticeCreate)
	admin.PUT("/apps/:id/notices/:nid", controller.AdminAppNoticeUpdate)
	admin.PATCH("/apps/:id/notices/:nid/status", controller.AdminAppNoticeStatus)
	admin.DELETE("/apps/:id/notices/:nid", controller.AdminAppNoticeDelete)

	admin.GET("/apps/:id/ads", controller.AdminAppAdList)
	admin.GET("/apps/:id/ads/trash", controller.AdminAppAdTrashList)
	admin.POST("/apps/:id/ads", controller.AdminAppAdCreate)
	admin.POST("/apps/:id/ads/:aid/restore", controller.AdminAppAdRestore)
	admin.PUT("/apps/:id/ads/:aid", controller.AdminAppAdUpdate)
	admin.PATCH("/apps/:id/ads/:aid/status", controller.AdminAppAdStatus)
	admin.DELETE("/apps/:id/ads/:aid", controller.AdminAppAdDelete)

	admin.GET("/apps/:id/releases", controller.AdminAppReleaseList)
	admin.POST("/apps/:id/releases", controller.AdminAppReleaseCreate)
	admin.PUT("/apps/:id/releases/:rid", controller.AdminAppReleaseUpdate)
	admin.PATCH("/apps/:id/releases/:rid/status", controller.AdminAppReleaseStatus)
	admin.DELETE("/apps/:id/releases/:rid", controller.AdminAppReleaseDelete)

	// 应用包的管理面：模块在已挂管理员鉴权的组上注册自己的页签后端。
	// 放在核心应用路由之后、其它管理路由之前，保持 `/apps/:id/*` 的语义连续。
	for _, m := range appregistry.Modules() {
		m.RegisterAdmin(admin)
	}

	// 开放接口手册（只读）。**不放公开文档站**：它有应用清单与权限模型的完整语义，
	// 而接入方是平台逐个拉进来的应用，不是任意访客。
	// 响应缓存指令是 private（见 writeAdminDocsJSON），public 会让代理把管理台内容
	// 缓存后发给未授权请求。
	admin.GET("/api-docs", controller.AdminAPIDocsCatalog)
	admin.GET("/api-docs/openapi.json", controller.AdminAPIDocsOpenAPI)
	admin.GET("/api-docs/markdown", controller.AdminAPIDocsMarkdown)
	// Swagger UI：只注册 catch-all，`/ui/` 自身由 handler 兜（见 AdminAPIDocsUIAsset）。
	// 同一 OpenAPI 的第二种渲染器，给习惯 Swagger 的接入方直接试调用。
	admin.GET("/api-docs/ui/*asset", controller.AdminAPIDocsUIAsset)

	// 模型目录与供应商分组（价目变更后失效定价缓存）
	admin.GET("/models", controller.ListAdminModels)
	// 能力规则入口：管理员配置完整规则，服务端机械编译契约。
	admin.GET("/model-capabilities/:model", controller.AdminGetModelCapabilities)
	admin.PUT("/model-capabilities/:model", controller.AdminSaveModelCapabilities)
	admin.GET("/model-fields", controller.AdminModelFields)
	admin.POST("/models", controller.CreateAdminModel)
	admin.PUT("/models/:id", controller.UpdateAdminModel)
	admin.PATCH("/models/:id", controller.ToggleAdminModel)
	admin.DELETE("/models/:id", controller.DeleteAdminModel)
	// 绑定面板：整组读 + 整组写（唯一写入口）。单条路由已随 BindDialog 删除收敛。
	admin.GET("/models/:id/bindings", controller.GetModelBindings)
	admin.PUT("/models/:id/bindings", controller.ApplyModelBindings)
	admin.GET("/vendors", controller.ListAdminVendors)
	admin.POST("/vendors", controller.CreateAdminVendor)
	admin.PUT("/vendors/:id", controller.UpdateAdminVendor)
	admin.DELETE("/vendors/:id", controller.DeleteAdminVendor)
	// 图标：列表（内置图库 + 最近上传）与上传。
	// 没有删除端点 —— 图标被 models/vendors/channels 的 icon 列引用，
	// 删掉会让这些实体静默退回首字占位（见 model/icon.go）。
	admin.GET("/icons", controller.ListAdminIcons)
	admin.POST("/icons", controller.UploadAdminIcon)
	// 上游参考价查询（只读）：模型编辑弹窗里的「上游参考价」面板用它。
	// 上游只保留这一条：全量差异预览那条链路没有任何回填通道（看完只能手抄），
	// 已连同它的来源登记端点一起删除，不要在原路径上"补回来"。
	admin.GET("/upstream/search", controller.SearchUpstream)

	// 文档工作台（v7）：节点 → 接口 → 字段/响应/示例。
	//
	// 与下面那批 v6 编辑面暂时并存（v6 的表与 handler 在下一批迁移里删除）：
	// v7 只认 doc_nodes / doc_endpoints 这套内容表，写入口全部落到 docdocs。
	// 路径段刻意用 `/docs/nodes/*` 与 v6 的 `/docs/groups/*`、`/docs/endpoints/*` 分开，
	// 两套并存期间不会互相覆盖；删 v6 时这段一行都不用动。
	admin.GET("/docs/tree", controller.AdminDocV7Tree)
	admin.GET("/docs/transports", controller.AdminDocV7Transports)
	admin.GET("/docs/check", controller.AdminDocV7Check)
	admin.POST("/docs/nodes", controller.AdminDocV7NodeCreate)
	admin.GET("/docs/nodes/:key", controller.AdminDocV7NodeGet)
	admin.PUT("/docs/nodes/:key", controller.AdminDocV7NodeSave)
	admin.DELETE("/docs/nodes/:key", controller.AdminDocV7NodeDelete)
	admin.POST("/docs/nodes/:key/publish", controller.AdminDocV7NodePublish)
	admin.POST("/docs/nodes/:key/unpublish", controller.AdminDocV7NodeUnpublish)
	admin.POST("/docs/nodes/:key/endpoints", controller.AdminDocV7EndpointCreate)
	admin.GET("/docs/nodes/:key/endpoints/:ep", controller.AdminDocV7EndpointGet)
	admin.PUT("/docs/nodes/:key/endpoints/:ep", controller.AdminDocV7EndpointSave)
	admin.DELETE("/docs/nodes/:key/endpoints/:ep", controller.AdminDocV7EndpointDelete)
	admin.PUT("/docs/nodes/:key/endpoints/:ep/fields", controller.AdminDocV7EndpointFields)
	admin.POST("/docs/nodes/:key/endpoints/:ep/publish", controller.AdminDocV7EndpointPublish)
	admin.POST("/docs/nodes/:key/endpoints/:ep/unpublish", controller.AdminDocV7EndpointUnpublish)
	admin.GET("/docs/nodes/:key/endpoints/:ep/preview", controller.AdminDocV7EndpointPreview)
	admin.POST("/docs/nodes/:key/endpoints/:ep/preview", controller.AdminDocV7EndpointPreviewDraft)
	admin.POST("/docs/nodes/:key/preview", controller.AdminDocV7NodePreviewDraft)
	admin.POST("/docs/nodes/:key/endpoints/:ep/samples", controller.AdminDocV7SamplesGenerate)
	admin.POST("/docs/nodes/:key/endpoints/:ep/presets/samples", controller.AdminDocV7PresetSamplesGenerate)
	admin.GET("/docs/sections", controller.AdminDocV7Sections)
	admin.PUT("/docs/sections/:key", controller.AdminDocV7SectionSave)

	// 渠道与适配器（S4）：CRUD + 连通测试 + 手动启停
	//
	// **PUT 不受理 keys**：密钥池只有一条写路径（下面的 PATCH /keys）。
	// 原因：keys 与 key_meta 必须落在同一次 UPDATE 里，两个写者必然分叉成
	// 两套「去重 + 属性重建 + 最后一把校验」，而编辑页"留空 = 不改"的语义
	// 又让人以为自己在追加，实际是整池替换 —— 这是"改一把要重录全部"的根因。
	admin.GET("/channels", controller.ListAdminChannels)
	admin.POST("/channels", controller.CreateAdminChannel)
	admin.PUT("/channels/:id", controller.UpdateAdminChannel)
	admin.DELETE("/channels/:id", controller.DeleteAdminChannel)
	// 密钥池运维：一个读（明细）+ 一个原子写。
	// op ∈ add / replace / replace_all / remove / meta / reset_cooldown。
	// 不拆成 6 个 CRUD：中间态（删了还没加）能被线上请求看到，而那正是取不到 key 的时刻。
	admin.GET("/channels/:id/keys", controller.GetAdminChannelKeys)
	admin.PATCH("/channels/:id/keys", controller.PatchAdminChannelKeys)
	admin.PUT("/channel/status", controller.SetChannelStatus)
	admin.POST("/channel/test", controller.TestChannel)
	// 上游模型拉取/导入：所有渠道都可用；原生适配器优先，OpenAI 兼容兜底。
	// 拉取会真的出站，必须是 POST（与 /system/release/check 同一条规则）。
	admin.POST("/channels/:id/upstream-models", controller.ListChannelUpstreamModels)
	admin.POST("/channels/:id/upstream-models/import", controller.ImportChannelUpstreamModels)
	admin.GET("/adapters", controller.ListAdminAdapters)

	// 平台形状目录（单一真相源）：模态 / 计费方式矩阵 / 可声明端点 / 计价格字段 /
	// 档位白名单 / 内置适配器能力 / 限额。前端下拉与 AI 编排提示词都读它。
	admin.GET("/schema/catalog", controller.AdminSchemaCatalog)

	// L2 规格（adapter_specs）：数据驱动适配器的增删改查。
	// 渠道通过 adapter_id=`spec:<slug>` 引用，所以这条资源是渠道配置的上游。
	// 启停单独一条 PATCH（与 packages 同规矩）：停用会让引用渠道立即失效，需独立留痕。
	admin.GET("/adapter-specs", controller.ListAdminAdapterSpecs)
	admin.POST("/adapter-specs", controller.CreateAdminAdapterSpec)
	admin.GET("/adapter-specs/:id", controller.GetAdminAdapterSpec)
	// 影响面：删除/改端点前必须知道"谁在用"。放在详情之外单独一条，
	// 因为列表页不需要它（会变成 N 次查询），而删除确认框必须要。
	admin.GET("/adapter-specs/:id/impact", controller.GetAdapterSpecImpact)
	admin.PUT("/adapter-specs/:id", controller.UpdateAdminAdapterSpec)
	admin.PATCH("/adapter-specs/:id/status", controller.SetAdapterSpecStatus)
	admin.DELETE("/adapter-specs/:id", controller.DeleteAdminAdapterSpec)

	// AI 编排：会话 / 提案 / 应用 / 回滚 / 设置 / 文档副本 / 统计。
	//
	// 这里**没有**任何直接写渠道或模型的端点：AI 只能产出提案，
	// 生效的唯一入口是 proposals/:id/apply（单事务 + 审计 + 快照）。
	admin.GET("/agent/sessions", controller.ListAdminAgentSessions)
	admin.POST("/agent/sessions", controller.CreateAdminAgentSession)
	admin.PATCH("/agent/sessions/:id", controller.UpdateAdminAgentSession)
	admin.DELETE("/agent/sessions/:id", controller.DeleteAdminAgentSession)
	admin.GET("/agent/sessions/:id/messages", controller.ListAdminAgentMessages)
	// SSE：发一条消息并跑一轮编排。这是**唯一**会出网的 agent 端点，
	// 每轮有 240s 硬上限（见 service/agent/runtime.go 的解释）。
	admin.POST("/agent/sessions/:id/messages", controller.AgentSessionMessage)
	// 回答助手提出的问题。**不取会话锁**：作答是正在跑的那一轮的输入，
	// 取锁必然 409（详见 controller/admin_agent_ask.go 的注释）。
	admin.POST("/agent/asks/:id/answer", controller.AgentAnswerAsk)
	admin.GET("/agent/proposals", controller.ListAdminAgentProposals)
	admin.GET("/agent/proposals/:id", controller.GetAdminAgentProposal)
	admin.POST("/agent/proposals/:id/apply", controller.ApplyAdminAgentProposal)
	admin.POST("/agent/proposals/:id/rollback", controller.RollbackAdminAgentProposal)
	admin.POST("/agent/proposals/:id/reject", controller.RejectAdminAgentProposal)
	admin.GET("/agent/settings", controller.GetAdminAgentSettings)
	admin.PUT("/agent/settings", controller.SaveAdminAgentSettings)
	admin.GET("/agent/stats", controller.GetAdminAgentStats)
	// 零成本探针：会出网，按管理员限 6 次/分钟。
	admin.POST("/agent/dry-run", middleware.RateLimitN(6, "agent_dry_run"), controller.AgentDryRun)
	admin.GET("/agent/docs", controller.ListAdminAgentDocs)
	admin.POST("/agent/docs", controller.CreateAdminAgentDoc)
	admin.GET("/agent/docs/:id/preview", controller.PreviewAdminAgentDoc)
	admin.DELETE("/agent/docs/:id", controller.DeleteAdminAgentDoc)

	// 异步任务（S7）：全量列表 + 详情（含产物清单）+ 产物下载 + 管理员取消 + 失败任务重试
	// + 物理删除（B7：?purge=true，仅终态，写审计）
	admin.GET("/tasks", controller.AdminTaskList)
	admin.GET("/tasks/:id", controller.AdminTaskGet)
	admin.GET("/tasks/:id/contents/:index", controller.AdminTaskContentAt)
	admin.POST("/tasks/:id/cancel", controller.AdminTaskCancel)
	admin.POST("/tasks/:id/retry", controller.AdminTaskRetry)
	admin.DELETE("/tasks/:id", controller.AdminTaskPurge)

	// 订单管理（S9）：列表/导出 + 退款（原路退回/仅回退余额）/退款结果确认/人工入账（原因必填 + 审计）
	admin.GET("/orders", controller.AdminOrderList)
	admin.GET("/orders/export", controller.AdminOrderExport)
	admin.POST("/order/refund", controller.AdminOrderRefund)
	admin.POST("/order/refund/confirm", controller.AdminOrderRefundConfirm)
	admin.POST("/order/manual-credit", controller.AdminOrderManualCredit)

	// 系统配置中心（S10）：全量读写（保存即热生效）+ 云存储/通知通道测试
	admin.GET("/config", controller.AdminConfigGet)
	admin.PUT("/config", controller.AdminConfigUpdate)
	// 分组累充手工重算：修复 best-effort 自动套档失败后的存量偏差。
	admin.POST("/group-tiers/recompute", controller.AdminGroupRecompute)
	admin.POST("/storage/test", controller.AdminStorageTest)
	admin.POST("/notify/test", controller.AdminNotifyTest)

	// 管理台数据面与可观测（S11）：经营看板 / 调用日志（明细·归档·导出·分析）/ 审计日志
	admin.GET("/data/board", controller.AdminBoard)
	// 容量与保留配置（B7）：产物总量 + 磁盘水位 + 阈值（运维巡检与前端展示同源）
	admin.GET("/data/capacity", controller.AdminCapacity)
	admin.GET("/data/reconcile", controller.AdminReconcile)
	// 补发「已入账但没有任何返利行」的订单（返利发放失败后的唯一修复通道）。
	// 只补凭据、不动余额，所以是管理员手动触发 + 写审计。
	admin.POST("/data/reconcile/affiliate/backfill", controller.AdminAffiliateBackfill)
	admin.GET("/logs", controller.AdminLogList)
	admin.GET("/logs/analytics", controller.AdminLogAnalytics)
	admin.GET("/logs/export", controller.AdminLogExport)
	// 详情必须注册在静态子路径之后：Gin 同层允许「多静态 + 一个 :param」，静态优先，
	// 但把 :id 放前面会让 /logs/export 的语义依赖注册顺序，读代码时更易误判。
	admin.GET("/logs/:id", controller.AdminLogDetail)
	// 管理台同步产物代理：与门户同一实现，但按管理台鉴权；页面不再直连上游 CDN。
	admin.GET("/logs/:id/media/:index", controller.AdminUsageMedia)
	admin.GET("/audits", controller.AdminAuditList)
	admin.GET("/audits/meta", controller.AdminAuditMeta)
	admin.GET("/audits/export", controller.AdminAuditExport)
	// 认证事件（登录/注册/改密/二次验证…）审计：与 admin_audit 分开两张表，
	// 因为「谁动了配置」这类查询不该被登录噪音淹没（见 model.AuthEvent 注释）。
	admin.GET("/auth-events", controller.AdminAuthEventList)
	admin.GET("/auth-events/meta", controller.AdminAuthEventMeta)
	admin.GET("/auth-events/export", controller.AdminAuthEventExport)

	// 兑换码管理（S16）：批量生成/列表/作废/导出
	admin.POST("/redeems", controller.AdminRedeemGenerate)
	admin.GET("/redeems", controller.AdminRedeemList)
	admin.POST("/redeems/delete", controller.AdminRedeemDelete)
	admin.GET("/redeems/export", controller.AdminRedeemExport)

	// 充值套餐（后台配置）：列表/新建/编辑/启停/删除。
	// 启停单独一条 PATCH：PUT 不接收 enabled，避免同一字段两条写路径、两种审计动作。
	admin.GET("/packages", controller.AdminPackageList)
	admin.POST("/packages", controller.AdminPackageCreate)
	admin.PUT("/packages/:id", controller.AdminPackageUpdate)
	admin.PATCH("/packages/:id/status", controller.AdminPackageStatus)
	admin.DELETE("/packages/:id", controller.AdminPackageDelete)

	return admin
}
