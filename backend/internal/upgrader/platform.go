// Package upgrader 是一键更新的**执行器**：领取任务、准备产物、切换、回退、回写进度。
//
// 它有两种宿主形态，共用同一份骨架（本包 loop.go），只在"准备/记录回退点/切换/回退"
// 四个动作上分叉（Platform 接口）：
//
//   - 本地（平台 dev）：后端启动时自动拉起 `lingdong-api updater` 子进程；
//     准备 = 在独立 worktree 里 go build，切换 = rename exe + 重启进程。
//   - 生产（平台 agent）：systemd 常驻 `lingdong-api updater`；
//     准备 = 调 deploy/scripts/tag-release.sh --stage 拉/构建镜像，
//     切换 = 调 deploy/scripts/upgrade.sh --from-staged。
//
// 为什么必须是独立进程而不是后端内的 goroutine：apply 要杀掉后端并替换它的二进制，
// 而"新版起不来"时必须还有活着的进程做回滚。进程内做不到这两件事。
//
// 边界：本包不定义状态/失败码/进度常量 —— 那些全部来自 releaseupdate 包。
// 执行器只**引用**它们，绝不在自己这里重写字面量（写一份就等于埋第二个真相源）。
package upgrader

import (
	"context"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"lingdong-api/internal/model"
	"lingdong-api/internal/service/releaseupdate"
)

// 默认时长。都能被 flag / 环境变量覆盖，但默认值必须能覆盖"慢机器 + 冷编译"。
const (
	// defaultInterval 是空闲时的轮询间隔。5s 与旧脚本一致：短到"点完更新有反应"，
	// 长到不会把库打满。领到任务时不会等这个间隔。
	defaultInterval = 5 * time.Second
	// heartbeatEvery 是任务期间的进度心跳间隔。后端 90s 判死，10s 留 9 次余量。
	heartbeatEvery = 10 * time.Second
	// agentSeenEvery 是节点心跳间隔。后端 60s 判"在线"，15s 留 4 次余量。
	agentSeenEvery = 15 * time.Second
	// leaseEvery 是父进程租约的刷新间隔（见 Supervise）。
	leaseEvery = 10 * time.Second
	// dbOpTimeout 是执行器单次数据库操作的预算。
	//
	// 主循环是单线程的：一次没有 deadline 的查询被网络/锁挂住，心跳就再也不更新，
	// 管理台会一直显示"更新程序没在运行"，而进程其实还活着。
	dbOpTimeout = 8 * time.Second
	// healthTimeout 是切换后等新版本健康的预算。冷启动要建连接池、加载配置，
	// 大库迁移也可能落在这段窗口里；300s 与 upgrade.sh 的手工路径同口径。
	//
	// 自动更新路径上这是**唯一**一次健康等待：upgrade.sh 以 --no-health 调用，
	// 脚本只在"容器建出来就崩"时快速失败，版本/DB/依赖由这里统一判定。
	healthTimeout = 300 * time.Second
)

// portFreeTimeout 是等旧进程释放监听端口的预算。
//
// 按平台取值而不是全局一个数：
//   - Windows 用 taskkill /F 强杀，15s 足够；
//   - Unix 的后端有 65s 优雅停机预算（在途请求排空 + 连接池关闭），
//     只等 15s 会把"正在正常退出"误判成"端口被占用"，进而让切换失败。
func portFreeTimeout() time.Duration {
	if runtime.GOOS == "windows" {
		return 15 * time.Second
	}
	return 65 * time.Second
}

// Stage 是"已就绪、重启即生效"的产物描述。
//
// 它必须能从任务行**重建**：prepare 与 apply 是两个进程、两次执行，
// 中间隔着用户按下"重启"的那一下。把 Stage 只放在内存里，apply 就永远拿不到。
type Stage struct {
	Tag    string
	Commit string
	// Artifact 本地是 exe 绝对路径，生产是本地镜像引用（repo:tag）。
	Artifact string
}

// StageFromJob 从任务行重建 Stage。
//
// 唯一来源是 `staged_image` + `target_tag` + `target_commit`：执行器在 prepare
// 结束时把产物位置写进 staged_image，apply 时不猜、不重算。
func StageFromJob(job *model.ReleaseUpdateJob) (Stage, error) {
	if job == nil {
		return Stage{}, errNoJob
	}
	if job.StagedImage == "" {
		return Stage{}, ErrNoArtifact
	}
	commit := job.TargetCommit
	if commit == "" {
		commit = job.TargetTag
	}
	return Stage{Tag: job.TargetTag, Commit: commit, Artifact: job.StagedImage}, nil
}

// RollbackRef 是"回退到哪"的描述，最终落进 `rollback_ref` 列。
type RollbackRef struct {
	// Kind 是 releaseupdate.RollbackKindImage / RollbackKindFile。
	Kind string
	// Value 由 Format* 生成：镜像是镜像引用，本地文件是 `path#commit`。
	Value string
}

// Platform 是本地与生产的唯一分叉点。
//
// 四个动作之外的一切（claim、心跳、状态推进、tag 校验、数据指纹比对、健康等待）
// 都在 loop.go 里只写一份 —— 一旦把骨架也塞进接口，两侧就会开始各改各的。
type Platform interface {
	// Kind 返回 releaseupdate.ExecutorDev / ExecutorAgent。
	Kind() string
	// Capture 在**任何破坏性动作之前**记录回退点。
	Capture(ctx context.Context, job *model.ReleaseUpdateJob) (RollbackRef, error)
	// Prepare 把目标版本准备成"重启即生效"的产物（所有重活都在这里）。
	Prepare(ctx context.Context, job *model.ReleaseUpdateJob) (Stage, error)
	// Backup 在切换前留一份可恢复的数据快照，返回产物路径（本地无此概念，返回空）。
	//
	// 为什么它必须是一个显式动作而不是藏在 Switch 里：`backup_path` 列与
	// "epoch 变了但没备份就不许自动回滚"这条判定都依赖它（见 §7），
	// 藏进 Switch 就只能靠猜。生产调 backup.sh，本地是空实现 ——
	// 本地的"备份"就是 .prev 那份旧二进制，已在 Switch 里保留。
	Backup(ctx context.Context, job *model.ReleaseUpdateJob) (string, error)
	// Switch 用已就绪的产物切换。失败由调用方决定是否回滚。
	Switch(ctx context.Context, st Stage) error
	// Rollback 只尝试一次，不递归、不再回滚。
	//
	// 带 job 是因为回滚要按任务还原"回滚前的现场"（例如生产侧的
	// `deploy/.release` 备份文件按 jobID 命名），只靠 ref 认不出来。
	Rollback(ctx context.Context, job *model.ReleaseUpdateJob, ref RollbackRef) error
}

// stageVerifier 是 Platform 的**可选**能力：切换前复核"库里的产物记录"与"磁盘上
// 的真实产物"一致。只有生产需要（它有两个来源：DB 的 staged_image 与磁盘的
// `.release.staged`），本地按 tag 找文件不会分叉，所以不强制实现。
type stageVerifier interface {
	VerifyStage(ctx context.Context, job *model.ReleaseUpdateJob, st Stage) error
}

// selfUpgrader 是 Platform 的**可选**能力：切换成功并把自身换成新版本。
//
// 只有生产需要（执行器由 systemd 常驻，重拉的是"那个文件"）。
// 本地不实现：它的退出由后端 supervisor 用新 exe 重新拉起（见 supervise.go），
// 在 Windows 上覆盖运行中的 exe 本来也不允许。
type selfUpgrader interface {
	SelfUpgrade(ctx context.Context, st Stage) error
}

// imagePruner 是 Platform 的**可选**能力：回收不再需要的旧镜像。
//
// 只有生产有"镜像"这个概念（本地更新换的是一个 exe）。不回收的后果不是"多占几个 GB"，
// 而是十几版之后撞上 disk_low，那时连回滚都可能因磁盘满而失败。
type imagePruner interface {
	PruneImages(ctx context.Context)
}

// staleCleaner 是 Platform 的**可选**能力：启动时兜底清理非当前/非回滚/非暂存的旧资源。
type staleCleaner interface {
	CleanupStale(ctx context.Context)
}

// Params 是执行器运行所需的全部环境事实，由 Main 从配置与平台推导后注入。
type Params struct {
	// Kind 是 releaseupdate.ExecutorDev / ExecutorAgent。
	Kind string
	// RepoRoot 是 git 仓库根（`git rev-parse --show-toplevel` 的结果）。
	RepoRoot string
	// BackendDir 是 go build 的工作目录（本地）。
	BackendDir string
	// DeployDir 是 deploy/ 目录（生产调 scripts/* 用）。
	DeployDir string
	// DevDir 是本地运行目录（stage / logs / run / backups）。
	DevDir string
	// ToolsDir 是本地运行期产物目录（LD_TOOLS，默认仓库内 .dev）。
	//
	// 后端的规范二进制放在 `<ToolsDir>/bin/lingdong-api(.exe)` —— 这个位置是
	// scripts/dev.ps1 定义的（`$BackendExe`），不是本包发明的。执行器必须用**同一个**
	// 路径：两条启动路径指向两个文件时，更新换掉的那个文件根本没人执行。
	ToolsDir string
	// HealthURL 形如 http://127.0.0.1:8080。
	HealthURL string
	// BackendPID 是当前后端进程号；0 表示未知（手动 --once 时需要按端口反查）。
	BackendPID int
	// Env 是**需要显式传给子进程**的敏感变量（conf.ChildEnv 的结果）。
	// 主进程在 Load 之后已经把它们从自己的环境里删掉了。
	Env []string
	// Interval 是空闲轮询间隔。
	Interval time.Duration
	// Once 为真时只跑一轮：领到就做、领不到就退出（排障与真机演练用）。
	Once bool
	// DryRun 为真时只打印计划，不做任何写操作。
	DryRun bool
	// ArchiveBaseURL 是发布包下载根（如 GitHub archive/refs/tags）。
	// 生产更新不依赖 git：按 TAG 拼出 <base>/<tag>.tar.gz。
	ArchiveBaseURL string
}

// ExePath 返回本地规范二进制路径。
//
// "规范"的意思是：**执行器与后端都从这里启动**。它带来一个硬约束 ——
// 更新时不能覆盖这个文件（执行器自己正从它运行），只能 rename。
func (p *Params) ExePath() string {
	name := "lingdong-api"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(p.ToolsDir, "bin", name)
}

// PrevExePath 是切换过程中的中间态：旧二进制先被改名到这里，再落新的。
//
// 它同时承担两个职责（因此不留第二份备份）：切换失败时回滚从这里取回，
// 替换过程中被 kill 时由启动自检（reconcileSelf）从这里恢复。
//
// 不承诺"原子"：`rename(exe→prev)` 与 `rename(staged→exe)` 之间存在一个
// `exe` 路径缺失的窗口。原子性买不到（两次 rename 无法合并），能承诺的是
// **任一时刻 `exe` 或 `.prev` 至少有一个可用** —— 这正是启动自检的依据。
func (p *Params) PrevExePath() string { return p.ExePath() + ".prev" }

// StageDir 存放 prepare 阶段编译出来的二进制。
func (p *Params) StageDir() string { return filepath.Join(p.DevDir, "stage") }

// LogDir 存放 updater 与 backend 的日志（后端 stdout 重定向到这里）。
func (p *Params) LogDir() string { return filepath.Join(p.DevDir, "logs") }

// RunDir 存放租约文件。
func (p *Params) RunDir() string { return filepath.Join(p.DevDir, "run") }

// hostname 是写进心跳表的机器标识。
//
// 注意区分：**协议版本**写 releaseupdate.AgentModeVersion（整数串），
// 不是二进制版本。后端用 `Atoi(version) >= 2` 判断执行器懂不懂两段式，
// 写成 "v2.5.0" 会让它解析失败并把更新永久判成 agent_outdated。
func protocolVersion() string { return strconv.Itoa(releaseupdate.AgentModeVersion) }
