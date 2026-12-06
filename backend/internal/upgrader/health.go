package upgrader

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"

	"lingdong-api/internal/pkg/logger"
	"lingdong-api/internal/service/releaseupdate"
)

// healthWait 等到新版本**健康且确实是它**为止。
//
// 三个判据缺一不可：
//   - 能连上并且数据库可用：进程起来了、库也连得上；
//   - version 前缀匹配目标 tag：起来的是**新的那个**，而不是"旧进程还没死透"。
//
// 为什么用前缀匹配：本地构建的 Version 常带 `git describe` 后缀
// （`v2.5.0-3-gabc123-dirty`），等值比较永远等不到，会把每次更新都判成失败。
//
// 为什么带 `?deep=1`：进程活着但库连不上时，浅探是 200 —— 那会把"半个死"的
// 新版本当成成功，然后把唯一回滚机会丢掉。
//
// Redis **不算失败**（重要）：`?deep=1` 会把 db 与 redis 一起探，任一失败即 503。
// 但 Redis 在本系统里是明确定义的**可降级依赖**（限流与 leader 锁，见 db.InitRedis），
// 而生产侧的 `deploy/scripts/healthcheck.sh --require-db` 只验 DB。
// 若这里把 Redis 也算进来，就会与脚本判据冲突：一次成功的切换会因为"Redis 抖动"
// 被判 verify_failed 并回滚 —— 同一个健康概念有两套判据，是最不该有的那种分叉。
func healthWait(ctx context.Context, baseURL, wantVersion string, timeout time.Duration) error {
	url := strings.TrimRight(baseURL, "/") + "/api/health?deep=1"
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 5 * time.Second}

	var last string
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("健康检查被中止: %w", err)
		}
		res, err := probeHealth(ctx, client, url)
		switch {
		case err != nil:
			last = err.Error()
		case !res.DBOK:
			last = "数据库不可用"
		case !versionMatches(res.Version, wantVersion):
			last = fmt.Sprintf("版本 %q 与目标 %q 不匹配", res.Version, wantVersion)
		default:
			if !res.RedisOK {
				logger.L().Warn("新版本已就绪，但 Redis 不可用（可降级依赖，不影响本次更新判定）",
					zap.String("version", res.Version))
			}
			return nil
		}
		if time.Now().After(deadline) {
			return failSwitch(releaseupdate.CodeVerifyFailed,
				fmt.Sprintf("新版本在 %s 内未通过健康检查：%s", timeout, last), nil)
		}
		logger.L().Info("等待新版本健康", zap.String("url", url), zap.String("last", last))
		select {
		case <-ctx.Done():
			return fmt.Errorf("健康检查被中止: %w", ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

// healthResult 是一次探测的可判定事实。
type healthResult struct {
	Version string
	DBOK    bool
	RedisOK bool
}

// probeHealth 读 /api/health?deep=1。
//
// 503 不是"没起来"：它表示进程在、但某个依赖不健康，响应体里带着 deps。
// 所以这里**两种状态码都要解析 body**，把"哪个依赖坏了"交给调用方判定。
func probeHealth(ctx context.Context, client *http.Client, url string) (healthResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return healthResult{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return healthResult{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	// 信封两种形态都要认：深探失败时走统一错误信封（`data` 里才有 body），
	// 成功时 body 直接就是那段 JSON。写死一种会让另一种情况下永远读不到 deps。
	var raw struct {
		Version string            `json:"version"`
		Deps    map[string]string `json:"deps"`
		Data    struct {
			Version string            `json:"version"`
			Deps    map[string]string `json:"deps"`
		} `json:"data"`
	}
	decodeErr := json.NewDecoder(resp.Body).Decode(&raw)

	version := firstNonEmpty(raw.Version, raw.Data.Version)
	deps := raw.Deps
	if len(deps) == 0 {
		deps = raw.Data.Deps
	}

	// 连 body 都读不出：按状态码给一个可读的原因（不是"解析失败"这种废话）。
	if decodeErr != nil {
		if resp.StatusCode != http.StatusOK {
			return healthResult{}, fmt.Errorf("健康检查返回 %d", resp.StatusCode)
		}
		return healthResult{}, fmt.Errorf("解析健康检查响应失败: %w", decodeErr)
	}

	// deps 缺失：200 视为"没报错"，503 保守视为"库不可用"（宁可多等一会儿）。
	dbOK := true
	if v, ok := deps["db"]; ok {
		dbOK = v == "ok"
	} else if resp.StatusCode != http.StatusOK {
		dbOK = false
	}
	redisOK := true
	if v, ok := deps["redis"]; ok {
		redisOK = v == "ok"
	}
	return healthResult{Version: version, DBOK: dbOK, RedisOK: redisOK}, nil
}

// firstNonEmpty 返回第一个非空值。
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// versionMatches 判断"跑的是不是目标版本"。
//
// 只允许**单向**前缀：运行版本以目标 tag 开头（`v2.5.0-3-gabc` ← `v2.5.0`）。
// 反向放行（目标是运行版本的前缀）曾经也在，但它会放过一种必须拦住的情况：
// 目标 `v2.5.0-rc1`、实际仍在跑 `v2.5.0` —— 旧进程被当成新版，
// "确认换过进程"这道闸就失效了。
func versionMatches(got, want string) bool {
	got, want = strings.TrimSpace(got), strings.TrimSpace(want)
	if got == "" || want == "" {
		return false
	}
	return got == want || strings.HasPrefix(got, want)
}
