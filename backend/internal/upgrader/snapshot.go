package upgrader

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"lingdong-api/internal/service/releaseupdate"
)

// snapshotCmdTimeout 是采集失败现场时单条命令的预算。
//
// 失败路径上最忌讳"为了报错又卡住"：compose 卡死时，采集本身必须能被放弃。
const snapshotCmdTimeout = 10 * time.Second

// failureSnapshot 采集"失败瞬间"的现场，供任务详情展示。
//
// 它只回答"现在机器是什么状态"，不替代 journal：journal 仍是运维的完整真相源，
// 这里是给管理台即时判断用的一份快照。采集失败一律忽略，绝不掩盖原始错误。
func collectFailureSnapshot(p *Params, ctx context.Context) string {
	if p.DryRun {
		return ""
	}
	var b strings.Builder

	if base := strings.TrimRight(p.HealthURL, "/"); base != "" {
		client := &http.Client{Timeout: 4 * time.Second}
		if res, err := probeHealth(ctx, client, base+"/api/health?deep=1"); err != nil {
			fmt.Fprintf(&b, "## 健康探测\n%s\n", err)
		} else {
			fmt.Fprintf(&b, "## 健康探测\nversion=%s db_ok=%v redis_ok=%v\n",
				res.Version, res.DBOK, res.RedisOK)
		}
	}

	if p.Kind == releaseupdate.ExecutorAgent {
		b.WriteString("## 容器状态\n")
		b.WriteString(composeSnapshot(p, ctx))
	}

	b.WriteString("## deploy 版本记录\n")
	for _, name := range []string{".release", ".release.staged"} {
		raw, err := os.ReadFile(filepath.Join(p.DeployDir, name))
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "--- %s ---\n%s\n", name, strings.TrimSpace(string(raw)))
	}
	return b.String()
}

// composeSnapshot 复用部署脚本的 compose 解析（DEPENDENCY_MODE 决定编排文件），
// 不在 Go 里再推导一份，避免"两处算出不同 compose 文件"。
func composeSnapshot(p *Params, ctx context.Context) string {
	libCommon := filepath.Join(p.DeployDir, "scripts", "lib", "common.sh")
	libCompose := filepath.Join(p.DeployDir, "scripts", "lib", "compose.sh")
	const script = `source "$1" >/dev/null 2>&1
source "$2" >/dev/null 2>&1
set +e
{ compose ps; echo '--- logs ---'; compose logs --tail=120 backend; } 2>&1`
	ctx, cancel := context.WithTimeout(ctx, snapshotCmdTimeout)
	defer cancel()
	out, err := p.output(ctx, p.RepoRoot, "bash", "-c", script, "_", libCommon, libCompose)
	if err != nil && out == "" {
		return "compose 采集失败: " + err.Error() + "\n"
	}
	return out + "\n"
}

// 失败码识别用的特征（大小写不敏感）。
var (
	dbAuthRe  = regexp.MustCompile(`(?i)password authentication failed|28p01|role "[^"]+" does not exist`)
	migrateRe = regexp.MustCompile(`(?i)migrat(e|ion).{0,40}(fail|error)|apply migration failed`)
)

// classifyFailure 从**失败命令的输出尾部**识别可执行的失败码。
//
// 只喂命令尾部（detailOf），不喂完整快照：快照里的 compose ps 可能包含
// 其它容器的 exited 字样，会把一次端口冲突误判成容器退出。
func classifyFailure(tail string) string {
	t := strings.ToLower(tail)
	switch {
	case strings.Contains(t, "address already in use"),
		strings.Contains(t, "port is already allocated"),
		strings.Contains(t, "bind: address already in use"):
		return releaseupdate.CodePortConflict
	case dbAuthRe.MatchString(tail):
		return releaseupdate.CodeDbAuthFailed
	case migrateRe.MatchString(tail):
		return releaseupdate.CodeMigrationFailed
	case strings.Contains(t, "cannot connect to the docker daemon"),
		strings.Contains(t, "docker: command not found"):
		return releaseupdate.CodeDockerUnavailable
	case strings.Contains(t, "no space left on device"):
		return releaseupdate.CodeDiskLow
	case strings.Contains(t, "exited with code"),
		strings.Contains(t, "container is unhealthy"):
		return releaseupdate.CodeContainerExited
	}
	return ""
}
