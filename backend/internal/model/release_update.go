package model

import "time"

// ReleaseUpdateJob 是一条「一键更新」指令及其执行进度。
//
// 为什么落在 PostgreSQL 而不是 Redis：Redis 在本系统里被定义为**可降级依赖且不备份**
// （Redis 是唯一跨副本状态源），而"管理员已经批准了一次更新"这件事不能因为
// 缓存重启就消失；同时更新的状态必须在 backend 自己被替换重启后仍然可读。
//
// 状态由宿主机上的更新执行器（lingdong-api updater）写入，backend 只负责创建与读取 —— Web 进程始终拿不到
// Docker 控制权，这是本设计的安全边界。
type ReleaseUpdateJob struct {
	ID uint64 `gorm:"primaryKey"`

	// RequestID 是前端生成的一次性 ID：网络重试/连点都带同一个值，用于幂等。
	// 唯一索引在 db/indexes.go（本仓约定：索引不写在 tag 上）。
	RequestID string `gorm:"size:64;not null"`

	// TargetTag 是目标发布版本（git tag）。只允许版本形状的字符集，
	// 因为它会被拼进 git / docker / 脚本参数。
	TargetTag string `gorm:"size:64;not null"`
	// TargetCommit 是 manifest 声明的提交（可选）。给了就必须与 tag 解析结果一致，
	// 否则"tag 被移动过"，按拒绝处理。
	TargetCommit string `gorm:"size:64"`
	// FromVersion 是提交时**后端自己**的版本，不是前端声称的版本。
	FromVersion string `gorm:"size:64"`

	// Executor 决定谁来执行这一行：agent（生产，Docker）或 dev（本地，无 Docker）。
	//
	// 为什么必须落库而不是按环境推断：同一条任务可能被两台机器看到（多副本共库、
	// 多个开发者共用开发库）。没有这一列时，两个执行器会抢同一批任务，
	// 出现"生产任务被开发机执行"的事故。claim 语句按它过滤，一列解决一类问题。
	Executor string `gorm:"size:8;not null;default:agent"`
	// TargetHost 是**投递目标**（空 = 任意一台）。执行的机器按自己的主机名过滤，
	// 保证"点哪台更新哪台"。
	//
	// 注意：截至当前版本，`uq_release_update_active_v2` 仍是**全表唯一**（`((true))`），
	// 所以"多副本各提交一次"还不成立 —— 全库同时只有一条进行中的更新。
	// 按 host 维度的 `uq_release_update_active_v3` 已建但 v2 尚未删除（两段式切换）：
	// 删掉 v2 之后，"每台机器各一个更新位"才真正生效。
	TargetHost string `gorm:"size:128"`

	Status string `gorm:"size:24;not null"`
	Step   string `gorm:"size:32"`
	// StepAt 是"最近一次推进"的时间，由执行器每次 Advance/MarkStaged/Finish 写入。
	//
	// 判死为什么不能只看 last_heartbeat_at：心跳证明的是"进程还活着"，
	// 而进程活着但卡在 docker build / compose up 上时，心跳照样在刷 ——
	// 用"证明活着"的字段判"没有进展"，逻辑上不可能成立。
	StepAt   *time.Time `gorm:"type:timestamptz"`
	Progress int16
	// Mode 决定 agent 执行哪一段：
	//   prepare —— 只下载/构建镜像并校验，结束时 status=staged（不备份、不切容器）；
	//   apply   —— 备份 + 切换 + 体检，使用 staged 行记录的镜像；
	//   oneshot —— 兼容旧前端的 /update：agent 内部依次调用 prepare 与 apply。
	// 之所以要落库而不是靠 status 推断：staged 行本身既可能是 prepare 的产物，
	// 也可能是 oneshot 的中间态，只有 mode 能区分"接下来该做什么"。
	Mode string `gorm:"size:16;not null;default:oneshot"`
	// Message 是给人看的一句话（≤200 字符，写入前去换行）。
	Message string `gorm:"size:512"`
	// FailureDetail 是失败瞬间的现场快照（命令输出尾部 + 容器/健康状态），
	// 仅供管理台展开查看；写入前已脱敏并截断。成功任务为空。
	FailureDetail string `gorm:"type:text"`
	// FailureCode 是机器可判的原因码（见 releaseupdate 的常量）。
	FailureCode string `gorm:"size:32"`

	// RollbackRef 在**切换前**就写好：镜像 ID 优先（tag 可以被覆盖，ID 不会）。
	RollbackRef    string `gorm:"size:128"`
	RollbackKind   string `gorm:"size:16"` // image | tag
	RollbackResult string `gorm:"size:16"` // ok | failed | skipped
	BackupPath     string `gorm:"size:512"`

	// StagedAt/StagedImage 只在 status=staged 的行上有意义。
	//
	// 为什么不复用 RollbackRef：那个字段的语义是"回滚到哪"，由 apply 阶段写；
	// staged_image 的语义是"这次要装哪个镜像"，由 prepare 阶段写。两者方向相反，
	// 混用会让回滚时拿错镜像。
	StagedAt    *time.Time `gorm:"type:timestamptz"`
	StagedImage string     `gorm:"size:128"`

	// DataEpochBefore/After 由 agent **直接查库**取，不读 deploy/.release：
	// 那个文件在切换前就被写成新版本，用它比前后会永远得出"没变"。
	DataEpochBefore string `gorm:"size:96"`
	DataEpochAfter  string `gorm:"size:96"`

	AgentHost string `gorm:"size:128"`

	RequestedBy uint64     `gorm:"not null"`
	RequestedAt time.Time  `gorm:"type:timestamptz;not null"`
	StartedAt   *time.Time `gorm:"type:timestamptz"`
	// LastHeartbeatAt 由执行器的**独立 goroutine** 每 10s 刷新，且每次
	// Advance/MarkStaged/Finish 也会顺带刷一次。
	//
	// 为什么是 goroutine 而不是子进程：Go 里构建是 `exec.Command` 阻塞，goroutine
	// 不受影响（旧 shell 实现必须开子进程，因为 bash 是单线程的）。
	// 判"有没有进展"看 StepAt，不看这里 —— 心跳只证明"进程还活着"。
	LastHeartbeatAt *time.Time `gorm:"type:timestamptz"`
	FinishedAt      *time.Time `gorm:"type:timestamptz"`

	Attempt int
	// ResultAuditedAt 让"终态补写审计"在反复读的情况下只写一次。
	ResultAuditedAt *time.Time `gorm:"type:timestamptz"`
}

func (ReleaseUpdateJob) TableName() string { return "release_update_jobs" }

// ReleaseAgentState 是宿主机更新程序的单行心跳（id 恒为 1）。
//
// 为什么值得一张表：没有它就无法回答"这台机器到底装没装更新程序"。
// 这是交付时最常见的故障（忘了装/没启服务），症状是"点了没反应"——
// 比"点了报错"难排查得多。放 Redis 不行：Redis 挂了就答不出来，而
// "要不要允许提交更新"不该依赖一个可降级组件。
type ReleaseAgentState struct {
	ID int16 `gorm:"primaryKey"`
	// Executor 是这条心跳的**种类**：agent（生产）或 dev（本地）。
	// 后端据此知道"在线的是谁"，并把新任务投给它 —— 不再靠 APP_ENV 猜。
	Executor string `gorm:"size:8;not null;default:agent"`
	Host     string `gorm:"size:128"`
	// Version 是**协议版本**（AgentModeVersion），不是二进制版本。
	Version string `gorm:"size:64"`
	// BuildVersion 是执行器二进制自己的构建号（controller.Version）。
	// 与 Version 分开：协议版本决定"懂不懂两段式"，构建号决定"要不要先升级执行器"。
	BuildVersion string    `gorm:"size:64"`
	RepoPath     string    `gorm:"size:512"`
	CurrentTag   string    `gorm:"size:64"`
	SeenAt       time.Time `gorm:"type:timestamptz;not null"`
}

func (ReleaseAgentState) TableName() string { return "release_agent_state" }

// ReleaseSeen 是「本库见过的最高发布版本」的单行水位。
//
// 为什么需要它：发布清单托管在 CDN 后面，实测出现过**发版后 raw 源连续十几分钟
// 仍返回旧清单**。旧逻辑把"清单版本低于当前"直接当成"已是最新"，于是：
//   - 管理员以为没更新，实际新版本已经发了；
//   - 更糟的是，若清单被回退到更旧的版本，"降级"会被伪装成"正常"。
//
// TUF 把这类问题叫 rollback attack，最小对策就是客户端记住见过的最高版本。
//
// 它不是"当前版本"的真相（那是 /api/health），只是**观察水位**：
// 只增不减，且每次成功抓到清单时更新。
type ReleaseSeen struct {
	ID             int16     `gorm:"primaryKey"`
	HighestVersion string    `gorm:"size:64"`
	HighestCommit  string    `gorm:"size:64"`
	UpdatedAt      time.Time `gorm:"type:timestamptz;not null"`
}

func (ReleaseSeen) TableName() string { return "release_seen" }
