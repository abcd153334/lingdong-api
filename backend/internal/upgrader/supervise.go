package upgrader

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/conf"
	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/releaseupdate"
)

// UpdaterExternal 是 LD_UPDATER 的"由外部进程管理"取值。
//
// 默认（未设置或 auto）在**本地开发**环境自动拉起执行器；生产不走这条路
// （systemd 常驻），所以它的判断只看 APP_ENV，不看这个变量。
const UpdaterExternal = "external"

// Supervise 在本地开发环境把执行器作为子进程拉起，并在它退出后重启。
//
// 为什么必须由后端拉起：执行器要换掉后端自己的二进制，所以它不能是后端的
// goroutine（"新版起不来"时得有人活着做回滚）；但它也不该要求用户另开一个窗口 ——
// "要手动跑一个 dev-updater.ps1" 正是这个功能历史上最大的失败点
// （忘了跑，管理台永远显示"更新器不在运行"，而界面上没有任何提示告诉你怎么起）。
//
// 退出码语义：
//   - 0：它刚完成一次切换，主动退出让新版接管 → 立刻重启（跑的是新二进制）；
//   - 非 0：起不来（库连不上、参数错）→ 指数退避，避免日志刷屏。
//
// 生产不调用本函数：systemd 的 Restart=always 已经在做同一件事，
// 而且它重拉的是 /opt/lingdong/updater/lingdong-api（自升级换过的那个）。
func Supervise(env conf.Env) {
	if releaseupdate.ExecutorForEnv(env.AppEnv) != releaseupdate.ExecutorDev {
		return
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("LD_UPDATER")), UpdaterExternal) {
		logger.L().Info("LD_UPDATER=external：不自动拉起更新执行器（由外部进程管理）")
		return
	}
	self, err := os.Executable()
	if err != nil {
		logger.L().Warn("取自身路径失败，跳过自动拉起更新执行器", zap.Error(err))
		return
	}
	root, err := gitToplevel()
	if err != nil {
		// 不是从仓库里启动的（例如别人拷了一份 exe）—— 执行器没有 git 就没法更新。
		logger.L().Warn("当前目录不是 git 仓库，跳过自动拉起更新执行器（用 --repo 手动启动）", zap.Error(err))
		return
	}
	logger.L().Info("正在自动拉起更新执行器（LD_UPDATER=external 可关闭）", zap.String("repo", root))

	go func() {
		backoff := time.Second
		for {
			start := time.Now()
			code := runUpdaterOnce(self, root, env)
			ran := time.Since(start)
			if code == 0 {
				// 成功切换后的退出：立刻重启，让新版本接管（这正是自升级的最后一环）。
				backoff = time.Second
				logger.L().Info("更新执行器已完成一次切换并退出，立即用新版本重启",
					zap.Duration("uptime", ran.Round(time.Second)))
				continue
			}
			backoff *= 2
			if backoff > time.Minute {
				backoff = time.Minute
			}
			logger.L().Warn("更新执行器异常退出，稍后重启",
				zap.Int("code", code), zap.Duration("uptime", ran.Round(time.Second)), zap.Duration("after", backoff))
			time.Sleep(backoff)
		}
	}()
}

// runUpdaterOnce 起一次执行器并等它结束，返回退出码。
func runUpdaterOnce(self, root string, env conf.Env) int {
	cmd := exec.Command(self, "updater",
		"--kind", releaseupdate.ExecutorDev,
		"--repo", root,
		"--backend-pid", strconv.Itoa(os.Getpid()),
	)
	cmd.Dir = filepath.Join(root, "backend")
	cmd.Env = append(os.Environ(), conf.ChildEnv(env)...)
	// 显式注入监听地址：执行器用它拼健康检查 URL。dev 场景下 ListenAddr 就是
	// 真实地址（没有容器端口映射），但仍要把 `:8080` / `0.0.0.0:8080` 规范成回环。
	cmd.Env = append(cmd.Env, "LD_BACKEND_ADDR="+loopbackAddr(env.ListenAddr), "LD_BACKEND_PID="+strconv.Itoa(os.Getpid()))

	logDir := filepath.Join(root, ".dev", "logs")
	if err := os.MkdirAll(logDir, 0o755); err == nil {
		if f, ferr := os.OpenFile(filepath.Join(logDir, "updater.log"),
			os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); ferr == nil {
			defer func() { _ = f.Close() }()
			cmd.Stdout = f
			cmd.Stderr = f
		}
	}
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		logger.L().Warn("启动更新执行器失败", zap.Error(err))
		return -1
	}
	return 0
}

// loopbackAddr 把 `:8080` / `0.0.0.0:8080` 规范成 `127.0.0.1:8080`。
func loopbackAddr(listen string) string {
	addr := strings.TrimSpace(listen)
	if addr == "" {
		return "127.0.0.1:8080"
	}
	addr = strings.TrimPrefix(addr, "0.0.0.0")
	if strings.HasPrefix(addr, ":") {
		return "127.0.0.1" + addr
	}
	return addr
}
