package upgrader

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/db"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/releaseupdate"
)

// Main 是 `lingdong-api updater` 的入口。
//
// 为什么是同一个二进制的一个子命令，而不是第二个程序：执行器必须与后端**同源**。
// 拆成两个二进制就会出现"执行器 v2.4、后端 v2.6"的组合，而更新逻辑本身在变
// （两段式、失败码、进度刻度）—— 版本错配的表现是"更新卡在一个没人认识的状态"。
// 同源之后，切换完成时执行器自然拿到了新版逻辑。
func Main(argv []string) int {
	fs := flag.NewFlagSet("updater", flag.ContinueOnError)
	var (
		once       = fs.Bool("once", false, "只跑一轮：领到任务就做，领不到就退出（排障用）")
		dryRun     = fs.Bool("dry-run", false, "只打印将执行的命令，不做任何写操作")
		kind       = fs.String("kind", "", "执行器种类 dev|agent（默认按 APP_ENV 推断）")
		interval   = fs.Duration("interval", defaultInterval, "空闲时的轮询间隔")
		backendPID = fs.Int("backend-pid", 0, "要停止/重启的后端进程号（默认取 LD_BACKEND_PID）")
		healthURL  = fs.String("health-url", "", "健康检查根地址（默认按 LD_BACKEND_ADDR 推导）")
		repoRoot   = fs.String("repo", "", "仓库根目录（默认用 git 反查当前目录）")
	)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "用法：lingdong-api updater [选项]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(argv); err != nil {
		return 2
	}

	// 执行器只需要持锁连接 + 少量查询；与后端共用默认 100 会在
	// 默认 max_connections=100 的 PG 上互相挤兑，DB 一忙心跳就消失。
	if os.Getenv("LD_DB_MAX_OPEN") == "" {
		_ = os.Setenv("LD_DB_MAX_OPEN", "6")
	}
	if os.Getenv("LD_DB_MAX_IDLE") == "" {
		_ = os.Setenv("LD_DB_MAX_IDLE", "2")
	}

	env := loadEnvForUpdater(*kind, *repoRoot)
	logger.Init(env.LogLevel)
	defer logger.Sync()
	log := logger.L()
	reconcileSelf()

	p, err := buildParams(env, *kind, *interval, *backendPID, *healthURL, *repoRoot, *once, *dryRun)
	if err != nil {
		log.Error("更新执行器参数不完整", zap.Error(err))
		return 2
	}
	log.Info("更新执行器启动",
		zap.String("kind", p.Kind), zap.String("repo", p.RepoRoot),
		zap.String("health", p.HealthURL), zap.Bool("once", p.Once), zap.Bool("dry_run", p.DryRun))

	gdb, err := openUpdaterDB(env, p, log)
	if err != nil {
		log.Error("连接数据库失败（更新任务表不可读写）", zap.Error(err))
		return 1
	}

	runner, err := NewRunner(p, gdb)
	if err != nil {
		log.Error("装配执行器失败", zap.Error(err))
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runner.Run(ctx); err != nil {
		log.Error("更新执行器异常退出", zap.Error(err))
		return 1
	}
	return 0
}

// reconcileSelf 修掉"上次替换执行器时被杀"留下的现场。
//
// 三种可能的状态，各有不同处置：
//   - self 在：正常（顺手清掉可能残留的 .next）；
//   - self 不在、.next 在：替换做了一半（rename 前被杀）→ 把 next 就位；
//   - self 不在、next 也不在、.prev 在：新品被删/损坏 → 从 .prev 恢复。
//
// `platform.go` 的注释一直承诺"启动时从 .prev 恢复"，但没有代码实现它。
// 没有这段，一次断电就要人工 scp 一个二进制上去 —— 而那时连执行器都没了。
func reconcileSelf() {
	self, err := os.Executable()
	if err != nil {
		return
	}
	next, prev := self+".next", self+".prev"
	if _, err := os.Stat(self); err == nil {
		_ = os.Remove(next) // 半截下载，留着只会在下次自升级时干扰
		return
	}
	if _, err := os.Stat(next); err == nil {
		if err := os.Rename(next, self); err == nil {
			_ = os.Chmod(self, 0o755)
			logger.L().Warn("执行器二进制缺失，已用半完成的 .next 补回", zap.String("self", self))
			return
		}
	}
	if _, err := os.Stat(prev); err != nil {
		return
	}
	if err := copyFile(prev, self); err != nil {
		logger.L().Warn("从 .prev 恢复执行器失败（需人工重装）", zap.Error(err))
		return
	}
	_ = os.Chmod(self, 0o755)
	logger.L().Warn("执行器二进制缺失，已从 .prev 恢复", zap.String("self", self))
}

// loadEnvForUpdater 在 dev 形态下优先读仓库里的 `backend/.env`。
//
// 为什么：本地库地址写在 `backend/.env`（gitignored），而 `godotenv.Load()` 默认
// 只读**当前目录**。执行器若从仓库根启动（计划任务、手工 `updater --once`），
// 会得到空 DATABASE_URL 并直接退出 —— 旧 ps1 实现是显式读那个文件的，重写时不能丢。
//
// 生产（agent）不做这个兜底：生产读的是 systemd 的 EnvironmentFile，
// 让生产去读仓库里的 .env 反而会把开发配置带进去。
func loadEnvForUpdater(kind, repoRoot string) conf.Env {
	if kind == "" {
		kind = releaseupdate.ExecutorForEnv(os.Getenv("APP_ENV"))
	}
	if kind != releaseupdate.ExecutorDev {
		return conf.Load()
	}
	root := repoRoot
	if root == "" {
		if r, err := gitToplevel(); err == nil {
			root = r
		}
	}
	if root == "" {
		return conf.Load()
	}
	// 当前目录已经有 .env 就按常规来（调用方显式 cd 到 backend/ 的场景）。
	if _, err := os.Stat(".env"); err == nil {
		return conf.Load()
	}
	p := filepath.Join(root, "backend", ".env")
	if _, err := os.Stat(p); err != nil {
		return conf.Load()
	}
	return conf.LoadPath(p)
}

// buildParams 把"注入的 + 环境里的 + 能反查到的"合成一份运行事实。
//
// 解析失败一律返回错误而不是给个"看起来能用"的默认值：执行器在错误的仓库根上
// 工作，会 git checkout 别人的工作区 —— 那比拒绝启动危险得多。
func buildParams(env conf.Env, kind string, interval time.Duration, backendPID int,
	healthURL, repoRoot string, once, dryRun bool) (*Params, error) {

	if kind == "" {
		kind = releaseupdate.ExecutorForEnv(env.AppEnv)
	}
	if kind != releaseupdate.ExecutorDev && kind != releaseupdate.ExecutorAgent {
		return nil, fmt.Errorf("未知的执行器种类 %q（只能是 dev 或 agent）", kind)
	}
	if interval <= 0 {
		interval = defaultInterval
	}
	if repoRoot == "" {
		root, err := gitToplevel()
		if err != nil {
			return nil, fmt.Errorf("当前目录不是 git 仓库，无法确定仓库根（用 --repo 指定）: %w", err)
		}
		repoRoot = root
	}

	p := &Params{
		Kind:           kind,
		RepoRoot:       repoRoot,
		BackendDir:     filepath.Join(repoRoot, "backend"),
		DeployDir:      filepath.Join(repoRoot, "deploy"),
		DevDir:         filepath.Join(repoRoot, ".dev"),
		ToolsDir:       toolsDir(repoRoot),
		HealthURL:      resolveHealthURL(kind, repoRoot, healthURL),
		BackendPID:     backendPID,
		Env:            conf.ChildEnv(env),
		Interval:       interval,
		Once:           once,
		DryRun:         dryRun,
		ArchiveBaseURL: archiveBaseURL(),
	}
	if p.BackendPID == 0 {
		if raw := strings.TrimSpace(os.Getenv("LD_BACKEND_PID")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil {
				p.BackendPID = n
			}
		}
	}
	return p, nil
}

// resolveHealthURL 决定健康检查地址。
//
// 顺序：显式参数 → LD_BACKEND_ADDR（父进程 / install.sh 注入的**真实宿主地址**）
// → `deploy/.env` 的 `APP_PORT` → 常量 8088。
//
// **绝不用 ListenAddr 兜底**：那是容器内的监听地址（`:8080`），与宿主发布端口
// （`compose.yml` 的 `127.0.0.1:${APP_PORT:-8088}`）是两个东西。用它兜底会把
// "探错端口"这个缺陷伪装成修好了 —— 生产上表现为每次更新都 120s 后自我回滚。
//
// 为什么还要读 .env：已经装好的机器把 LD_BACKEND_ADDR 写死在
// `/etc/lingdong/updater.conf`（值是旧的 8080），只改代码或 install.sh 都救不了它们。
// 以 .env 的 APP_PORT 为准（与 `deploy/scripts/lib/common.sh` 的 `app_port()` 同口径），
// 运维改端口只改一处。
func resolveHealthURL(kind, repoRoot, explicit string) string {
	if explicit != "" {
		return strings.TrimRight(explicit, "/")
	}
	if addr := strings.TrimSpace(os.Getenv("LD_BACKEND_ADDR")); addr != "" &&
		!strings.HasPrefix(addr, "0.0.0.0:") && !strings.HasPrefix(addr, ":") {
		return "http://" + addr
	}
	// 两种形态的端口来源**不同**，不能共用一套推导：
	//   - 本地：后端就在本机监听 ListenAddr（常见 :8080），没有容器端口映射；
	//   - 生产：后端在容器里监听 8080，宿主端口由 compose 的 APP_PORT 决定（默认 8088）。
	// 用生产的规则算本地，会得到 8088 而实际服务在 8080 —— 手动排障时
	// 表现为"健康检查一直连不上"，和真的挂了分不出来。
	if kind == releaseupdate.ExecutorDev {
		return "http://" + loopbackAddr(conf.EnvConfig().ListenAddr)
	}
	return "http://127.0.0.1:" + appPortOf(repoRoot)
}

// appPortOf 读 `deploy/.env` 的 APP_PORT，读不到用 8088。
//
// 注意 `.env.example:71` 里这一行是**注释掉的**：多数部署根本没有这个键，
// 所以"读不到"是常态，默认值必须是真实端口而不是空。
func appPortOf(repoRoot string) string {
	kv, err := readKV(filepath.Join(repoRoot, "deploy", ".env"))
	if err == nil {
		if v := strings.TrimSpace(kv["APP_PORT"]); v != "" {
			return v
		}
	}
	return defaultHostPort
}

// defaultHostPort 与 `deploy/docker-compose.yml:147` 的 `${APP_PORT:-8088}` 一致。
const defaultHostPort = "8088"

// toolsDir 是本地运行期产物目录（与 scripts/dev.ps1 的 $Tools 同源：LD_TOOLS）。
//
// 默认落在仓库内 .dev/：换机器、换目录都不用额外配置，也不要求某个固定盘符存在。
func toolsDir(repoRoot string) string {
	if v := strings.TrimSpace(os.Getenv("LD_TOOLS")); v != "" {
		return v
	}
	return filepath.Join(repoRoot, ".dev")
}

// openUpdaterDB 按“先现有配置、再 deploy/.env 候选”的顺序连接数据库。
//
// 只在前一个候选连不上时才尝试后面的：正常环境行为完全不变；
// 安装时写入 /etc/lingdong/updater.conf 的 DSN 过期（改密码/端口/外部库）
// 时能自动恢复，而不是每次启动都失败进入 systemd 重启循环。
func openUpdaterDB(env conf.Env, p *Params, log *zap.Logger) (*gorm.DB, error) {
	candidates := updaterDSNCandidates(env.DatabaseURL, p.RepoRoot)
	if len(candidates) == 0 {
		return nil, fmt.Errorf("没有可用的数据库配置（DATABASE_URL 与 deploy/.env 都为空）")
	}
	deadline := time.Now().Add(2 * time.Minute)
	var lastErr error
	for {
		for _, dsn := range candidates {
			dsn = withConnectTimeout(dsn, 5)
			gdb, err := db.Open(dsn)
			if err != nil {
				lastErr = err
				continue
			}
			sqlDB, err := gdb.DB()
			if err != nil {
				lastErr = err
				continue
			}
			pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err = sqlDB.PingContext(pctx)
			cancel()
			if err != nil {
				lastErr = err
				_ = sqlDB.Close()
				continue
			}
			log.Info("已连接数据库", zap.String("target", maskDSN(dsn)))
			return gdb, nil
		}
		if time.Now().After(deadline) {
			return nil, lastErr
		}
		log.Warn("数据库暂不可达，5s 后重试", zap.Error(lastErr))
		time.Sleep(5 * time.Second)
	}
}

// updaterDSNCandidates 返回按优先级排列的候选 DSN。
func updaterDSNCandidates(envDSN, repoRoot string) []string {
	kv, err := readKV(filepath.Join(repoRoot, "deploy", ".env"))
	if err != nil {
		kv = map[string]string{}
	}
	return updaterDSNCandidatesFromKV(envDSN, kv)
}

// updaterDSNCandidatesFromKV 与 install.sh 的取数口径保持一致：
//   - external：必须用 .env 的 DATABASE_URL（宿主可达地址）；
//   - builtin：从 POSTGRES_* + PG_HOST_PORT 派生宿主回环 DSN，忽略
//     .env 里可能是容器地址（postgres:5432）的 DATABASE_URL。
func updaterDSNCandidatesFromKV(envDSN string, kv map[string]string) []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		for _, v := range out {
			if v == s {
				return
			}
		}
		out = append(out, s)
	}
	add(envDSN)

	explicit := strings.TrimSpace(kv["DATABASE_URL"])
	mode := strings.TrimSpace(kv["DEPENDENCY_MODE"])
	if mode == "" {
		// 兼容旧配置：有 DATABASE_URL 且没有本机库口令 → 外部库。
		if explicit != "" && strings.TrimSpace(kv["POSTGRES_PASSWORD"]) == "" {
			mode = "external"
		} else {
			mode = "builtin"
		}
	}
	switch mode {
	case "external":
		add(explicit)
	default:
		user := strings.TrimSpace(kv["POSTGRES_USER"])
		if user == "" {
			user = "lingdong"
		}
		name := strings.TrimSpace(kv["POSTGRES_DB"])
		if name == "" {
			name = "lingdong"
		}
		port := strings.TrimSpace(kv["PG_HOST_PORT"])
		if port == "" {
			port = "55432"
		}
		if pw := strings.TrimSpace(kv["POSTGRES_PASSWORD"]); pw != "" {
			add(fmt.Sprintf("postgres://%s:%s@127.0.0.1:%s/%s?sslmode=disable", user, pw, port, name))
		}
	}
	return out
}

// withConnectTimeout 给 DSN 补 connect_timeout，避免不可达地址把
// gorm.Open 的内部 Ping 卡住（候选探测与启动重试都依赖它有界）。
func withConnectTimeout(dsn string, seconds int) string {
	if dsn == "" || strings.Contains(dsn, "connect_timeout=") {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "connect_timeout=" + strconv.Itoa(seconds)
}

// maskDSN 只保留 scheme/host/db，绝不把口令写进日志。
func maskDSN(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil || u.Host == "" {
		return "(invalid)"
	}
	return fmt.Sprintf("%s@%s/%s", u.Scheme, u.Host, strings.TrimPrefix(u.Path, "/"))
}

// gitToplevel 在**当前工作目录**反查仓库根。
func gitToplevel() (string, error) {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", err
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return "", fmt.Errorf("git 没有返回仓库根")
	}
	return root, nil
}
