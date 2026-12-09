package releaseupdate

// 失败码（`release_update_jobs.failure_code`）的**唯一取值集合**。
//
// 一个码同时被三方约束：执行器写、后端写、前端 `phaseCopy.ts` 的 `FAIL_HINT` 查表。
// 新增一个码必须同时做三件事，少一件就会在界面上退化成"看服务器日志"：
//
//  1. 在这里加常量，并在注释末尾标注**谁写**：`[dev]` 本地执行器 / `[agent]` 生产执行器 / `[backend]` 后端自身；
//  2. 在 `web/src/components/admin/release/phaseCopy.ts` 的 `FAIL_HINT` 补文案；
//  3. `scripts/check-ui-contracts.ps1` 会解析本文件并逐个校验 `FAIL_HINT` 覆盖了它。
//
// 为什么不复用 HTTP 错误码体系：那个码描述"这次请求怎么失败了"，而这个码描述
// "这台机器上的更新停在哪一步、要不要人工介入"。两者生命周期完全不同 —— 更新
// 失败的码要在库里留 200 条历史，供事后定位。
//
// 历史包袱：曾有三套并行写法（`dev_dirty_worktree` / `dirty_worktree` /
// `interrupted`），同一个故障在两侧显示成不同文案。现已合并，见各自的注释。
const (
	// CodeTagInvalid 版本号形状不合法 —— 它会被拼进 `git checkout` 与镜像名。 [dev,agent]
	CodeTagInvalid = "tag_invalid"
	// CodeTagNotFound 远端没有这个 tag（版本号合法的前提下）。 [dev,agent]
	CodeTagNotFound = "tag_not_found"
	// CodeCommitMismatch tag 指向的提交与发布清单里声明的不一致。 [dev,agent]
	CodeCommitMismatch = "commit_mismatch"
	// CodeDirtyWorktree 工作区有未提交改动，拒绝在别人的半成品上构建。
	// 本地曾是 `dev_dirty_worktree`，与生产同义不同名，已合并。 [dev,agent]
	CodeDirtyWorktree = "dirty_worktree"
	// CodeFetchFailed 拉取远端失败（网络或凭据），无法确认 tag 是否存在。 [dev,agent]
	CodeFetchFailed = "fetch_failed"
	// CodeCheckoutFailed 检出目标提交失败（浅克隆、对象缺失、工作区被占用）。 [dev,agent]
	CodeCheckoutFailed = "checkout_failed"
	// CodePreflightFailed 切换前的体检未通过（配置、密钥、编排可解析）。 [dev,agent]
	CodePreflightFailed = "preflight_failed"
	// CodeDiskLow 可用磁盘低于安全阈值。生产 12GB，本地 2GB —— 同码不同阈值。 [dev,agent]
	CodeDiskLow = "disk_low"
	// CodeBuildFailed 准备新版本产物失败（本地编译 / 生产构建或拉取镜像）。 [dev,agent]
	CodeBuildFailed = "build_failed"
	// CodeBuildTimeout 准备产物因命令预算耗尽而超时（机器太慢或网络太慢）。
	// 与 build_failed 分开：超时换个时间重试有意义，编译错误要看构建输出。 [dev,agent]
	CodeBuildTimeout = "build_timeout"
	// CodeBackupFailed 破坏性动作前的备份失败。"没有备份就不升级"。 [dev,agent]
	CodeBackupFailed = "backup_failed"
	// CodeSwitchFailed 切换失败，且已确认服务仍停在旧版本（无需回滚）。 [dev,agent]
	CodeSwitchFailed = "switch_failed"
	// CodePortConflict 切换时宿主端口已被其它进程/项目占用（compose 报 address already in use）。 [agent]
	CodePortConflict = "port_conflict"
	// CodeDockerUnavailable Docker 守护不可用，脚本无法切换容器。 [agent]
	CodeDockerUnavailable = "docker_unavailable"
	// CodeDbAuthFailed 新版本连库认证失败（口令/角色不匹配，常见 28P01）。 [agent]
	CodeDbAuthFailed = "db_auth_failed"
	// CodeMigrationFailed 新版本启动时数据迁移失败。 [agent]
	CodeMigrationFailed = "migration_failed"
	// CodeContainerExited 新容器建出来后退出/不健康，但未命中更具体的原因。 [agent]
	CodeContainerExited = "container_exited"
	// CodeVerifyFailed 切换后健康校验不通过（新版本起来了但不健康）。 [dev,agent]
	CodeVerifyFailed = "verify_failed"
	// CodeRollbackUnavailable 想回滚但找不到可用回退材料（镜像已被清理 / 备份文件缺失）。 [dev,agent]
	CodeRollbackUnavailable = "rollback_unavailable"
	// CodeRollbackFailed 回滚动作本身失败 —— 服务可能停在新旧之间，需人工介入。 [dev,agent]
	CodeRollbackFailed = "rollback_failed"
	// CodeDataEpochChanged 数据迁移指纹变了：新代码已迁移库，回滚会变成"旧代码 + 新库"。
	// 这种情况**不自动回滚**，交人工判断。 [dev,agent]
	CodeDataEpochChanged = "data_epoch_changed"

	// CodeDepsFailed 依赖安装失败（`go mod download` / `pnpm install`）。
	// 只有本地会做这一步，生产是拉镜像，依赖在构建期就固定了。 [dev]
	CodeDepsFailed = "deps_failed"

	// CodeAgentOffline 提交时/排队中没人领取：更新程序没装、没起，或连不上库。 [backend]
	CodeAgentOffline = "agent_offline"
	// CodeAgentLost 执行中进程失联（心跳超时）：容器/进程可能没动，允许再点一次。 [backend]
	CodeAgentLost = "agent_lost"
	// CodeInterruptedDuringSwitch 在切换窗口内失联：服务可能停在"旧已停、新未起"，
	// **不能**自动重试。它取代了旧脚本里含混的 `interrupted`。 [backend]
	CodeInterruptedDuringSwitch = "interrupted_during_switch"
	// CodeAgentStalled 进程还活着（心跳新鲜）但长时间没有推进（step_at 不动）。
	// 它补的正是前三条判死规则的空洞：主流程卡死时心跳照刷，前三条全部失效。 [backend]
	CodeAgentStalled = "agent_stalled"
	// CodeStagedExpired 暂存包超过 7 天没被应用，已回收。 [backend]
	CodeStagedExpired = "staged_expired"
	// CodeStagedWriteFailed 产物已就绪但"暂存"状态没写进库。
	// 它不是"更新包坏了"：包在磁盘/镜像里是好的，只是任务行没记住。
	// 不落终态的后果是任务停在 building，90 秒后被判 agent_lost 并触发同版本防抖。 [dev,agent]
	CodeStagedWriteFailed = "staged_write_failed"
	// CodeCancelled 管理员主动取消（仅 queued）或丢弃暂存（staged）。
	// 取消不是故障：复用 failed 会触发同版本 10 分钟防抖。 [backend]
	CodeCancelled = "cancelled"
)

// AllCodes 返回全部失败码。
//
// 消费方是契约测试：`codes_test.go` 断言无重复字面量、每个常量都带 scope 注释。
// 运行期不需要它 —— 前端契约由 `check-ui-contracts.ps1` 静态解析本文件，不走这个函数。
func AllCodes() []string {
	return []string{
		CodeTagInvalid, CodeTagNotFound, CodeCommitMismatch, CodeDirtyWorktree,
		CodeFetchFailed, CodeCheckoutFailed, CodePreflightFailed, CodeDiskLow,
		CodeBuildFailed, CodeBuildTimeout, CodeBackupFailed, CodeSwitchFailed, CodeVerifyFailed,
		CodePortConflict, CodeDockerUnavailable, CodeDbAuthFailed, CodeMigrationFailed, CodeContainerExited,
		CodeRollbackUnavailable, CodeRollbackFailed, CodeDataEpochChanged,
		CodeDepsFailed,
		CodeAgentOffline, CodeAgentLost, CodeInterruptedDuringSwitch,
		CodeStagedExpired, CodeStagedWriteFailed, CodeCancelled,
		CodeAgentStalled,
	}
}
