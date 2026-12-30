package worker

// Jobs 返回 Worker 的全部定时任务（S7：异步任务轮询；S8：文件/产物到期清理；S9：订单过期关单；
// S11：usage_daily 聚合、数据保留维护、渠道熔断探测；虎皮椒接入：主动查单与退款结果兜底；
// B7：任务保留策略与容量体检）。
//
// 注意 order_expire 与 order_query 的执行顺序**不可依赖**：两个 Job 各自按自己的节拍跑，
// 它们的互斥靠 SQL 条件（order_expire 对虎皮椒订单只关「超出补查窗口」的），
// 而不是靠注册顺序。同理 task_retention 与 artifact_purge 也在删同一批 files 行，
// 但两者都是「按条件删、失败跳过」，谁先跑都不会删错（都会跳过已被对方删掉的行）。
func Jobs() []Job {
	return []Job{
		// 任务链路三个 Job 各自独立（B7-5）：轮询出站、到期推进、孤儿回收互不挤占。
		NewTaskPollingJob(), NewTaskExpireJob(), NewTaskOrphanJob(),
		// 终态复查（W1）：捞出「已判失败、上游其实成功」的任务。
		// 必须独立于任务链路那三个：它要按 recheck_at 排序（另一条索引）。
		NewTaskRecheckJob(),
		NewTaskReclaimJob(), NewUsageReclaimJob(), NewFilePurgeJob(), NewLongTermPurgeJob(), NewArtifactPurgeJob(),
		// 产物补转存：SUCCESS 路径转存失败的条目（f=0）在终态后没有任何路径会重试，
		// 真机实测 SUNO 两次任务各丢 1 首。只补交付、不补账（结算金额已定）。
		NewArtifactRepairJob(),
		NewOrderExpireJob(), NewOrderQueryJob(), NewOrderRefundQueryJob(), NewUsageRollupJob(), NewUsageArchiveJob(),
		NewChannelProbeJob(), NewReconcileJob(),
		NewTaskRetentionJob(), NewCapacityJob(), NewCallIOPurgeJob(),
		// 孤儿对账：enforce（受管前缀/严格形状/48h/台账四道闸）。
		NewStorageGCJob(),
		// 计价配置体检：坏价目行只在启动日志出现过一次，运行期必须能被看板发现。
		NewSpecPriceGuardJob(),
		NewAgentRunReclaimJob(),
		// 探测凭据回收：过期 7 天后删（过期行是"上周为什么没探通"的唯一证据）。
		NewAgentDryRunCleanupJob(),
		// 认证数据回收：过期会话 / 超保留期的认证事件 / 用过的备份码。
		NewAuthCleanupJob(),
		// 自动检查新版本（30 分钟一次，只做出站抓清单，不做更新动作）。
		// 没有它，"有没有新版本"就只取决于管理员有没有点过「检查更新」——
		// 而进程内缓存在重启后是空的，侧栏红点永远不会自己出现。
		NewReleaseCheckJob(),
		// 画布插件包清理：对象目录按 sha256 引用计数回收，暂存目录按 TTL 删除。
		NewCanvasPluginGCJob(),
		// 画布执行面回收：过期租约退回 queued、过期邮箱消息与离线节点清理。
		NewCanvasJobReaperJob(),
		// 统一任务内核：派发排队任务与回收过期租约。
		NewCanvasTaskDispatchJob(),
		NewCanvasTaskReapJob(),
		// 长期文件完整性对账：清理空壳素材/附件行，并把无 owner 的长期文件登记待清理。
		NewLongTermIntegrityJob(),
		// 长期文件待清理队列：owner 行已删但对象/长期文件行未清掉的，反复真删到确认消失。
		NewCanvasMediaPendingDeleteJob(),
		// 通用对象待删队列：业务行已删但对象删除失败的登记，反复真删到确认消失。
		NewStoragePendingDeleteJob(),
		// 画布项目残留兜底：项目已删除但执行面行/媒体映射/磁盘目录仍在的，按项目收敛清理。
		NewCanvasProjectOrphanJob(),
		// 画布 blob 生命周期：无引用 blob 墓碑化、确认删除对象后清行、桶无主对象对账。
		NewCanvasBlobGCJob(),
		// 作品发布分片会话：周期清理过期会话/分片对象（不再只靠新建会话惰性触发）。
		NewWorkUploadSessionGCJob(),
		// 智能体会话内部运行态：清理超期 .agent/sessions/**，避免长期占满内部上限。
		NewAgentSessionCleanupJob(),
		// 语音音色状态同步：刷新处理中音色状态并重试 deleting 音色的上游删除。
		NewAudioVoiceSyncJob(),
		// 音频标注任务：轮询专用 audio_caption_tasks，后台下载/校验/归一化结果并结算。
		NewAudioCaptionPollJob(),
	}
}
