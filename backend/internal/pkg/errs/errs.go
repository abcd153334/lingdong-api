package errs

import (
	"errors"
	"sort"
)

// 错误码常量表（step-00 §6.3，含公共 / 文件域 / 计费域）。
// 统一响应体的 code 字段为 int（0 = 成功），错误时取 Def.HTTP；Code 字符串用于日志与 relay OpenAI 错误体。

const (
	// 公共域
	CodeInvalidParam = "invalid_param"

	// 以下 10 个码此前是 handler 里的**裸字符串**（gateway.Fail(c, 400, "xxx", ...)），
	// 因此既不在 registry 里、也不被 `Get` 认识、更不受「文档码表 ⊆ errs」门禁约束。
	// 表现：`relay/preflight` 拿到这些码当陌生命令、文档里查不到、改名时没人发现。
	// 现在它们和其余错误一样：唯一声明点在这里，调用方只写 gateway.FailDef(...)。
	CodeAsyncStreamConflict        = "async_stream_conflict"
	CodeB64NotSupportedAsync       = "b64_not_supported_async"
	CodeInlineImageNotSupported    = "inline_image_not_supported"
	CodeInstrumentalLyricsConflict = "instrumental_lyrics_conflict"
	CodePromptTooLong              = "prompt_too_long"
	CodeNotImplemented             = "not_implemented"
	CodeUpstreamTimeout            = "gateway_timeout"
	CodeUpstreamSubmitAmbiguous    = "submit_ambiguous"
	CodeUpstreamResultUnknown      = "result_unknown"
	CodeUpstreamBodyError          = "bad_gateway_response"
	CodeEmptyResponse              = "empty_response"
	// ── 语音音色域（/v1/audio/voices* 与 TTS 自定义音色）──
	CodeVoiceNotFound             = "voice_not_found"
	CodeVoiceNotReady             = "voice_not_ready"
	CodeVoiceModelMismatch        = "voice_model_mismatch"
	CodeVoiceUnavailable          = "voice_unavailable"
	CodeVoiceOperationUnsupported = "voice_operation_unsupported"
	CodeVoiceLimitExceeded        = "voice_limit_exceeded"
	CodeVoiceCreateFailed         = "voice_create_failed"
	CodeAudioFormatUnsupported    = "audio_format_unsupported"
	CodeResponseFormatUnsupported = "response_format_unsupported"
	CodeAudioTooLarge             = "audio_too_large"
	// CodeMultipartRequired 表示该端点只接受 multipart/form-data 表单。
	//
	// 必须与 CodeInvalidParam 分开：接入方按 OpenAI SDK 的习惯把图片编辑/语音
	// 转写打成了 JSON（文件塞 base64），报「参数不合法」时他唯一能做的动作是
	// 反复检查 JSON 字段——但真正要做的是改成 multipart 表单（或先走
	// /v1/files 上传）。两个码分开后，错误文案能直接指出要改的动作。
	CodeMultipartRequired = "multipart_required"
	// CodeManifestPublishBlocked 表示 manifest 内容不满足发布条件（422）。
	// 与 invalid_param 分开：请求形状合法，问题在内容；响应 data.issues 逐条给位置。
	CodeManifestPublishBlocked = "manifest_publish_blocked"
	CodeUnauthorized           = "unauthorized"
	CodeForbidden              = "forbidden"
	CodeNotFound               = "not_found"
	// CodeMethodNotAllowed 表示路径存在、方法不对（405）。
	//
	// 必须与 not_found 分开：对 /v1/chat/completions 用 GET 是**配置错误**，
	// 报「地址不存在」会让人去检查 base_url，而真正要改的是请求方法。
	CodeMethodNotAllowed = "method_not_allowed"
	CodeRateLimited      = "rate_limited"
	// CodeRateLimitUnavailable 表示限流**自身**不可用（Redis 挂掉）。
	//
	// 必须与 CodeRateLimited 分开：429 的语义是"你太快了，慢一点再来"，
	// 而这个码的意思是"我这边判不了限流，先别写"。两者的正确动作完全相反
	// —— 让调用方去退避重试 429 的那个策略，会让写请求在故障窗口里反复打进来。
	CodeRateLimitUnavailable = "rate_limit_unavailable"
	CodeInternal             = "internal_error"
	// CodeCSRFRejected 是来源/令牌校验失败。
	//
	// 必须与 CodeForbidden 分开：两者都是 403，但语义完全不同 ——
	// 「来源校验失败」刷新页面就能继续，「禁止访问」是权限不足。
	// 合成一个码时前端只能靠状态码猜，结果把「刷新一下」说成
	// 「账号已被禁用」（这个误导曾让用户以为自己的账号被管理员封了）。
	CodeCSRFRejected = "csrf_rejected"
	// CodeSessionRequired 表示该操作只接受登录会话票，API KEY 不够。
	//
	// 为什么不复用 CodeForbidden：/api/user/* 同时接受两种 Bearer 凭证，
	// 调用方看到 403 必须能分辨「我这把 KEY 权限不够，请改用登录会话」和
	// 「我就是没权限」。合成一个码时客户端只能整体重试，改密/建 KEY 这类
	// 敏感操作永远失败，而错误文案看起来像风控误拦。
	CodeSessionRequired = "session_required"
	// CodeScopeDenied 表示凭证本身有效，但缺少执行该操作所需的权限点。
	//
	// 与 CodeForbidden 分开的理由同 SessionRequired：/api/user/* 上同时存在
	// 「本人自建密钥（只读）」与「应用托管密钥（可写）」两类凭证，403 必须能
	// 让接入方分清「换凭证可以」与「这个账号就没有这个权限」。
	CodeScopeDenied = "scope_denied"
	// CodeScopeUndeclared 表示该路由没有登记对外契约。
	//
	// 这是**守卫自身的兜底错误**，不是业务错误：出现它意味着「路由注册了但契约
	// 没写」。对外文案刻意说成「未开放外部调用」，而不是暴露内部术语，
	// 因为调用方唯一能做的动作就是「不要调这个地址」。
	CodeScopeUndeclared = "scope_undeclared"
	// CodeHostedKeyManaged 表示这把密钥由接入应用托管，用户不能从门户直接操作。
	//
	// 必须与 Forbidden 分开：用户点"重置"时如果只看到"禁止访问"，会以为系统坏了、
	// 反复点；看到"该密钥由应用托管"，才知道要去应用里操作。
	// 这也是**防止应用被静默打挂**的唯一提示：门户重置托管密钥会让应用立刻 401，
	// 而应用侧对此毫无感知（它持有的是旧明文）。
	CodeHostedKeyManaged = "hosted_key_managed"
	// CodeAppNotFound 表示按 slug 找不到应用，**或**应用已停用且调用方尚未持有密钥。
	//
	// 两者合并成同一个码是刻意的：分开会让调用方用两次请求就能判断"这个 slug
	// 存在但被停用了"，而 slug 是管理员手填的可读串（无随机化），枚举成本极低。
	CodeAppNotFound = "app_not_found"
	// CodeAppSlugExists 表示应用标识已被占用（后台新建时的唯一冲突）。
	CodeAppSlugExists = "app_slug_exists"
	// CodeAppMaintenance 表示该应用正处于维护模式，托管密钥的 /v1 调用被拒。
	//
	// 用 503 而不是 403：调用方唯一正确的动作是退避重试（维护会结束），
	// 而 403 会被理解成"权限配置错了"，进而触发人去排查。
	CodeAppMaintenance = "app_maintenance"
	// CodeAppNoticeNotFound 表示该应用下没有这条公告（或不属于该应用）。
	CodeAppNoticeNotFound = "app_notice_not_found"
	// CodeAppAdNotFound 表示该应用下没有这条广告（或不属于该应用）。
	CodeAppAdNotFound = "app_ad_not_found"
	// CodeAppReleaseNotFound 表示该应用下没有这个版本。
	CodeAppReleaseNotFound = "app_release_not_found"
	// CodeAppReleaseVersionExists 表示同一应用内版本号已被占用。
	CodeAppReleaseVersionExists = "app_release_version_exists"
	// CodeAppReleaseStateInvalid 表示当前状态不允许这个操作
	// （如已发布版本改版本号、删除已发布版本、把已发布版本退回草稿）。
	CodeAppReleaseStateInvalid = "app_release_state_invalid"
	// 作品分享域（用户上传 ↔ 审核 ↔ 灵感广场）。
	//
	// Duplicate 与 StateInvalid 分开：前者让用户去看「我的分享」里的同项目记录，
	// 后者说明并发点击/状态已变，重试无意义。
	CodeWorksDuplicate     = "work_duplicate"
	CodeWorksStateInvalid  = "work_state_invalid"
	CodeWorksQuotaExceeded = "work_quota_exceeded"
	CodeWorkNotFound       = "work_not_found"

	// 一键更新域（管理台，非对外协议面）。
	//
	// 三个码而不是一个：前端要按 code 决定"该刷新列表"还是"该换个操作"。
	// 具体原因（同版本刚失败/降级/更新程序离线）放在 message 里 —— 这一面只有管理员看。
	CodeReleaseUpdateInProgress = "release_update_in_progress"
	CodeReleaseUpdateBlocked    = "release_update_blocked"
	CodeReleaseNotFound         = "release_not_found"

	// 应用插件（声明式）域。
	//
	// 文件域（S8，口径 = v2.0 §4.3.2「文件域」清单）
	CodeFileDisabled        = "file_disabled"         // 总闸 uploads.enabled=false
	CodeFileMissing         = "file_missing"          // 未携带 file 字段
	CodeFileEmpty           = "file_empty"            // 空文件
	CodeFileTooLarge        = "file_too_large"        // 超单文件上限
	CodeFileTypeUnsupported = "file_type_unsupported" // 扩展名/MIME/魔数白名单外
	CodeFileDailyLimit      = "file_daily_limit_exceeded"
	CodeFileStorageFull     = "file_storage_full"
	CodeFileConcurrency     = "file_concurrency_limit" // 并发上传超限（带 Retry-After）
	// ── 画布 Web 域（`/api/canvas/**`）──
	//
	// 统一 `canvas.` 前缀：前端按码分支（409 冲突弹窗 / 410 占位 / 503 worker 降级），
	// 不靠中文文案猜语义。
	CodeCanvasProjectNotFound          = "canvas_project_not_found"
	CodeCanvasPathInvalid              = "canvas_path_invalid"
	CodeCanvasRevisionConflict         = "canvas_revision_conflict"
	CodeCanvasProjectConflict          = "canvas_project_conflict"
	CodeCanvasFileTooLarge             = "canvas_file_too_large"
	CodeCanvasFileTypeUnsupported      = "canvas_file_type_unsupported"
	CodeCanvasStorageQuota             = "canvas_storage_quota_exceeded"
	CodeCanvasAssetExpired             = "canvas_asset_expired"
	CodeCanvasTaskNotFound             = "canvas_task_not_found"
	CodeCanvasTaskConflict             = "canvas_task_conflict"
	CodeCanvasTaskFenced               = "canvas_task_fenced"
	CodeCanvasTaskCanceled             = "canvas_task_canceled"
	CodeCanvasTaskInvalid              = "canvas_task_invalid"
	CodeCanvasWorkerUnavailable        = "canvas_worker_unavailable"
	CodeCanvasProjectDisabled          = "canvas_project_disabled"
	CodeCanvasFfmpegBusy               = "canvas_ffmpeg_busy"
	CodeAssistantMemoryConflict        = "assistant_memory_conflict"
	CodeAssistantMemoryUndoUnavailable = "assistant_memory_undo_unavailable"
	CodeAssistantMemoryTooLarge        = "assistant_memory_too_large"
	// 团队/邀请/聊天域：权限、成员与邀请状态要能区分（前端按码展示不同提示）。
	CodeCanvasMemberNotFound           = "canvas_member_not_found"
	CodeCanvasInvitationInvalid        = "canvas_invitation_invalid"
	CodeCanvasInvitationExpired        = "canvas_invitation_expired"
	CodeCanvasInvitationExhausted      = "canvas_invitation_exhausted"
	CodeCanvasInvitationRevoked        = "canvas_invitation_revoked"
	CodeCanvasInvitationRoleForbidden  = "canvas_invitation_role_forbidden"
	CodeCanvasUserNotFound             = "canvas_user_not_found"
	CodeCanvasOwnerProtected           = "canvas_owner_protected"
	CodeCanvasMemberGenerationDisabled = "canvas_member_generation_disabled"
	CodeCanvasMemberQuotaExceeded      = "canvas_member_quota_exceeded"
	CodeCanvasChatMessageNotFound      = "canvas_chat_message_not_found"
	CodeCanvasChatForbidden            = "canvas_chat_forbidden"
	CodeCanvasRealtimeTicketInvalid    = "canvas_realtime_ticket_invalid"
	CodeCanvasRoomBusy                 = "canvas_room_busy"
	// 实时协议升级：旧版客户端连接（ld-collab.v1）返回 426，要求刷新加载新版前端。
	CodeClientUpdateRequired = "client_update_required"
	// 回调回填域：句柄过期与运行已结束必须能区分。
	//
	// 前者是「这一轮还在等，但句柄失效了」（重新发起或提示已失效），后者是「这一轮已经结束」
	// （重试无意义）。合成一个码时客户端只能一律当「刷新重试」，在已结束的运行上反复回填。
	CodeCanvasCallExpired = "canvas_call_expired"
	CodeCanvasRunFinished = "canvas_run_finished"
	// 助手并发域：同会话唯一运行、同项目会话写串行、模型不可用。
	// 与通用 409 分开：前端据此显示「排队/引导」或「稍后重试」。
	CodeCanvasAgentBusy         = "canvas_agent_busy"
	CodeCanvasSessionBusy       = "canvas_session_busy"
	CodeCanvasAgentModelMissing = "canvas_agent_model_required"
	// 画布剪辑语音转字幕：默认 ASR 缺失/不可用与不支持带时间戳输出分开给码。
	CodeCanvasAsrModelMissing     = "canvas_asr_model_missing"
	CodeCanvasAsrModelUnsupported = "canvas_asr_model_unsupported"
	// 画布音频标注（Qwen-Audio-3.1-Captioner）：模型缺失/不支持、任务不存在、来源 URL 非法、上游失败分开给码。
	CodeCanvasAudioCaptionModelMissing     = "canvas_audio_caption_model_missing"
	CodeCanvasAudioCaptionModelUnsupported = "canvas_audio_caption_model_unsupported"
	CodeCanvasAudioCaptionTaskNotFound     = "canvas_audio_caption_task_not_found"
	CodeCanvasAudioCaptionURLInvalid       = "canvas_audio_caption_url_invalid"
	CodeCanvasAudioCaptionFailed           = "canvas_audio_caption_failed"
	CodeCanvasAgentReferenced              = "canvas_agent_referenced"
	CodeCanvasAgentInvalid                 = "canvas_agent_invalid"
	CodeCanvasAgentNotFound                = "canvas_agent_not_found"
	CodeCanvasAgentConflict                = "canvas_agent_conflict"
	// 本地模型域（`/api/canvas/projects/:pid/local-models/**`）。
	//
	// 三个「不可执行」的原因必须分开：开关关闭（等发布/排障）、没有在线执行节点（等部署）、
	// 平台未安装权重（要管理员去装）。合成一个码时客户端只能一律提示「不可用」，
	// 用户既不知道该重试还是该找管理员，运维也定位不到是哪一环。
	CodeCanvasLocalModelDisabled     = "canvas_local_model_disabled"
	CodeCanvasLocalModelNoWorker     = "canvas_local_model_no_worker"
	CodeCanvasLocalModelNotInstalled = "canvas_local_model_not_installed"
	// 配额域：并发与每日分钟数都带 Retry-After，客户端据此退避而不是立刻重试。
	CodeCanvasLocalModelBusy        = "canvas_local_model_busy"
	CodeCanvasLocalModelQuota       = "canvas_local_model_quota_exceeded"
	CodeCanvasLocalModelJobNotFound = "canvas_local_model_job_not_found"
	// 权重安装域（管理面 `/api/admin/apps/:id/local-models/**`）。
	//
	// 四个码对应四种处置：目录里没有或当前平台不可用（换模型）、下载源全失败（查网络或改上传）、
	// 文件与目录不符（换文件）、仍被其他模型依赖（先卸主模型）。合成一个「安装失败」时，
	// 管理员只能反复重试，运维也定位不到是哪一环。
	CodeCanvasLocalModelUnknown        = "canvas_local_model_unknown"
	CodeCanvasLocalModelDownloadFailed = "canvas_local_model_download_failed"
	CodeCanvasLocalModelVerifyFailed   = "canvas_local_model_verify_failed"
	CodeCanvasLocalModelInUse          = "canvas_local_model_in_use"
	// CodeCanvasLocalModelInstalling：模型（或其依赖）正被安装/上传占用。
	//
	// 「忙」只有一个码：安装、上传、卸载、启停撞上同一个占用时，处置动作都是「等它结束」，不必再分。
	CodeCanvasLocalModelInstalling = "canvas_local_model_installing"
	// CodeCustomModelRetired：选中的是**已清退的自定义模型条目**。
	//
	// 必须与「模型未找到」分开：后者用户该去重新选模型，前者是该能力已下线、
	// 只能改用平台模型。前端 `customModelRetired()` 使用同名错误码，文案只在客户端一处翻译。
	CodeCustomModelRetired = "custom_model_retired"
	// 用户数据域（`/api/canvas/user-data`，设置域 + 插件状态的统一存储）。
	// 四个码的处置动作不同：命名空间/key 是客户端写错了（改参数），
	// 超单行/超配额是内容太大（删内容或联系管理员调配额），不能合成一个 400。
	CodeUserDataNamespaceInvalid = "user_data_namespace_invalid"
	CodeUserDataKeyInvalid       = "user_data_key_invalid"
	CodeUserDataTooLarge         = "user_data_too_large"
	CodeUserDataQuotaExceeded    = "user_data_quota_exceeded"
	// 插件包分发域（`/api/canvas/plugin-packages/**`）。
	// 与用户数据域分开：安装失败要能区分「策略关闭、包非法、版本冲突、需要确认」，
	// 前端据 code 给出不同动作，而不是只说“安装失败”。
	CodeCanvasPluginNotFound          = "canvas_plugin_not_found"
	CodeCanvasPluginVersionInvalid    = "canvas_plugin_version_invalid"
	CodeCanvasPluginPackageInvalid    = "canvas_plugin_package_invalid"
	CodeCanvasPluginTooLarge          = "canvas_plugin_too_large"
	CodeCanvasPluginQuotaExceeded     = "canvas_plugin_quota_exceeded"
	CodeCanvasPluginConflict          = "canvas_plugin_conflict"
	CodeCanvasPluginConsentRequired   = "canvas_plugin_consent_required"
	CodeCanvasPluginStagingExpired    = "canvas_plugin_staging_expired"
	CodeCanvasPluginInstallDisabled   = "canvas_plugin_install_disabled"
	CodeCanvasPluginDependencyMissing = "canvas_plugin_dependency_missing"
	CodeCanvasPluginReferenced        = "canvas_plugin_referenced"
	CodeUserAIProviderError           = "user_ai_provider_error"
	CodeFileNotFound                  = "file_not_found"
	CodeFileExpired                   = "file_expired"
	CodeStorageUnavailable            = "storage_unavailable"
	// CodeStorageBackendMissing 表示「这条记录当初写入的存储后端已从配置里消失」。
	//
	// 必须与 storage_unavailable 分开：那一个是**暂时**不可用（退避重试会好），
	// 这一个是**配置问题**（重试一万次也不行，要管理员把后端加回来）。
	// 混成一个码的后果是客户端无限重试、运维看着「503 抖动」去查网络。
	CodeStorageBackendMissing = "storage_backend_missing"
	// CodeStorageNotConfigured 表示平台**没有配置存储位置**（system_config.storage 缺失或 active 为空）。
	//
	// 与 storage_unavailable 分开：那个是后端抖了（重试可能好），这个是
	// 「现在写哪个位置都没定」，重试永远不会好，要管理员去配置页选一个。
	// 它也**不会**回落到本地磁盘 —— 一旦回落，文件会写进容器层并在重建时消失，
	// 而管理台看起来一切正常。
	CodeStorageNotConfigured = "storage_not_configured"
	// CodeStorageDisabled 表示该用户当前分组没有分配长期存储（storage_mb=0 或分组不存在）。
	CodeStorageDisabled = "storage_disabled"
	// CodeStorageQuotaExceeded 表示写入后超过该分组的长期存储容量上限。
	CodeStorageQuotaExceeded = "storage_quota_exceeded"
	// CodeStorageFileInUse 表示长期文件仍被素材库/对话附件引用，禁止直接删除。
	CodeStorageFileInUse = "storage_file_in_use"
	// CodeCanvasProjectFileLimit 表示项目工作区路径数量达到上限（与容量配额区分）。
	CodeCanvasProjectFileLimit = "canvas_project_file_limit_exceeded"

	// 计费域
	CodeModelNotFound     = "model_not_found"
	CodeChannelNameExists = "channel_name_exists" // 渠道名重复（应用层查重，仅管理台）

	// 账号域（S2）
	CodeUsernameTaken      = "username_taken"
	CodeEmailTaken         = "email_taken"
	CodeTargetTaken        = "target_taken"
	CodeInvalidCredential  = "invalid_credential"
	CodeUserDisabled       = "user_disabled"
	CodeWeakPassword       = "weak_password"
	CodeAgreementRequired  = "agreement_required"
	CodeVerifyCodeInvalid  = "verify_code_invalid"
	CodeVerifyRateLimited  = "verify_rate_limited"
	CodeBindMethodDisabled = "bind_method_disabled"
	CodeTargetUnchanged    = "target_unchanged"
	CodeVerifyUnavailable  = "verify_unavailable"

	// 会话与认证准入（登录/注册重构）
	//
	// session_expired 与 unauthorized 刻意分开：前者表示「凭证曾经有效但已失效」
	// （前端直接跳登录、不弹错），后者表示「压根没带凭证」（可能是脚本少带 Cookie）。
	CodeSessionExpired     = "session_expired"
	CodeAuthUnavailable    = "auth_unavailable"
	CodeCaptchaRequired    = "captcha_required"
	CodeCaptchaInvalid     = "captcha_invalid"
	CodeCaptchaUnavailable = "captcha_unavailable"
	CodeRegisterClosed     = "register_closed"
	// CodePortalDisabled 与 register_closed 刻意分开：后者是运营策略（注册模式可改），
	// 前者是部署形态（门户端整体关闭，只有管理员能登录）。
	CodePortalDisabled        = "portal_disabled"
	CodeContactRequired       = "contact_required"
	CodeContactVerifyRequired = "contact_verify_required"
	CodeInviteRequired        = "invite_required"
	CodeResetTicketInvalid    = "reset_ticket_invalid"
	// CodeLastAdminProtected 是管理台专用码：最后一个可用管理员不能被降级/禁用。
	CodeLastAdminProtected = "last_admin_protected"

	// 二次验证（TOTP）。
	//
	// 登录是两个阶段：密码对 + 已开 MFA → **不发 Cookie**，只回一个挑战令牌；
	// 第二阶段的失败统一收口到 mfa_challenge_expired（不区分「过期」「试错超限」，
	// 否则攻击者可以据此判断「这个 challenge 是否存在」）。
	CodeMFAChallengeExpired = "mfa_challenge_expired"
	CodeMFACodeInvalid      = "mfa_code_invalid"
	CodeMFASetupRequired    = "mfa_setup_required"
	CodeMFAAlreadyEnabled   = "mfa_already_enabled"
	CodeMFANotEnabled       = "mfa_not_enabled"

	// 初始口令未修改：只放行改密/会话/MFA 相关路径，其余一律 403。
	CodePasswordChangeRequired = "password_change_required"

	// 密钥与模型目录域（S3）
	CodeKeyConflict = "key_conflict" // 密钥哈希极低概率碰撞
	// CodeIdempotentReplay 表示「这个 Idempotency-Key 已经用于一次相同请求」。
	//
	// 用 409 而不是 200 重放原响应：同步端点可能返回 base64 图片（几 MB），
	// 平台不保存响应体；回放就必须重放一次，那是另一套真相源。
	// 调用方拿到 409 后应当认为"上一次已经受理"，不需要重试。
	CodeIdempotentReplay = "idempotent_replay"

	// ── new-api SUNO 兼容面（`/suno/*`）的七个码 ──
	//
	// 这七个字符串**必须与 new-api 一致**：接入方是照 new-api 的 SUNO 客户端
	// 写的，它们按 `code` 分流（`task_not_found` 去重试提交、`request_conflict`
	// 当作已受理、`authentication_error` 去换 Key）。换成我们自己的词表
	// （`not_found`/`invalid_param`），客户端会全部落进 default 分支。
	//
	// 为什么不直接改 WireOf：那是全站共用的投影，改它会连带改掉 /v1 的码，
	// 而 OpenAI SDK 认的是 /v1 的词表。协议面各用一套码，靠 Def 区分。
	CodeSunoInvalidRequest = "invalid_request"
	CodeSunoAuth           = "authentication_error"
	CodeSunoPermission     = "permission_denied"
	CodeSunoTaskNotFound   = "task_not_found"
	CodeSunoConflict       = "request_conflict"
	CodeSunoRateLimited    = "rate_limit_exceeded"
	CodeSunoServerError    = "server_error"
	// CodeKeyRotateBlocked 表示"要轮换的那把钥被平台封禁，轮换无法解除"。
	//
	// 必须与 CodeKeyDisabled 分开：后者是"**你带来的**凭证被禁用"（HTTP 401），
	// 用来让调用方换凭证；这里调用方带的是会话票且完全有效，出问题的是**目标**
	// 那把钥 —— 用 401 表达会让浏览器端把"目标钥被封"当成"你的登录掉了"，
	// 表现就是点一次轮换被踢回登录页。
	CodeKeyRotateBlocked = "key_rotate_blocked"
	CodeKeyRotateBusy    = "key_rotate_busy"   // 并发轮换已被另一请求抢先完成
	CodeKeyLimitReached  = "key_limit_reached" // 单用户的 KEY 数量上限
	CodeModelExists      = "model_exists"      // 模型 ID 已存在
	// CodeModelConflict 是模型乐观锁冲突（面板整组保存 / 表单并发编辑）。
	// 与 channel_conflict 分开：前端要按 code 决定"重新拉哪份数据"（模型 vs 渠道）。
	// 此前 ErrVersionConflict 被映射成 400 invalid_param，前端注释里"会 409"是在说谎。
	CodeModelConflict = "model_conflict"   // 模型已被他人修改，请刷新后重试
	CodeVendorProtect = "vendor_protected" // 内置供应商分组不可删除
	CodeVendorInUse   = "vendor_in_use"    // 供应商分组下仍有模型，禁止删除
	CodeVendorExists  = "vendor_exists"    // 供应商分组名重复
	// CodeIconInvalid 是模型/渠道/供应商三处共用的图标取值错误。
	// 单独给码（而不是复用 invalid_param）是因为处置动作不同：图标错了要重选或重新上传，
	// 价格/名称错了是改字段。
	CodeIconInvalid = "icon_invalid"

	// 渠道与适配器域（S4）
	CodeAdapterUnavailable = "adapter_unavailable" // 适配器未注册/不可用

	// L2 规格域（adapter_specs）
	CodeAdapterSpecExists   = "adapter_spec_exists"   // 规格标识（slug）重复
	CodeAdapterSpecInUse    = "adapter_spec_in_use"   // 仍有渠道引用，禁止删除
	CodeAdapterSpecConflict = "adapter_spec_conflict" // 乐观锁冲突（已被他人修改）
	CodeAdapterSpecInvalid  = "adapter_spec_invalid"  // 规格内容不合法（带字段定位）
	// CodeChannelConflict 是渠道乐观锁冲突（密钥面板与表单并发编辑）。
	// 与 adapter_spec_conflict 分开：前端要按 code 决定"重新拉哪份数据"。
	CodeChannelConflict = "channel_conflict"

	// 网关域（S5，v2.0 §4.3.2 对外错误体 code）
	CodeInvalidAPIKey       = "invalid_api_key"      // KEY 不存在/非法
	CodeKeyExpired          = "key_expired"          // KEY 已过期（自建 KEY 的显式有效期）
	CodeKeyDisabled         = "key_disabled"         // KEY 已被禁用（可区分于不存在/非法）
	CodeKeyIPDenied         = "key_ip_denied"        // 来源 IP 不在白名单
	CodeInsufficientBalance = "insufficient_balance" // 余额/KEY 额度不足
	CodeModelNotAllowed     = "model_not_allowed"    // 模型不在 KEY 白名单
	CodeModalityNotAllowed  = "modality_not_allowed" // 模态不在 KEY 白名单
	CodeEndpointUnsupported = "endpoint_unsupported" // 端点不受该模型支持
	CodePriceNotConfigured  = "price_not_configured" // 模型未配置价格，拒绝调用
	// 对外错误码只有两档「中性」语义，禁止再按内部原因细分：
	//
	//   model_unavailable   → 这个模型现在用不了（候选为空、上游拒绝、全体失败都算）
	//   service_unavailable → 我方或链路上有东西坏了（配置错、探测失败、上游 5xx）
	//
	// 细分成 channel_unavailable / no_available_channel / all_channels_failed 的直接后果，
	// 是把「有没有渠道、渠道挂没挂、挂了几条」写进用户可见的错误码里 —— 等同于泄漏运营拓扑。
	// 内部归因仍然完整：具体原因进 usages.error_msg、call_io 与日志，管理台照旧可查。
	CodeModelUnavailable   = "model_unavailable"
	CodeServiceUnavailable = "service_unavailable"
	CodeInvalidTier        = "invalid_tier" // 模型价目与本请求不匹配（端点/档位/引擎上限）
	// CodeRequestQuotaExceeded 表示单次请求预估金额超出上限（预扣前拒绝，避免冻结不合理额度）。
	CodeRequestQuotaExceeded = "request_quota_exceeded"
	// CodeRequestTooLarge 表示网关请求体超过上限（413，禁止截断后转发）。
	CodeRequestTooLarge = "request_too_large"

	// 异步任务域（S7，v2.0 §4.7）
	CodeTaskNotCancelable = "task_not_cancelable" // 任务已提交上游或已终结，无法取消
	CodeTaskNotRetryable  = "task_not_retryable"  // 任务非 failed/timeout，无法重试（幂等 409）
	CodeReferenceInvalid  = "reference_invalid"   // 素材链接非法（SSRF/协议/格式）
	// CodeFileGone 表示任务产物已不可用（410）。
	//
	// 与 CodeFileExpired 的区别只有"谁让它消失"：file_expired 是**链接/签名过期**
	// （产物可能还在），file_gone 是**产物本身被上游清理或主动删除**。
	// 两者对外都是 410，客户端动作一致（重新生成），但排障时能区分原因。
	CodeFileGone = "file_gone"
	// CodeArtifactNotReady 表示任务还在跑（或从未成功），产物还不存在（409）。
	//
	// 必须与 410 分开：409 的意思是「还没好，等会儿再来查」，客户端应当继续轮询；
	// 410 是「永久没了，别再试」。合成 410 时客户端会在任务刚提交时就把产物
	// 判成已失效，于是放弃轮询 —— 而 30 秒后产物根本会出来。
	CodeArtifactNotReady = "artifact_not_ready"
	// CodeArtifactNotFound 表示该 key 不在产物清单里（404）。
	//
	// 与 not_found（任务不存在）分开：任务在、清单也在，是这个序号/别名写错了
	// （或该任务只有 1 个产物而客户端按多产物枚举）。文案要能指出「去看清单」。
	CodeArtifactNotFound = "artifact_not_found"
	// CodeTaskNotTerminal 表示对未终结（queued/running）任务执行物理删除被拒（B7）。
	//
	// 必须是独立错误码而不是复用 task_not_cancelable：运营看到「不可取消」会以为该去点取消，
	// 实际上任务是「还没跑完，现在不能删」，处置动作完全不同。
	CodeTaskNotTerminal = "task_not_terminal"
	// CodeTaskPurgeFailed 表示产物对象删除失败、任务行被保留待重试（B7）。
	CodeTaskPurgeFailed = "task_purge_failed"
	// CodeRangeNotSatisfiable 表示 Range 请求的起始位置超出对象长度（416）。
	CodeRangeNotSatisfiable = "range_not_satisfiable"

	// 钱包与支付域（S9，v2.0 §4.3.10 / §4.8）
	CodeCustomTopupDisabled  = "custom_topup_disabled"  // 自定义充值总闸关闭
	CodeAmountBelowMin       = "amount_below_min"       // 低于 min_topup
	CodeBalanceLimitExceeded = "balance_limit_exceeded" // 入账后超出 balance_limit
	CodeOrderNotFound        = "order_not_found"
	CodeOrderNotPaid         = "order_not_paid"      // 非 paid 订单不可退款（409）
	CodeOrderRefunded        = "order_refunded"      // 订单已退款，禁止重复提交（409）
	CodeOrderRefunding       = "order_refunding"     // 退款处理中，禁止重复提交（409）
	CodeRefundUnsupported    = "refund_unsupported"  // 该协议未接入原路退款（400）
	CodeRefundModeInvalid    = "refund_mode_invalid" // 该状态不允许原路退款（400）
	CodeRefundNotPending     = "refund_not_pending"  // 订单没有待确认的退款（409）
	// CodeRefundNoPaymentID 缺原路退款所需的支付凭据（Stripe 的 payment_intent）。
	// 历史订单 / 回调未带 pi_ 时必然缺 —— 不能拿 session id 硬发，那是一次必败的退款。
	CodeRefundNoPaymentID = "refund_no_payment_id" // 缺原路退款凭据（400）
	// CodeRefundEvidenceRequired 确认「退款失败」时必须提供上游核实凭证（400）。
	CodeRefundEvidenceRequired = "refund_evidence_required"
	CodeTopupInProgress        = "topup_in_progress" // 下单并发保护（429）
	CodePayMethodDisabled      = "pay_method_disabled"
	// CodePayMethodUnavailable 渠道还在、但用户选的那个支付方式没有可用渠道。
	// 与 pay_channel_disabled 分开：前者让用户「换一个方式」，后者只能「联系管理员」。
	CodePayMethodUnavailable = "pay_method_unavailable"
	CodePaySignInvalid       = "pay_sign_invalid"
	// 充值套餐域（后台配置 + 门户下单）：
	//   PackageUnavailable 套餐存在但已停用（门户点下单时命中，与「记录不存在」区分开：
	//                     「资源不存在」会让用户以为站点坏了并反复重试）
	//   PackageNameExists  套餐重名（应用层查重 + 唯一索引 23505 兜底）
	//   PackageInUse       有订单引用时禁止删除，只能停用（订单无套餐名快照列，行没了无法追账）
	CodePackageUnavailable = "package_unavailable"
	CodePackageNameExists  = "package_name_exists"
	CodePackageInUse       = "package_in_use"
	// 支付网关交互（虎皮椒接入新增）：
	//   PayGatewayError  网关不可用/返回不可信（502，可重试但只能转查单）
	//   PayGatewayBusy   网关限频/繁忙（429，稍后重试）
	//   PayOrderExists   上游已有同号订单（409，应转查单而不是重建）
	//   PayNotConfigured 渠道参数缺失或回调地址不可用（400，是配置问题，要告警给管理员）
	//   OrderNotPayable  订单不可再发起支付（409，已终态或已过期）
	//   PayQRUnavailable 二维码不可用（410，过期或上游返回异常）
	//   AmountTooLarge   单笔金额超上限（400，防 float 溢出与不合理大额）
	CodePayGatewayError = "pay_gateway_error"
	CodePayGatewayBusy  = "pay_gateway_busy"
	// CodePayGatewayUnavailable 支付服务暂时不可用（取码外呼超时/失败等），可重试（503）。
	CodePayGatewayUnavailable = "pay_gateway_unavailable"
	CodePayOrderExists        = "pay_order_exists"
	CodePayNotConfigured      = "pay_not_configured"
	CodeOrderNotPayable       = "order_not_payable"
	CodePayQRUnavailable      = "pay_qr_unavailable"
	CodeAmountTooLarge        = "amount_too_large"
	CodeRedeemInvalid         = "redeem_invalid"
	CodeRedeemUsed            = "redeem_used"
	CodeRedeemExpired         = "redeem_expired"
	CodeRedeemCodeConflict    = "redeem_code_conflict" // 批量生成时单码冲突重试耗尽（S16）
	CodeAffBelowMin           = "aff_below_min"
	CodeAffNothing            = "aff_nothing_to_transfer"

	// 系统配置与通知域（S10）
	CodeNotifyChannelDisabled = "notify_channel_disabled" // 通知通道未启用/未配置
	CodeNotifySendFailed      = "notify_send_failed"      // 通知发送失败

	// AI 编排域（agent）
	//
	// 全部只出现在 /api/admin/* 下，不进对外错误体。
	// 为什么提案类错误要分成五个码而不是一个「提案不可用」：
	// 运营看到之后的**处置动作完全不同** —— hash 不匹配要刷新页面、stale 要重新生成、
	// not_applyable 是状态已终态（别点了）、drift 要去手工核对、plan_invalid 要改需求。
	// 合成一个码的结果是运营只能反复点同一个按钮。
	CodeAgentDisabled         = "agent_disabled"              // 总闸关闭
	CodeAgentBusy             = "agent_busy"                  // 该会话上一轮未结束
	CodeAgentPlanInvalid      = "agent_plan_invalid"          // 提案内容不合法（带字段定位）
	CodeAgentProposalNotFound = "agent_proposal_not_found"    // 提案不存在
	CodeAgentProposalConflict = "agent_proposal_conflict"     // plan_hash 与存档不一致
	CodeAgentProposalState    = "agent_proposal_state"        // 当前状态不可 apply/reject
	CodeAgentOutOfScope       = "agent_proposal_out_of_scope" // 提案含当前入口不允许的实体
	CodeAgentProposalStale    = "agent_proposal_stale"        // 基于旧数据生成，需重新生成
	CodeAgentProposalDrift    = "agent_proposal_drift"        // 应用后又被改动，无法自动回滚
	CodeAgentBudgetExceeded   = "agent_budget_exceeded"       // 今日成本预算已用尽
	CodeAgentDocTooLarge      = "agent_doc_too_large"         // 文档超过单份上限
	CodeAgentDocEmpty         = "agent_doc_empty"             // 文档内容为空
	CodeAgentDocBinary        = "agent_doc_binary"            // 内容看起来是二进制，读不出正文
	CodeAgentAskExpired       = "agent_ask_expired"           // 提问所属的那一轮已结束
	CodeAgentAskAnswered      = "agent_ask_answered"          // 该提问已经回答过
	CodeAgentAwaitingAnswer   = "agent_awaiting_answer"       // 上一轮正在等回答
	// 需要先做连通性探测：状态可修复（探一次就好），所以是 409 而不是 400，
	// 且必须带 targets（缺哪个地址、为什么）—— 只给一句话的后果是运营反复点同一个按钮。
	CodeAgentProbeRequired = "agent_probe_required"

	// 管理台专用补漏（2026-10-29 错误码收口）
	//
	// 这三条原先走 response.Fail（不写 error_code），前端只能按中文文案分流：
	//   - ask_invalid：AI 提问的回答不在选项内（原 400 + 自由文案）
	//   - dryrun_failed：试运行连通性探测失败（原 400 + err.Error()）
	CodeAgentAskInvalid   = "agent_ask_invalid"
	CodeAgentDryRunFailed = "agent_dryrun_failed"
	// CodeAdapterNotRegistered 与 CodeAdapterUnavailable(503) 分开：
	// 前者是**请求里的 adapter_id 不存在**（400，调用方能自己改对），
	// 后者是注册表整体不可用（503，调用方只能等）。合成一个会让管理台
	// 把"填错适配器"显示成"服务暂时不可用"。
	CodeAdapterNotRegistered = "adapter_not_registered"

	// 文档工作台（v7）。三条码对应三种**处置动作不同**的失败：
	//   - doc_version_conflict：别人先保存了，动作 = 刷新后重做（保存会被丢弃）
	//   - doc_publish_blocked：内容自己不合格，动作 = 按 problems 逐条改
	//   - doc_key_exists：身份（key）被占用，动作 = 换一个 key
	// 合成一个 400 的话，前端只能全部提示「保存失败」，而三条的下一步完全不同。
	CodeDocVersionConflict = "doc_version_conflict"
	CodeDocPublishBlocked  = "doc_publish_blocked"
	CodeDocKeyExists       = "doc_key_exists"
)

// Def 是一个错误码的完整定义。
type Def struct {
	Code    string
	HTTP    int
	Message string
}

func (d Def) Error() string { return d.Message }

var (
	InvalidParam = Def{CodeInvalidParam, 400, "参数不合法"}
	// ── 协议面/网关域：文案即对外文案（原先是散在 handler 里的字符串）──
	AsyncStreamConflict = Def{CodeAsyncStreamConflict, 400,
		"async 与 stream 互斥：任务模式不返回逐帧结果，去掉其中一个"}
	B64NotSupportedAsync = Def{CodeB64NotSupportedAsync, 400,
		"异步出图不支持 response_format=b64_json：产物只能通过 /v1/tasks/{id}/artifacts 取回"}
	InlineImageNotSupported = Def{CodeInlineImageNotSupported, 400,
		"image / 蒙版不支持 data: 内联，请先用 /v1/files 上传后改用公网直链"}
	InstrumentalLyricsConflict = Def{CodeInstrumentalLyricsConflict, 400,
		"instrumental=true（纯音乐）与 lyrics 互斥，请二选一"}
	PromptTooLong = Def{CodePromptTooLong, 400, "歌词 prompt 过长（最多 2000 字符）"}
	// NotImplemented 与 endpoint_not_implemented 的区别：前者是「这条能力我们不提供」
	// （协议差异，例如 /v1/messages 的 count_tokens），后者是「这个地址我们没有」。
	// 两者都必须是 501 —— 客户端的降级分支按 501 判断「不支持」，404 会让它以为路径写错。
	NotImplemented = Def{CodeNotImplemented, 501, "该能力暂未实现"}
	// 文案与码都**不许含 "上游"/"upstream"**：门户泄漏门禁（portal_leak_test）
	// 会把它们判成供应链信息 —— 用户看到"上游超时"就知道我们背后在转卖别家的服务。
	// 中性说法一样能表达"不是你的参数问题、也不扣费"。
	UpstreamTimeout         = Def{CodeUpstreamTimeout, 504, "请求处理超时，本次未扣费，请重试"}
	UpstreamSubmitAmbiguous = Def{CodeUpstreamSubmitAmbiguous, 502,
		"请求可能已被受理但响应异常，任务尚未创建，请勿直接重试以免重复计费"}
	// UpstreamResultUnknown：请求**已经提交过**，但等结果时超时/断流 —— 结果未知，
	// 且极可能已经产生了费用。
	//
	// 它不能是 504：504 在主流 SDK（OpenAI / Anthropic）的重试白名单里，自动重试
	// 会再提交一次、再计一次费，用户拿到两份产物、平台付两次成本。也不能是 502
	// （同样在重试白名单里）。409 是「这个请求可能已经被应用」的标准语义，
	// 客户端据此应当去查结果而不是重发；再叠一个 X-Should-Retry: false 双保险。
	UpstreamResultUnknown = Def{CodeUpstreamResultUnknown, 409,
		"请求结果未知，请先确认任务状态后再操作，避免重复提交"}
	UpstreamBodyError = Def{CodeUpstreamBodyError, 502, "服务响应异常，本次未扣费"}
	EmptyResponse     = Def{CodeEmptyResponse, 502, "未收到有效响应，本次未扣费，请重试"}
	// MultipartRequired 的处置动作是「换请求形态」而不是「改字段」：
	// 见 CodeMultipartRequired 注释。错误文案直接给出两条可行路径。
	MultipartRequired = Def{CodeMultipartRequired, 400,
		"该端点只接受 multipart/form-data 表单：文件请走表单字段提交，或先用 /v1/files 上传后以 URL 引用"}
	Unauthorized = Def{CodeUnauthorized, 401, "未授权"}
	Forbidden    = Def{CodeForbidden, 403, "禁止访问"}
	CSRFRejected = Def{CodeCSRFRejected, 403, "请求来源校验失败，请刷新页面后重试"}
	// SessionRequired 必须与 Forbidden 分开：前者是「换一种凭证再来」，
	// 后者是「你没有这个权限」。见 CodeSessionRequired 的注释。
	SessionRequired = Def{CodeSessionRequired, 403, "该操作需要登录会话，API KEY 不能执行"}
	ScopeDenied     = Def{CodeScopeDenied, 403, "该凭证没有此操作的权限"}
	ScopeUndeclared = Def{CodeScopeUndeclared, 403, "该接口未开放外部调用"}
	// HostedKeyManaged 用 409 而不是 403：请求本身合法、身份也合法，
	// 只是对象当前的状态不允许这个操作（同"资源冲突"语义）。
	HostedKeyManaged        = Def{CodeHostedKeyManaged, 409, "该密钥由应用托管，请在应用设置中轮换"}
	AppNotFound             = Def{CodeAppNotFound, 404, "应用不存在"}
	AppSlugExists           = Def{CodeAppSlugExists, 409, "应用标识已被占用"}
	AppMaintenance          = Def{CodeAppMaintenance, 503, "该应用正在维护中，请稍后重试"}
	AppNoticeNotFound       = Def{CodeAppNoticeNotFound, 404, "公告不存在"}
	AppAdNotFound           = Def{CodeAppAdNotFound, 404, "广告不存在"}
	AppReleaseNotFound      = Def{CodeAppReleaseNotFound, 404, "版本不存在"}
	AppReleaseVersionExists = Def{CodeAppReleaseVersionExists, 409, "该版本号已存在"}
	AppReleaseStateInvalid  = Def{CodeAppReleaseStateInvalid, 409, "当前版本状态下不允许该操作"}

	WorksDuplicate     = Def{CodeWorksDuplicate, 409, "该项目已分享"}
	WorksStateInvalid  = Def{CodeWorksStateInvalid, 409, "当前作品状态不允许该操作"}
	WorksQuotaExceeded = Def{CodeWorksQuotaExceeded, 429, "分享数量已达上限"}
	WorkNotFound       = Def{CodeWorkNotFound, 404, "作品不存在"}

	ReleaseUpdateInProgress = Def{CodeReleaseUpdateInProgress, 409, "已有更新正在进行中"}
	ReleaseUpdateBlocked    = Def{CodeReleaseUpdateBlocked, 409, "本次更新被拒绝"}
	ReleaseNotFound         = Def{CodeReleaseNotFound, 404, "更新任务不存在"}

	NotFound         = Def{CodeNotFound, 404, "资源不存在"}
	MethodNotAllowed = Def{CodeMethodNotAllowed, 405, "请求方法不被允许"}
	RateLimited      = Def{CodeRateLimited, 429, "请求过于频繁"}
	// RateLimitUnavailable 只用于**写面**（动钱/动凭证/建资源）。
	//
	// 读面在 Redis 故障时仍然放行：读是幂等的，放行的代价是"这几十秒没有限速"，
	// 而拦下来的代价是整个门户白屏。写面相反 —— 放行意味着可以无限兑换/下单/发码。
	RateLimitUnavailable = Def{CodeRateLimitUnavailable, 503, "限流服务暂不可用，请稍后重试"}
	Internal             = Def{CodeInternal, 500, "服务器内部错误"}

	FileDisabled        = Def{CodeFileDisabled, 403, "文件上传已关闭"}
	FileMissing         = Def{CodeFileMissing, 400, "缺少上传文件"}
	FileEmpty           = Def{CodeFileEmpty, 400, "文件内容为空"}
	FileTooLarge        = Def{CodeFileTooLarge, 413, "文件超过单文件上限"}
	FileTypeUnsupported = Def{CodeFileTypeUnsupported, 415, "不支持的文件类型"}
	FileDailyLimit      = Def{CodeFileDailyLimit, 429, "今日上传次数已达上限"}
	FileStorageFull     = Def{CodeFileStorageFull, 429, "临时文件空间已达上限"}
	FileConcurrency     = Def{CodeFileConcurrency, 429, "并发上传数已达上限"}
	FileNotFound        = Def{CodeFileNotFound, 404, "文件不存在"}
	FileExpired         = Def{CodeFileExpired, 410, "文件已过期"}
	// StorageUnavailable 用 503 而不是 502：502 的语义是"上游网关给了我一个坏响应"，
	// 而这里是**我方**对象存储/磁盘暂时不可用，属于"稍后重试可能成功"。
	// 更实际的区别在客户端与网关：502 通常被重试策略当成"别重试"，503 才会退避重试；
	// 项目铁律也明确要求存储层错误必须是 503。
	StorageUnavailable = Def{CodeStorageUnavailable, 503, "存储服务不可用"}
	// StorageBackendMissing 仍是 503（对象还在桶里，补配置就能读），
	// **绝不能折成 410**：410 的语义是「永久删除，别再来找」，会让用户去重建文件。
	StorageBackendMissing = Def{CodeStorageBackendMissing, 503, "文件存储暂不可用，请稍后重试"}

	// StorageNotConfigured 是写路径的拒绝：平台还没选存储位置。
	StorageNotConfigured = Def{CodeStorageNotConfigured, 503, "文件存储暂不可用，请稍后重试"}

	// StorageDisabled 是长期存储的分配闸：该分组没有容量，换凭证也不行。
	StorageDisabled = Def{CodeStorageDisabled, 403, "当前套餐未开通云端存储"}
	// StorageQuotaExceeded 与 FileStorageFull 同为 429：容量是“当前写不进去”，
	// 客户端应提示用户删除旧文件而不是重试同一个请求。具体动态文案由
	// storageusage.FormatQuotaMessage 在入口处生成。
	StorageQuotaExceeded = Def{CodeStorageQuotaExceeded, 429, "长期存储容量已满"}
	// StorageFileInUse：长期文件仍被素材库/对话附件引用，必须从来源删除。
	StorageFileInUse = Def{CodeStorageFileInUse, 409, "该文件正被业务使用，请从来源删除"}

	ModelNotFound     = Def{CodeModelNotFound, 404, "模型不存在"}
	ChannelNameExists = Def{CodeChannelNameExists, 409, "渠道名已存在，请换一个名称"}

	UsernameTaken      = Def{CodeUsernameTaken, 409, "用户名已被占用"}
	EmailTaken         = Def{CodeEmailTaken, 409, "邮箱已被占用"}
	TargetTaken        = Def{CodeTargetTaken, 409, "该邮箱或手机号已被其他账号绑定"}
	InvalidCredential  = Def{CodeInvalidCredential, 401, "用户名或密码错误"}
	UserDisabled       = Def{CodeUserDisabled, 403, "账号已被禁用"}
	WeakPassword       = Def{CodeWeakPassword, 400, "密码强度不足"}
	AgreementRequired  = Def{CodeAgreementRequired, 400, "请先同意用户协议"}
	VerifyCodeInvalid  = Def{CodeVerifyCodeInvalid, 400, "验证码无效或已过期"}
	VerifyRateLimited  = Def{CodeVerifyRateLimited, 429, "验证码发送过于频繁"}
	BindMethodDisabled = Def{CodeBindMethodDisabled, 400, "该绑定方式未启用"}
	TargetUnchanged    = Def{CodeTargetUnchanged, 400, "目标与当前绑定一致"}
	VerifyUnavailable  = Def{CodeVerifyUnavailable, 503, "验证码服务暂不可用"}

	// 会话与认证准入。
	SessionExpired        = Def{CodeSessionExpired, 401, "登录已过期，请重新登录"}
	AuthUnavailable       = Def{CodeAuthUnavailable, 503, "认证服务暂不可用，请稍后重试"}
	CaptchaRequired       = Def{CodeCaptchaRequired, 400, "请先完成人机验证"}
	CaptchaInvalid        = Def{CodeCaptchaInvalid, 400, "人机验证未通过，请重试"}
	CaptchaUnavailable    = Def{CodeCaptchaUnavailable, 503, "人机验证服务暂不可用"}
	RegisterClosed        = Def{CodeRegisterClosed, 403, "当前未开放注册"}
	PortalDisabled        = Def{CodePortalDisabled, 403, "当前暂不支持网页端登录"}
	ContactRequired       = Def{CodeContactRequired, 400, "账号未绑定邮箱或手机号，无法自助找回密码"}
	ContactVerifyRequired = Def{CodeContactVerifyRequired, 400, "请先完成邮箱或手机号验证"}
	InviteRequired        = Def{CodeInviteRequired, 403, "注册需要有效邀请码"}
	ResetTicketInvalid    = Def{CodeResetTicketInvalid, 400, "重置凭据无效或已过期，请重新获取验证码"}
	LastAdminProtected    = Def{CodeLastAdminProtected, 400, "这是最后一个可用的管理员，不能降级或禁用"}

	MFAChallengeExpired = Def{CodeMFAChallengeExpired, 400, "验证已超时或尝试次数过多，请重新登录"}
	MFACodeInvalid      = Def{CodeMFACodeInvalid, 400, "动态码或备份码不正确"}
	// MFASetupRequired 是管理台专用码：策略要求管理员必须绑定二次验证。
	// 前端收到它直接跳绑定页，而不是弹一个「禁止访问」的死胡同。
	MFASetupRequired  = Def{CodeMFASetupRequired, 403, "管理员必须完成二次验证绑定"}
	MFAAlreadyEnabled = Def{CodeMFAAlreadyEnabled, 409, "二次验证已开启，如需重置请先关闭"}
	MFANotEnabled     = Def{CodeMFANotEnabled, 400, "尚未开启二次验证"}

	// PasswordChangeRequired 与 MFASetupRequired 同构：前端据此跳改密页，
	// 而不是把用户丢在一个"什么都点不动"的死胡同里。
	PasswordChangeRequired = Def{CodePasswordChangeRequired, 403, "请先修改初始口令"}

	KeyConflict = Def{CodeKeyConflict, 409, "密钥生成冲突，请重试"}
	// IdempotentReplay：同一个幂等键的重复提交（不是错误，是"已受理过"）。
	IdempotentReplay = Def{CodeIdempotentReplay, 409, "该 Idempotency-Key 已用过，本次未重复扣费"}

	// SUNO 兼容面（`/suno/*`）的七条出口。文案是**占位**：控制器会带上具体原因，
	// 这里只保证「码与状态码」这一层是对的。
	SunoInvalidRequest = Def{CodeSunoInvalidRequest, 400, "请求参数不合法"}
	SunoAuth           = Def{CodeSunoAuth, 401, "鉴权失败"}
	SunoPermission     = Def{CodeSunoPermission, 403, "没有权限"}
	SunoTaskNotFound   = Def{CodeSunoTaskNotFound, 404, "任务不存在"}
	SunoConflict       = Def{CodeSunoConflict, 409, "请求冲突"}
	SunoRateLimited    = Def{CodeSunoRateLimited, 429, "请求过于频繁"}
	SunoServerError    = Def{CodeSunoServerError, 500, "服务端异常"}
	// KeyRotateBusy：并发轮换冲突。2026-12-02 起（无重叠窗口、无防抖间隔）它
	// 只意味着一件事：**另一请求已经完成轮换并拿到了新明文**，你用来鉴权的
	// 旧明文（若在用）已随之作废。因此**不能**返回任何明文（返回一把已被
	// 覆盖的钥等于给调用方一个必然 401 的配置），也**不能**引导"稍后重试"：
	// 重试要么在鉴权阶段就 401（带旧明文），要么作废对方刚交付的明文。
	// 正确动作是等对方分发完成，或经签发端点（rotate=false）取回当前明文。
	KeyRotateBusy = Def{CodeKeyRotateBusy, 409, "另一个请求已完成轮换并拿到新明文；请勿重试，先确认其分发已完成"}
	// KeyRotateBlocked 是"目标钥被平台封禁"：409 而不是 401，因为调用方
	// 带来的凭证（会话票）是有效的，冲突在资源状态上。语义上是**不可重试**的，
	// 文案必须直接指向人工通道，否则应用会反复重试一个永远不会成功的动作。
	KeyRotateBlocked = Def{CodeKeyRotateBlocked, 409, "该密钥已被锁定，无法更换，请联系客服"}
	KeyLimitReached  = Def{CodeKeyLimitReached, 409, "API KEY 数量已达上限，请先删除不再使用的密钥"}
	ModelExists      = Def{CodeModelExists, 409, "模型 ID 已存在"}
	// ModelConflict 与 ChannelConflict 同构：都是"别人先改了，刷新后重做"。
	// 409 而非 400：请求本身合法，只是对象版本已过期（乐观锁语义）。
	ModelConflict = Def{CodeModelConflict, 409, "模型已被他人修改，请刷新后重试"}
	VendorProtect = Def{CodeVendorProtect, 400, "内置供应商分组不可删除"}
	VendorInUse   = Def{CodeVendorInUse, 400, "该分组下仍有模型，请先迁移后再删除"}
	VendorExists  = Def{CodeVendorExists, 409, "供应商分组名已存在"}
	IconInvalid   = Def{CodeIconInvalid, 400, "图标不合法，请从内置图标中选择或重新上传"}

	AdapterUnavailable = Def{CodeAdapterUnavailable, 503, "适配器不可用"}

	// 规格（L2）：exists/in_use/conflict 都是 409 ——
	// 语义都是「当前状态与请求冲突，改一下参数就能成功」，不是客户端写错了字段（那是 400）。
	AdapterSpecExists   = Def{CodeAdapterSpecExists, 409, "规格标识已存在，请换一个"}
	AdapterSpecInUse    = Def{CodeAdapterSpecInUse, 409, "仍有渠道使用该规格，请先调整这些渠道"}
	AdapterSpecConflict = Def{CodeAdapterSpecConflict, 409, "规格已被他人修改，请刷新后重试"}
	AdapterSpecInvalid  = Def{CodeAdapterSpecInvalid, 400, "规格内容不合法"}
	ChannelConflict     = Def{CodeChannelConflict, 409, "渠道已被他人修改，请刷新后重试"}

	InvalidAPIKey       = Def{CodeInvalidAPIKey, 401, "API KEY 无效"}
	KeyExpired          = Def{CodeKeyExpired, 401, "API KEY 已过期"}
	KeyDisabled         = Def{CodeKeyDisabled, 401, "API KEY 已被禁用"}
	KeyIPDenied         = Def{CodeKeyIPDenied, 401, "来源 IP 不在白名单"}
	InsufficientBalance = Def{CodeInsufficientBalance, 402, "额度不足"}
	ModelNotAllowed     = Def{CodeModelNotAllowed, 403, "该模型不在 API KEY 白名单"}
	ModalityNotAllowed  = Def{CodeModalityNotAllowed, 403, "该模态不在 API KEY 白名单"}
	EndpointUnsupported = Def{CodeEndpointUnsupported, 400, "该模型不支持此接口"}
	PriceNotConfigured  = Def{CodePriceNotConfigured, 400, "模型未配置价格，拒绝调用"}
	// ModelUnavailable / ServiceUnavailable 是对外唯一的两档网关故障语义（见错误码常量的注释）。
	// 两者都 503：用户能做的事只有「换个模型」或「稍后重试」，状态码不必再细分。
	ModelUnavailable     = Def{CodeModelUnavailable, 503, "该模型暂不可用，请更换模型或稍后重试"}
	ServiceUnavailable   = Def{CodeServiceUnavailable, 503, "服务暂时不可用，本次未扣费，请稍后重试"}
	InvalidTier          = Def{CodeInvalidTier, 400, "该模型暂不支持此参数组合"}
	RequestQuotaExceeded = Def{CodeRequestQuotaExceeded, 400, "单次请求金额超出上限"}
	RequestTooLarge      = Def{CodeRequestTooLarge, 413, "请求体超过上限"}

	TaskNotCancelable = Def{CodeTaskNotCancelable, 409, "任务已开始处理或已结束，无法取消"}
	TaskNotRetryable  = Def{CodeTaskNotRetryable, 409, "任务当前状态不可重试（仅失败/超时可重试）"}
	ReferenceInvalid  = Def{CodeReferenceInvalid, 400, "素材链接不合法"}
	FileGone          = Def{CodeFileGone, 410, "任务产物已不可用"}
	// ArtifactNotReady 对应 409：任务还没产出该产物（继续轮询即可）。
	ArtifactNotReady = Def{CodeArtifactNotReady, 409, "任务尚未产出产物，请稍后再取"}
	// ArtifactNotFound 对应 404：清单里没有这个 key（先取清单再按 key 下载）。
	ArtifactNotFound = Def{CodeArtifactNotFound, 404, "产物序号不存在，请先获取产物清单"}
	TaskNotTerminal  = Def{CodeTaskNotTerminal, 409, "任务尚未终结，不可物理删除"}
	TaskPurgeFailed  = Def{CodeTaskPurgeFailed, 502, "任务产物删除失败，请稍后重试"}
	// RangeNotSatisfiable 对应 HTTP 416：Range 起点超出对象长度（播放器会据此回退到 0）。
	RangeNotSatisfiable = Def{CodeRangeNotSatisfiable, 416, "请求的字节范围不可满足"}

	CustomTopupDisabled    = Def{CodeCustomTopupDisabled, 400, "自定义金额充值已关闭"}
	AmountBelowMin         = Def{CodeAmountBelowMin, 400, "充值金额低于最小限额"}
	BalanceLimitExceeded   = Def{CodeBalanceLimitExceeded, 400, "入账后超出账户额度上限"}
	OrderNotFound          = Def{CodeOrderNotFound, 404, "订单不存在"}
	OrderNotPaid           = Def{CodeOrderNotPaid, 409, "仅已支付订单可退款"}
	OrderRefunded          = Def{CodeOrderRefunded, 409, "订单已退款，请勿重复提交"}
	OrderRefunding         = Def{CodeOrderRefunding, 409, "退款正在处理中，请等待结果或稍后刷新"}
	RefundUnsupported      = Def{CodeRefundUnsupported, 400, "该支付方式不支持原路退款，请选择「仅回退平台余额」"}
	RefundModeInvalid      = Def{CodeRefundModeInvalid, 400, "该订单状态不支持原路退款，请改选「仅回退平台余额」"}
	RefundNotPending       = Def{CodeRefundNotPending, 409, "该订单没有待确认的退款"}
	RefundNoPaymentID      = Def{CodeRefundNoPaymentID, 400, "该订单缺少原路退款所需的支付凭据，请选择「仅回退平台余额」或到支付渠道后台退款"}
	RefundEvidenceRequired = Def{CodeRefundEvidenceRequired, 400, "确认退款失败必须填写退款核实凭证（支付渠道单号/工单号），否则无法证明款项未退回"}
	TopupInProgress        = Def{CodeTopupInProgress, 429, "上一笔充值正在处理，请稍后再试"}
	PayMethodDisabled      = Def{CodePayMethodDisabled, 400, "当前无可用的支付方式"}
	PayMethodUnavailable   = Def{CodePayMethodUnavailable, 400, "所选支付方式暂不可用，请重新选择"}
	PaySignInvalid         = Def{CodePaySignInvalid, 400, "支付回调验签失败"}
	PackageUnavailable     = Def{CodePackageUnavailable, 409, "该套餐已下架，请刷新页面后重新选择"}
	PackageNameExists      = Def{CodePackageNameExists, 409, "套餐名称已存在，请换一个名称"}
	PackageInUse           = Def{CodePackageInUse, 409, "该套餐已被订单引用，无法删除；请改为「停用」"}
	PayGatewayError        = Def{CodePayGatewayError, 502, "支付网关暂不可用，请稍后重试"}
	PayGatewayBusy         = Def{CodePayGatewayBusy, 429, "支付网关繁忙，请稍后重试"}
	PayGatewayUnavailable  = Def{CodePayGatewayUnavailable, 503, "支付服务暂不可用，请稍后重试"}
	PayOrderExists         = Def{CodePayOrderExists, 409, "该订单已创建，请点击「核对支付」获取支付信息"}
	PayNotConfigured       = Def{CodePayNotConfigured, 400, "支付暂不可用，请稍后重试"}
	OrderNotPayable        = Def{CodeOrderNotPayable, 409, "订单不可再发起支付（已支付或已过期）"}
	PayQRUnavailable       = Def{CodePayQRUnavailable, 410, "支付二维码无法获取，请重新生成订单"}
	AmountTooLarge         = Def{CodeAmountTooLarge, 400, "单笔充值金额超出上限"}
	RedeemInvalid          = Def{CodeRedeemInvalid, 400, "兑换码不存在"}
	RedeemUsed             = Def{CodeRedeemUsed, 400, "兑换码已被使用"}
	RedeemExpired          = Def{CodeRedeemExpired, 400, "兑换码已过期"}
	RedeemCodeConflict     = Def{CodeRedeemCodeConflict, 409, "兑换码生成冲突，请重试"}
	AffBelowMin            = Def{CodeAffBelowMin, 400, "邀请奖励未达最低转出额度"}
	// AffNothing 与 AffBelowMin 分开：前者是「没有可转出的钱」，
	// 后者是「有但没到门槛」。混用会让用户在返利为 0 时看到「未达最低转出额度」，
	// 误以为平台扣了他的钱。
	AffNothing = Def{CodeAffNothing, 400, "暂无可转出的邀请奖励"}

	NotifyChannelDisabled = Def{CodeNotifyChannelDisabled, 400, "通知通道未启用或未配置"}
	NotifySendFailed      = Def{CodeNotifySendFailed, 502, "通知发送失败"}

	AgentDisabled         = Def{CodeAgentDisabled, 403, "AI 编排功能未启用"}
	AgentBusy             = Def{CodeAgentBusy, 409, "该会话正在处理上一条消息，请稍候"}
	AgentPlanInvalid      = Def{CodeAgentPlanInvalid, 400, "提案内容不合法"}
	AgentProposalNotFound = Def{CodeAgentProposalNotFound, 404, "提案不存在"}
	AgentProposalConflict = Def{CodeAgentProposalConflict, 409, "提案内容与确认时不一致，请刷新后重试"}
	AgentProposalState    = Def{CodeAgentProposalState, 409, "该提案当前状态不可执行此操作"}
	// AgentOutOfScope 用于「新建适配器」这类受限入口：提案里出现了该入口不允许的实体。
	// 必须是独立码而不是复用 state：前端要给出不同的引导（去助手页处理），
	// 复用 state 会让用户以为"提案过期了，重新生成一次就好"。
	AgentOutOfScope     = Def{CodeAgentOutOfScope, 409, "该提案包含当前入口不允许的变更，请到 AI 接入助手页处理"}
	AgentProposalStale  = Def{CodeAgentProposalStale, 409, "提案基于旧数据生成，请重新生成"}
	AgentProposalDrift  = Def{CodeAgentProposalDrift, 409, "提案应用后相关配置又被修改，无法自动回滚"}
	AgentBudgetExceeded = Def{CodeAgentBudgetExceeded, 429, "今日 AI 编排成本预算已用完"}
	AgentDocTooLarge    = Def{CodeAgentDocTooLarge, 413, "文档内容超出单份上限"}
	AgentDocEmpty       = Def{CodeAgentDocEmpty, 400, "文档内容为空"}
	AgentDocBinary      = Def{CodeAgentDocBinary, 415, "这份内容读不出正文（看起来是二进制文件）"}
	AgentAskExpired     = Def{CodeAgentAskExpired, 410, "这个问题所属的一轮已结束，请重新发送"}
	AgentAskAnswered    = Def{CodeAgentAskAnswered, 409, "这个问题已经回答过了"}
	AgentAwaitingAnswer = Def{CodeAgentAwaitingAnswer, 409, "上一轮还在等你回答问题"}
	AgentProbeRequired  = Def{CodeAgentProbeRequired, 409, "该提案会新建渠道或修改服务地址，必须先做一次连通性探测"}

	// 管理台补漏（原先只回 message、不回 error_code）
	AgentAskInvalid      = Def{CodeAgentAskInvalid, 400, "回答内容不合法（选项不在本题范围内）"}
	AgentDryRunFailed    = Def{CodeAgentDryRunFailed, 400, "连通性探测失败"}
	AdapterNotRegistered = Def{CodeAdapterNotRegistered, 400, "适配器不存在或未注册"}
	DocVersionConflict   = Def{CodeDocVersionConflict, 409, "这篇文档刚被其他人保存过，请刷新后再改"}
	// DocPublishBlocked 用 422 而不是 400：请求本身完全合法（JSON 形状对、字段都在），
	// 只是**内容不满足发布条件**，且响应用的 `data.problems` 逐条说明改哪里。
	// 用 400 会与「你传错了参数」混在一个分支里，前端就没法把问题列表渲染成清单。
	DocPublishBlocked = Def{CodeDocPublishBlocked, 422, "文档体检未通过，不能发布"}
	// ManifestPublishBlocked 与 DocPublishBlocked 同构：422 让调用方按码分支，
	// data 里带可逐条渲染的清单。
	ManifestPublishBlocked = Def{CodeManifestPublishBlocked, 422, "模型参数体检未通过，不能发布"}
	DocKeyExists           = Def{CodeDocKeyExists, 409, "这个标识已被占用，请换一个"}

	// ── 画布 Web 域 ──
	CanvasProjectNotFound     = Def{CodeCanvasProjectNotFound, 404, "画布项目不存在或无权访问"}
	CanvasPathInvalid         = Def{CodeCanvasPathInvalid, 400, "文件路径不合法"}
	CanvasRevisionConflict    = Def{CodeCanvasRevisionConflict, 409, "文件已被其他页面修改"}
	CanvasProjectConflict     = Def{CodeCanvasProjectConflict, 409, "项目已在其他设备修改"}
	CanvasFileTooLarge        = Def{CodeCanvasFileTooLarge, 413, "文件超过画布单文件上限"}
	CanvasFileTypeUnsupported = Def{CodeCanvasFileTypeUnsupported, 415, "不支持的文件类型"}
	CanvasStorageQuota        = Def{CodeCanvasStorageQuota, 409, "长期存储容量不足"}
	// CanvasProjectFileLimit 与容量配额分开：路径数上限不是容量问题，清理文件即可恢复。
	CanvasProjectFileLimit  = Def{CodeCanvasProjectFileLimit, 409, "项目文件数量已达上限，请清理不需要的文件后重试"}
	CanvasAssetExpired      = Def{CodeCanvasAssetExpired, 410, "素材已过期"}
	CanvasTaskNotFound      = Def{CodeCanvasTaskNotFound, 404, "任务不存在或已结束"}
	CanvasTaskConflict      = Def{CodeCanvasTaskConflict, 409, "该节点已有其他设备或批次的生成任务"}
	CanvasTaskFenced        = Def{CodeCanvasTaskFenced, 409, "任务已中断，请重新生成"}
	CanvasTaskCanceled      = Def{CodeCanvasTaskCanceled, 409, "任务已被取消"}
	CanvasTaskInvalid       = Def{CodeCanvasTaskInvalid, 400, "任务参数或状态不合法"}
	CanvasWorkerUnavailable = Def{CodeCanvasWorkerUnavailable, 503, "画布生成服务暂不可用"}
	CanvasProjectDisabled   = Def{CodeCanvasProjectDisabled, 403, "画布项目已被停用，请联系客服"}
	CanvasFfmpegBusy        = Def{CodeCanvasFfmpegBusy, 429, "视频处理任务过多，请稍后重试"}
	// 团队/邀请/聊天域。
	CanvasMemberNotFound           = Def{CodeCanvasMemberNotFound, 404, "项目成员不存在"}
	CanvasInvitationInvalid        = Def{CodeCanvasInvitationInvalid, 400, "邀请无效或已不可用"}
	CanvasInvitationExpired        = Def{CodeCanvasInvitationExpired, 410, "邀请已过期"}
	CanvasInvitationExhausted      = Def{CodeCanvasInvitationExhausted, 410, "邀请链接使用次数已用尽"}
	CanvasInvitationRevoked        = Def{CodeCanvasInvitationRevoked, 410, "邀请已被撤销"}
	CanvasInvitationRoleForbidden  = Def{CodeCanvasInvitationRoleForbidden, 403, "无权授予该角色"}
	CanvasUserNotFound             = Def{CodeCanvasUserNotFound, 404, "未找到匹配账号或无权查看"}
	CanvasOwnerProtected           = Def{CodeCanvasOwnerProtected, 409, "项目所有者不能被移除或降级，请先转让所有权"}
	CanvasMemberGenerationDisabled = Def{CodeCanvasMemberGenerationDisabled, 403, "项目所有者尚未开启成员生成"}
	CanvasMemberQuotaExceeded      = Def{CodeCanvasMemberQuotaExceeded, 429, "成员生成额度已用尽"}
	CanvasChatMessageNotFound      = Def{CodeCanvasChatMessageNotFound, 404, "聊天消息不存在"}
	CanvasChatForbidden            = Def{CodeCanvasChatForbidden, 403, "当前角色不能在该项目聊天中发言"}
	CanvasRealtimeTicketInvalid    = Def{CodeCanvasRealtimeTicketInvalid, 401, "实时连接票据无效或已过期"}
	CanvasRoomBusy                 = Def{CodeCanvasRoomBusy, 503, "协作同步稍忙，请稍后重试"}
	ClientUpdateRequired           = Def{CodeClientUpdateRequired, 426, "客户端版本过旧，请刷新页面后重试"}
	// 回调回填：410 表示句柄曾经有效但已失效；409 表示运行已结束，回填不再被接受。
	CanvasCallExpired                  = Def{CodeCanvasCallExpired, 410, "回调已过期，请重新发起"}
	CanvasRunFinished                  = Def{CodeCanvasRunFinished, 409, "该运行已结束，回调不再接受"}
	CanvasAgentBusy                    = Def{CodeCanvasAgentBusy, 409, "该对话正在运行，请选择排队或引导"}
	CanvasSessionBusy                  = Def{CodeCanvasSessionBusy, 409, "会话正在被其他操作修改，请稍后重试"}
	CanvasAgentModelMissing            = Def{CodeCanvasAgentModelMissing, 400, "没有可用于画布助手的语言模型"}
	CanvasAsrModelMissing              = Def{CodeCanvasAsrModelMissing, 400, "未配置可用的语音识别模型"}
	CanvasAsrModelUnsupported          = Def{CodeCanvasAsrModelUnsupported, 400, "默认语音识别模型不支持带时间戳的字幕输出"}
	CanvasAudioCaptionModelMissing     = Def{CodeCanvasAudioCaptionModelMissing, 400, "未配置可用的音频标注模型"}
	CanvasAudioCaptionModelUnsupported = Def{CodeCanvasAudioCaptionModelUnsupported, 400, "所选模型不支持音频标注"}
	CanvasAudioCaptionTaskNotFound     = Def{CodeCanvasAudioCaptionTaskNotFound, 404, "音频标注任务不存在"}
	CanvasAudioCaptionURLInvalid       = Def{CodeCanvasAudioCaptionURLInvalid, 400, "音频地址不可用，请上传音频或提供平台受控地址"}
	CanvasAudioCaptionFailed           = Def{CodeCanvasAudioCaptionFailed, 502, "音频标注服务暂时不可用，请稍后重试"}
	CanvasAgentReferenced              = Def{CodeCanvasAgentReferenced, 409, "智能体仍被委派引用"}
	CanvasAgentInvalid                 = Def{CodeCanvasAgentInvalid, 400, "助手请求不合法"}
	CanvasAgentNotFound                = Def{CodeCanvasAgentNotFound, 404, "助手资源不存在"}
	CanvasAgentConflict                = Def{CodeCanvasAgentConflict, 409, "当前助手状态不允许此操作，请刷新后重试"}
	// 本地模型域：不可执行的三种原因分开给码；配额超限用 429 + Retry-After。
	CanvasLocalModelDisabled     = Def{CodeCanvasLocalModelDisabled, 503, "本地模型执行已被关闭"}
	CanvasLocalModelNoWorker     = Def{CodeCanvasLocalModelNoWorker, 503, "本地模型服务暂不可用，请稍后重试"}
	CanvasLocalModelNotInstalled = Def{CodeCanvasLocalModelNotInstalled, 409, "本地模型暂未安装"}
	CanvasLocalModelBusy         = Def{CodeCanvasLocalModelBusy, 429, "已有本地模型作业在运行，请稍后重试"}
	CanvasLocalModelQuota        = Def{CodeCanvasLocalModelQuota, 429, "今日本地模型用量已达上限"}
	CanvasLocalModelJobNotFound  = Def{CodeCanvasLocalModelJobNotFound, 404, "本地模型作业不存在"}
	// 权重安装域：四个码对应四种处置动作（见 Code 常量处说明）。
	CanvasLocalModelUnknown        = Def{CodeCanvasLocalModelUnknown, 404, "本地模型不存在或当前平台不可用"}
	CanvasLocalModelDownloadFailed = Def{CodeCanvasLocalModelDownloadFailed, 502, "权重下载失败，请检查网络或改用上传安装"}
	CanvasLocalModelVerifyFailed   = Def{CodeCanvasLocalModelVerifyFailed, 422, "权重文件与模型目录不符"}
	CanvasLocalModelInUse          = Def{CodeCanvasLocalModelInUse, 409, "该权重仍被其他已安装模型依赖"}
	CanvasLocalModelInstalling     = Def{CodeCanvasLocalModelInstalling, 409, "本地模型正在安装，请稍后再试"}
	CustomModelRetired             = Def{CodeCustomModelRetired, 400, "网页端不支持自定义模型，请使用平台模型"}
	// 用户数据域：413 表示「内容太大」，与 400（形状错）分开。
	UserDataNamespaceInvalid = Def{CodeUserDataNamespaceInvalid, 400, "不支持的数据类型"}
	UserDataKeyInvalid       = Def{CodeUserDataKeyInvalid, 400, "数据项不合法"}
	UserDataTooLarge         = Def{CodeUserDataTooLarge, 413, "单条用户数据超过存储上限"}
	UserDataQuotaExceeded    = Def{CodeUserDataQuotaExceeded, 413, "用户数据总量已超出配额"}
	// 插件包分发域。
	CanvasPluginNotFound          = Def{CodeCanvasPluginNotFound, 404, "插件或版本不存在"}
	CanvasPluginVersionInvalid    = Def{CodeCanvasPluginVersionInvalid, 409, "该插件版本已下架或与包内版本不一致"}
	CanvasPluginPackageInvalid    = Def{CodeCanvasPluginPackageInvalid, 422, "插件包内容不合法"}
	CanvasPluginTooLarge          = Def{CodeCanvasPluginTooLarge, 413, "插件包超过大小上限"}
	CanvasPluginQuotaExceeded     = Def{CodeCanvasPluginQuotaExceeded, 429, "安装数量已达上限"}
	CanvasPluginConflict          = Def{CodeCanvasPluginConflict, 409, "插件版本冲突，请确认后覆盖安装"}
	CanvasPluginConsentRequired   = Def{CodeCanvasPluginConsentRequired, 409, "需要确认执行代码后才能安装"}
	CanvasPluginStagingExpired    = Def{CodeCanvasPluginStagingExpired, 410, "安装准备已过期，请重新安装"}
	CanvasPluginInstallDisabled   = Def{CodeCanvasPluginInstallDisabled, 403, "当前环境暂不支持安装该类型插件"}
	CanvasPluginDependencyMissing = Def{CodeCanvasPluginDependencyMissing, 409, "智能体依赖技能未安装"}
	CanvasPluginReferenced        = Def{CodeCanvasPluginReferenced, 409, "技能仍被智能体引用，无法删除"}
	// 画布助手长期记忆（用户级 Markdown，sha256 revision CAS）。
	AssistantMemoryConflict        = Def{CodeAssistantMemoryConflict, 409, "记忆已被修改，请重新读取后再保存"}
	AssistantMemoryUndoUnavailable = Def{CodeAssistantMemoryUndoUnavailable, 409, "没有可撤销的自动记忆"}
	AssistantMemoryTooLarge        = Def{CodeAssistantMemoryTooLarge, 413, "记忆内容超过上限（20000 字符）"}
	// 用户 AI 配置域：上游模型服务失败。
	UserAIProviderError = Def{CodeUserAIProviderError, 502, "模型服务暂时无法处理，请稍后重试"}
	// 语音音色域。
	VoiceNotFound             = Def{CodeVoiceNotFound, 404, "语音音色不存在或无权访问"}
	VoiceNotReady             = Def{CodeVoiceNotReady, 409, "语音音色尚未就绪或已失效"}
	VoiceModelMismatch        = Def{CodeVoiceModelMismatch, 400, "语音音色与请求模型不匹配"}
	VoiceUnavailable          = Def{CodeVoiceUnavailable, 503, "语音音色暂不可用，请稍后重试"}
	VoiceOperationUnsupported = Def{CodeVoiceOperationUnsupported, 400, "该模型不支持此音色操作"}
	VoiceLimitExceeded        = Def{CodeVoiceLimitExceeded, 400, "语音音色数量已达上限"}
	VoiceCreateFailed         = Def{CodeVoiceCreateFailed, 502, "语音音色创建失败，请稍后重试"}
	AudioFormatUnsupported    = Def{CodeAudioFormatUnsupported, 400, "音频格式不被该模型支持"}
	ResponseFormatUnsupported = Def{CodeResponseFormatUnsupported, 400, "响应格式不被该模型支持"}
	AudioTooLarge             = Def{CodeAudioTooLarge, 413, "音频超过大小或时长上限"}
)

var registry = map[string]Def{
	InvalidParam.Code: InvalidParam, MultipartRequired.Code: MultipartRequired,
	VoiceNotFound.Code: VoiceNotFound, VoiceNotReady.Code: VoiceNotReady,
	VoiceModelMismatch.Code: VoiceModelMismatch, VoiceUnavailable.Code: VoiceUnavailable,
	VoiceOperationUnsupported.Code: VoiceOperationUnsupported, VoiceLimitExceeded.Code: VoiceLimitExceeded,
	VoiceCreateFailed.Code: VoiceCreateFailed, AudioFormatUnsupported.Code: AudioFormatUnsupported,
	ResponseFormatUnsupported.Code: ResponseFormatUnsupported, AudioTooLarge.Code: AudioTooLarge,
	Unauthorized.Code: Unauthorized, Forbidden.Code: Forbidden,
	CSRFRejected.Code:            CSRFRejected,
	SessionRequired.Code:         SessionRequired,
	ScopeDenied.Code:             ScopeDenied,
	ScopeUndeclared.Code:         ScopeUndeclared,
	HostedKeyManaged.Code:        HostedKeyManaged,
	AppNotFound.Code:             AppNotFound,
	AppSlugExists.Code:           AppSlugExists,
	AppMaintenance.Code:          AppMaintenance,
	AppNoticeNotFound.Code:       AppNoticeNotFound,
	AppAdNotFound.Code:           AppAdNotFound,
	AppReleaseNotFound.Code:      AppReleaseNotFound,
	AppReleaseVersionExists.Code: AppReleaseVersionExists,
	AppReleaseStateInvalid.Code:  AppReleaseStateInvalid,
	WorksDuplicate.Code:          WorksDuplicate,
	WorksStateInvalid.Code:       WorksStateInvalid,
	WorksQuotaExceeded.Code:      WorksQuotaExceeded,
	WorkNotFound.Code:            WorkNotFound,
	ReleaseUpdateInProgress.Code: ReleaseUpdateInProgress,
	ReleaseUpdateBlocked.Code:    ReleaseUpdateBlocked,
	ReleaseNotFound.Code:         ReleaseNotFound,
	NotFound.Code:                NotFound,
	MethodNotAllowed.Code:        MethodNotAllowed,
	RateLimited.Code:             RateLimited,
	RateLimitUnavailable.Code:    RateLimitUnavailable,
	Internal.Code:                Internal,
	FileDisabled.Code:            FileDisabled, FileMissing.Code: FileMissing, FileEmpty.Code: FileEmpty,
	FileTooLarge.Code: FileTooLarge, FileTypeUnsupported.Code: FileTypeUnsupported,
	FileDailyLimit.Code: FileDailyLimit, FileStorageFull.Code: FileStorageFull,
	FileConcurrency.Code: FileConcurrency, FileNotFound.Code: FileNotFound,
	FileExpired.Code: FileExpired, StorageUnavailable.Code: StorageUnavailable,
	StorageBackendMissing.Code:          StorageBackendMissing,
	StorageNotConfigured.Code:           StorageNotConfigured,
	StorageDisabled.Code:                StorageDisabled,
	StorageQuotaExceeded.Code:           StorageQuotaExceeded,
	StorageFileInUse.Code:               StorageFileInUse,
	CanvasProjectFileLimit.Code:         CanvasProjectFileLimit,
	CanvasProjectNotFound.Code:          CanvasProjectNotFound,
	CanvasPathInvalid.Code:              CanvasPathInvalid,
	CanvasFfmpegBusy.Code:               CanvasFfmpegBusy,
	CanvasRevisionConflict.Code:         CanvasRevisionConflict,
	CanvasProjectConflict.Code:          CanvasProjectConflict,
	CanvasFileTooLarge.Code:             CanvasFileTooLarge,
	CanvasFileTypeUnsupported.Code:      CanvasFileTypeUnsupported,
	CanvasStorageQuota.Code:             CanvasStorageQuota,
	CanvasAssetExpired.Code:             CanvasAssetExpired,
	CanvasTaskNotFound.Code:             CanvasTaskNotFound,
	CanvasTaskConflict.Code:             CanvasTaskConflict,
	CanvasTaskFenced.Code:               CanvasTaskFenced,
	CanvasTaskCanceled.Code:             CanvasTaskCanceled,
	CanvasTaskInvalid.Code:              CanvasTaskInvalid,
	CanvasWorkerUnavailable.Code:        CanvasWorkerUnavailable,
	CanvasProjectDisabled.Code:          CanvasProjectDisabled,
	CanvasMemberNotFound.Code:           CanvasMemberNotFound,
	CanvasInvitationInvalid.Code:        CanvasInvitationInvalid,
	CanvasInvitationExpired.Code:        CanvasInvitationExpired,
	CanvasInvitationExhausted.Code:      CanvasInvitationExhausted,
	CanvasInvitationRevoked.Code:        CanvasInvitationRevoked,
	CanvasInvitationRoleForbidden.Code:  CanvasInvitationRoleForbidden,
	CanvasUserNotFound.Code:             CanvasUserNotFound,
	CanvasOwnerProtected.Code:           CanvasOwnerProtected,
	CanvasMemberGenerationDisabled.Code: CanvasMemberGenerationDisabled,
	CanvasMemberQuotaExceeded.Code:      CanvasMemberQuotaExceeded,
	CanvasChatMessageNotFound.Code:      CanvasChatMessageNotFound,
	CanvasChatForbidden.Code:            CanvasChatForbidden,
	CanvasRealtimeTicketInvalid.Code:    CanvasRealtimeTicketInvalid,
	CanvasRoomBusy.Code:                 CanvasRoomBusy,
	ClientUpdateRequired.Code:           ClientUpdateRequired,
	CanvasCallExpired.Code:              CanvasCallExpired,
	CanvasRunFinished.Code:              CanvasRunFinished,
	// 补登记：助手并发域三条 Def 早已被 handler 使用，但一直没进 registry，
	// `Get(code)` 对它们返回 false（中转层当陌生命令）。由 TestEveryDefIsRegistered 兜住。
	CanvasAgentBusy.Code:                    CanvasAgentBusy,
	CanvasSessionBusy.Code:                  CanvasSessionBusy,
	CanvasAgentModelMissing.Code:            CanvasAgentModelMissing,
	CanvasAsrModelMissing.Code:              CanvasAsrModelMissing,
	CanvasAsrModelUnsupported.Code:          CanvasAsrModelUnsupported,
	CanvasAudioCaptionModelMissing.Code:     CanvasAudioCaptionModelMissing,
	CanvasAudioCaptionModelUnsupported.Code: CanvasAudioCaptionModelUnsupported,
	CanvasAudioCaptionTaskNotFound.Code:     CanvasAudioCaptionTaskNotFound,
	CanvasAudioCaptionURLInvalid.Code:       CanvasAudioCaptionURLInvalid,
	CanvasAudioCaptionFailed.Code:           CanvasAudioCaptionFailed,
	CanvasAgentReferenced.Code:              CanvasAgentReferenced,
	CanvasAgentInvalid.Code:                 CanvasAgentInvalid,
	CanvasAgentNotFound.Code:                CanvasAgentNotFound,
	CanvasAgentConflict.Code:                CanvasAgentConflict,
	CanvasLocalModelDisabled.Code:           CanvasLocalModelDisabled,
	CanvasLocalModelNoWorker.Code:           CanvasLocalModelNoWorker,
	CanvasLocalModelNotInstalled.Code:       CanvasLocalModelNotInstalled,
	CanvasLocalModelBusy.Code:               CanvasLocalModelBusy,
	CanvasLocalModelQuota.Code:              CanvasLocalModelQuota,
	CanvasLocalModelJobNotFound.Code:        CanvasLocalModelJobNotFound,
	CanvasLocalModelUnknown.Code:            CanvasLocalModelUnknown,
	CanvasLocalModelDownloadFailed.Code:     CanvasLocalModelDownloadFailed,
	CanvasLocalModelVerifyFailed.Code:       CanvasLocalModelVerifyFailed,
	CanvasLocalModelInUse.Code:              CanvasLocalModelInUse,
	CanvasLocalModelInstalling.Code:         CanvasLocalModelInstalling,
	CustomModelRetired.Code:                 CustomModelRetired,
	UserDataNamespaceInvalid.Code:           UserDataNamespaceInvalid,
	UserDataKeyInvalid.Code:                 UserDataKeyInvalid,
	UserDataTooLarge.Code:                   UserDataTooLarge,
	UserDataQuotaExceeded.Code:              UserDataQuotaExceeded,
	CanvasPluginNotFound.Code:               CanvasPluginNotFound,
	CanvasPluginVersionInvalid.Code:         CanvasPluginVersionInvalid,
	CanvasPluginPackageInvalid.Code:         CanvasPluginPackageInvalid,
	CanvasPluginTooLarge.Code:               CanvasPluginTooLarge,
	CanvasPluginQuotaExceeded.Code:          CanvasPluginQuotaExceeded,
	CanvasPluginConflict.Code:               CanvasPluginConflict,
	CanvasPluginConsentRequired.Code:        CanvasPluginConsentRequired,
	CanvasPluginStagingExpired.Code:         CanvasPluginStagingExpired,
	CanvasPluginInstallDisabled.Code:        CanvasPluginInstallDisabled,
	CanvasPluginDependencyMissing.Code:      CanvasPluginDependencyMissing,
	CanvasPluginReferenced.Code:             CanvasPluginReferenced,
	AssistantMemoryConflict.Code:            AssistantMemoryConflict,
	AssistantMemoryUndoUnavailable.Code:     AssistantMemoryUndoUnavailable,
	AssistantMemoryTooLarge.Code:            AssistantMemoryTooLarge,
	UserAIProviderError.Code:                UserAIProviderError,
	ModelNotFound.Code:                      ModelNotFound,
	ChannelNameExists.Code:                  ChannelNameExists,

	UsernameTaken.Code: UsernameTaken, EmailTaken.Code: EmailTaken, TargetTaken.Code: TargetTaken,
	InvalidCredential.Code: InvalidCredential, UserDisabled.Code: UserDisabled,
	WeakPassword.Code: WeakPassword, AgreementRequired.Code: AgreementRequired,
	VerifyCodeInvalid.Code: VerifyCodeInvalid, VerifyRateLimited.Code: VerifyRateLimited,
	BindMethodDisabled.Code: BindMethodDisabled, TargetUnchanged.Code: TargetUnchanged,
	VerifyUnavailable.Code: VerifyUnavailable,

	KeyConflict.Code: KeyConflict, KeyLimitReached.Code: KeyLimitReached,
	// 幂等重放：409 + 首次记录号，调用方据此判断"已受理"。
	IdempotentReplay.Code: IdempotentReplay,
	// SUNO 兼容面七码
	SunoInvalidRequest.Code: SunoInvalidRequest,
	SunoAuth.Code:           SunoAuth,
	SunoPermission.Code:     SunoPermission,
	SunoTaskNotFound.Code:   SunoTaskNotFound,
	SunoConflict.Code:       SunoConflict,
	SunoRateLimited.Code:    SunoRateLimited,
	SunoServerError.Code:    SunoServerError,
	KeyRotateBusy.Code:      KeyRotateBusy, KeyRotateBlocked.Code: KeyRotateBlocked,
	ModelExists.Code: ModelExists, ModelConflict.Code: ModelConflict,
	VendorProtect.Code: VendorProtect, VendorInUse.Code: VendorInUse, VendorExists.Code: VendorExists,
	IconInvalid.Code: IconInvalid,

	AdapterUnavailable.Code: AdapterUnavailable,

	AdapterSpecExists.Code: AdapterSpecExists, AdapterSpecInUse.Code: AdapterSpecInUse,

	AgentDisabled.Code: AgentDisabled, AgentBusy.Code: AgentBusy,
	AgentPlanInvalid.Code: AgentPlanInvalid, AgentProposalNotFound.Code: AgentProposalNotFound,
	AgentProposalConflict.Code: AgentProposalConflict, AgentProposalState.Code: AgentProposalState,
	AgentProposalStale.Code: AgentProposalStale, AgentProposalDrift.Code: AgentProposalDrift,
	AgentOutOfScope.Code:     AgentOutOfScope,
	AgentBudgetExceeded.Code: AgentBudgetExceeded, AgentDocTooLarge.Code: AgentDocTooLarge,
	AgentDocEmpty.Code:          AgentDocEmpty,
	AgentDocBinary.Code:         AgentDocBinary,
	AgentAskExpired.Code:        AgentAskExpired,
	AgentAskAnswered.Code:       AgentAskAnswered,
	AgentAwaitingAnswer.Code:    AgentAwaitingAnswer,
	AgentProbeRequired.Code:     AgentProbeRequired,
	AgentAskInvalid.Code:        AgentAskInvalid,
	AgentDryRunFailed.Code:      AgentDryRunFailed,
	DocVersionConflict.Code:     DocVersionConflict,
	DocPublishBlocked.Code:      DocPublishBlocked,
	ManifestPublishBlocked.Code: ManifestPublishBlocked,
	DocKeyExists.Code:           DocKeyExists,
	AdapterNotRegistered.Code:   AdapterNotRegistered,
	AdapterSpecConflict.Code:    AdapterSpecConflict, AdapterSpecInvalid.Code: AdapterSpecInvalid,
	ChannelConflict.Code: ChannelConflict,

	InvalidAPIKey.Code: InvalidAPIKey, KeyExpired.Code: KeyExpired, KeyDisabled.Code: KeyDisabled,
	KeyIPDenied.Code:         KeyIPDenied,
	InsufficientBalance.Code: InsufficientBalance, ModelNotAllowed.Code: ModelNotAllowed,
	ModalityNotAllowed.Code: ModalityNotAllowed, EndpointUnsupported.Code: EndpointUnsupported,
	PriceNotConfigured.Code: PriceNotConfigured,
	ModelUnavailable.Code:   ModelUnavailable, ServiceUnavailable.Code: ServiceUnavailable,
	InvalidTier.Code: InvalidTier, RequestQuotaExceeded.Code: RequestQuotaExceeded,
	RequestTooLarge.Code: RequestTooLarge,

	TaskNotCancelable.Code: TaskNotCancelable, TaskNotRetryable.Code: TaskNotRetryable,
	ReferenceInvalid.Code: ReferenceInvalid, FileGone.Code: FileGone,
	ArtifactNotReady.Code: ArtifactNotReady, ArtifactNotFound.Code: ArtifactNotFound,
	TaskNotTerminal.Code: TaskNotTerminal, TaskPurgeFailed.Code: TaskPurgeFailed,
	RangeNotSatisfiable.Code: RangeNotSatisfiable,

	CustomTopupDisabled.Code: CustomTopupDisabled, AmountBelowMin.Code: AmountBelowMin,
	BalanceLimitExceeded.Code: BalanceLimitExceeded, OrderNotFound.Code: OrderNotFound,
	OrderNotPaid.Code: OrderNotPaid, OrderRefunded.Code: OrderRefunded,
	OrderRefunding.Code:    OrderRefunding,
	RefundUnsupported.Code: RefundUnsupported, RefundModeInvalid.Code: RefundModeInvalid,
	RefundNotPending.Code: RefundNotPending, RefundNoPaymentID.Code: RefundNoPaymentID,
	RefundEvidenceRequired.Code: RefundEvidenceRequired,
	TopupInProgress.Code:        TopupInProgress, PayMethodDisabled.Code: PayMethodDisabled,
	PayMethodUnavailable.Code: PayMethodUnavailable,
	PaySignInvalid.Code:       PaySignInvalid, RedeemInvalid.Code: RedeemInvalid,
	PackageUnavailable.Code: PackageUnavailable, PackageNameExists.Code: PackageNameExists,
	PackageInUse.Code:    PackageInUse,
	PayGatewayError.Code: PayGatewayError, PayGatewayBusy.Code: PayGatewayBusy,
	PayGatewayUnavailable.Code: PayGatewayUnavailable,
	PayOrderExists.Code:        PayOrderExists, PayNotConfigured.Code: PayNotConfigured,
	OrderNotPayable.Code: OrderNotPayable, PayQRUnavailable.Code: PayQRUnavailable,
	AmountTooLarge.Code: AmountTooLarge,
	RedeemUsed.Code:     RedeemUsed, RedeemExpired.Code: RedeemExpired,
	RedeemCodeConflict.Code: RedeemCodeConflict,
	AffBelowMin.Code:        AffBelowMin,
	AffNothing.Code:         AffNothing,

	NotifyChannelDisabled.Code: NotifyChannelDisabled,
	NotifySendFailed.Code:      NotifySendFailed,

	// 以下 16 条是**补登记**：它们的 Def 早就存在并被 handler 使用，但一直没进
	// registry，导致 `Get(code)` 对它们返回 false。
	//
	// 影响面：`relay/preflight.go` 用 Get 把已知码翻回 Def，未知码才走兜底文案 ——
	// 缺登记的直接表现是"这些错误在中转层被当成陌生命令"。
	// 由 `registry_test.go` 的 TestEveryDefIsRegistered 兜住（它读本文件源码
	// 比对变量名，能发现任何新增 Def 忘登记）。
	//
	// 之所以单独成段而不是就地插入：这 16 条分散在 5 个域里，就地插入会让
	// 一次"补漏"看起来像"改了 5 个域"，review 时反而看不出改了什么。
	AuthUnavailable.Code:        AuthUnavailable,
	RegisterClosed.Code:         RegisterClosed,
	PortalDisabled.Code:         PortalDisabled,
	InviteRequired.Code:         InviteRequired,
	ContactRequired.Code:        ContactRequired,
	ContactVerifyRequired.Code:  ContactVerifyRequired,
	ResetTicketInvalid.Code:     ResetTicketInvalid,
	SessionExpired.Code:         SessionExpired,
	CaptchaRequired.Code:        CaptchaRequired,
	CaptchaInvalid.Code:         CaptchaInvalid,
	CaptchaUnavailable.Code:     CaptchaUnavailable,
	MFAAlreadyEnabled.Code:      MFAAlreadyEnabled,
	MFAChallengeExpired.Code:    MFAChallengeExpired,
	MFACodeInvalid.Code:         MFACodeInvalid,
	MFANotEnabled.Code:          MFANotEnabled,
	MFASetupRequired.Code:       MFASetupRequired,
	PasswordChangeRequired.Code: PasswordChangeRequired,
	LastAdminProtected.Code:     LastAdminProtected,

	// 协议面/网关域（原先是 handler 里的裸字符串，见常量区注释）。
	AsyncStreamConflict.Code:        AsyncStreamConflict,
	B64NotSupportedAsync.Code:       B64NotSupportedAsync,
	InlineImageNotSupported.Code:    InlineImageNotSupported,
	InstrumentalLyricsConflict.Code: InstrumentalLyricsConflict,
	PromptTooLong.Code:              PromptTooLong,
	NotImplemented.Code:             NotImplemented,
	UpstreamTimeout.Code:            UpstreamTimeout,
	UpstreamSubmitAmbiguous.Code:    UpstreamSubmitAmbiguous,
	UpstreamResultUnknown.Code:      UpstreamResultUnknown,
	UpstreamBodyError.Code:          UpstreamBodyError,
	EmptyResponse.Code:              EmptyResponse,
}

// Get 按字符串错误码查找定义。
func Get(code string) (Def, bool) {
	d, ok := registry[code]
	return d, ok
}

// All 返回全量错误定义（按 code 字典序，顺序稳定）。
//
// 存在的理由：对外文案需要能被**枚举扫描**（门户泄漏门禁用例逐条检查 Message），
// 而 registry 是包内私有。没有这个出口，门禁只能靠人工维护一份 Def 清单，
// 新增一个带「渠道」字样的 Def 就悄悄绕过去了。
func All() []Def {
	out := make([]Def, 0, len(registry))
	for _, d := range registry {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out
}

// WithMessage 返回同码同状态、但自定义 message 的错误定义（用于向调用方透出校验细节）。
func (d Def) WithMessage(msg string) Def {
	d.Message = msg
	return d
}

// AsDef 尝试把 error 还原为 Def（service 层返回校验错误、controller 统一映射响应）。
func AsDef(err error) (Def, bool) {
	var d Def
	if errors.As(err, &d) {
		return d, true
	}
	return Def{}, false
}
